package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"orange/internal/domain"
	"orange/internal/remote"
	"orange/internal/service"
	"orange/internal/tangled"
)

var me = domain.Actor{Kind: domain.KindHuman, ID: "rcy", Source: "cli"}

const (
	repoDID  = "did:plc:repo"
	botDID   = "did:plc:bot"
	ownerDID = "did:plc:owner"
	friend   = "did:plc:friend"
	stranger = "did:plc:stranger"
	repoName = "did:plc:owner/test"
)

// tangledWorld is a stand-in Tangled: tickets and comments that tests set
// up, and the bot's comments (replies) as it writes them.
type tangledWorld struct {
	mu       sync.Mutex
	tickets  []map[string]any
	comments []map[string]any
	labels   map[string]string // defined labels: key -> name
	patches  []map[string]any  // pull request rounds, as listRecords has them
	n        int
}

// ticket returns the ticket with uri (under w.mu).
func (w *tangledWorld) ticket(uri string) map[string]any {
	for _, t := range w.tickets {
		if t["uri"] == uri {
			return t
		}
	}
	return nil
}

// labelsOf returns the label keys on issue n.
func (w *tangledWorld) labelsOf(n int) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	t := w.ticket("at://" + repoDID + "/" + tangled.NSIDTicket + "/" + strconv.Itoa(n))
	ls, _ := t["value"].(map[string]any)["tangledLabels"].([]any)
	for _, l := range ls {
		out = append(out, l.(map[string]any)["key"].(string))
	}
	return out
}

func (w *tangledWorld) stateOf(n int) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ticket("at://" + repoDID + "/" + tangled.NSIDTicket + "/" + strconv.Itoa(n))["state"].(string)
}

func (w *tangledWorld) issue(n int, title, state string, assignees ...string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	uri := "at://" + repoDID + "/" + tangled.NSIDTicket + "/" + strconv.Itoa(n)
	for _, t := range w.tickets {
		if t["uri"] == uri {
			t["state"] = state
			t["cid"] = "cid-" + state + strings.Join(assignees, ",")
			t["value"].(map[string]any)["assignees"] = assignees
			t["value"].(map[string]any)["state"] = state
			return uri
		}
	}
	w.tickets = append(w.tickets, map[string]any{"uri": uri, "cid": "cid-" + state, "author": ownerDID, "state": state,
		"value": map[string]any{"title": map[string]any{"text": title}, "body": map[string]any{"text": "Body of " + title}, "assignees": assignees, "state": state}})
	return uri
}

func (w *tangledWorld) comment(subject, editor, text string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.n++
	uri := "at://" + repoDID + "/" + tangled.NSIDComment + "/c" + strconv.Itoa(w.n)
	w.comments = append(w.comments, map[string]any{"uri": uri, "cid": "cc", "subject": map[string]any{"uri": subject}, "editor": editor, "body": map[string]any{"text": text}})
	return uri
}

func (w *tangledWorld) botReplies() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []map[string]any
	for _, c := range w.comments {
		if c["editor"] == botDID {
			out = append(out, c)
		}
	}
	return out
}

func (w *tangledWorld) serve(t *testing.T) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		method := strings.TrimPrefix(r.URL.Path, "/xrpc/")
		q := r.URL.Query()
		var body map[string]any
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			json.Unmarshal(data, &body)
		}
		w.mu.Lock()
		var reply any = map[string]any{}
		switch method {
		case "org.tangled.temp.repo.getRepoByName":
			reply = map[string]any{"uri": "at://" + repoDID + "/sh.tangled.repo/self", "knot": srv.URL}
		case "com.atproto.repo.listRecords":
			if q.Get("collection") == "org.tangled.review.patch" {
				reply = map[string]any{"records": w.patches}
			} else {
				reply = map[string]any{"records": []any{map[string]any{"uri": "at://" + repoDID + "/org.tangled.graph.collaborator/" + friend}}}
			}
		case "org.tangled.repo.listIssues", "org.tangled.repo.listPulls":
			items := []any{}
			for _, t := range w.tickets {
				if _, pull := t["value"].(map[string]any)["targetBranch"]; pull == (method == "org.tangled.repo.listPulls") {
					items = append(items, t)
				}
			}
			reply = map[string]any{"items": items}
		case "org.tangled.review.submitPatch":
			pt := body["patch"].(map[string]any)
			w.n++
			uri := "at://" + repoDID + "/org.tangled.review.patch/p" + strconv.Itoa(w.n)
			w.patches = append(w.patches, map[string]any{"uri": uri, "value": map[string]any{"ticket": pt["ticket"], "base": pt["base"], "head": pt["head"],
				"source": map[string]any{"branch": pt["sourceBranch"], "repo": pt["sourceRepo"]}}})
			reply = map[string]any{"uri": uri, "cid": "cp" + strconv.Itoa(w.n)}
		case "org.tangled.feed.listComments":
			var items []any
			for _, c := range w.comments {
				if c["subject"].(map[string]any)["uri"] == q.Get("subject") {
					items = append(items, c)
				}
			}
			reply = map[string]any{"items": items}
		case "com.atproto.server.getServiceAuth":
			reply = map[string]any{"token": "t"}
		case "com.atproto.repo.getRecord":
			uri := "at://" + repoDID + "/" + q.Get("collection") + "/" + q.Get("rkey")
			if q.Get("collection") == tangled.NSIDLabelDefinition {
				if name, ok := w.labels[q.Get("rkey")]; ok {
					reply = map[string]any{"uri": uri, "cid": "cl", "value": map[string]any{"name": name}}
				} else {
					w.mu.Unlock()
					rw.Header().Set("Content-Type", "application/json")
					rw.WriteHeader(400)
					json.NewEncoder(rw).Encode(map[string]any{"error": "RecordNotFound"})
					return
				}
			} else if t := w.ticket(uri); t != nil {
				reply = map[string]any{"uri": uri, "cid": t["cid"], "value": t["value"]}
			}
		case "com.atproto.repo.putRecord":
			uri := "at://" + repoDID + "/" + body["collection"].(string) + "/" + body["rkey"].(string)
			if t := w.ticket(uri); t != nil && body["swapRecord"] == t["cid"] {
				v := body["record"].(map[string]any)
				t["value"], t["state"] = v, v["state"]
				w.n++
				t["cid"] = "cid-" + strconv.Itoa(w.n)
				reply = map[string]any{"uri": uri, "cid": t["cid"]}
			}
		case "com.atproto.repo.createRecord":
			rec := body["record"].(map[string]any)
			if body["collection"] == tangled.NSIDLabelDefinition {
				if w.labels == nil {
					w.labels = map[string]string{}
				}
				w.labels[body["rkey"].(string)] = rec["name"].(string)
				reply = map[string]any{"uri": "at://" + repoDID + "/x/" + body["rkey"].(string), "cid": "cl"}
			} else if subj, _ := rec["subject"].(map[string]any); body["collection"] == tangled.NSIDComment && w.ticket(subj["uri"].(string)) != nil &&
				subj["cid"] != w.ticket(subj["uri"].(string))["cid"] {
				// As the knot does: a comment must name its ticket's current version.
				cur := w.ticket(subj["uri"].(string))["cid"]
				w.mu.Unlock()
				rw.Header().Set("Content-Type", "application/json")
				rw.WriteHeader(400)
				json.NewEncoder(rw).Encode(map[string]any{"error": "InvalidRequest", "message": fmt.Sprintf("The subject's strongRef CID is %v, but the record at %v now has version %v", subj["cid"], subj["uri"], cur)})
				return
			} else if body["collection"] == tangled.NSIDTicket {
				n := 100 + len(w.tickets)
				uri := "at://" + repoDID + "/" + tangled.NSIDTicket + "/" + strconv.Itoa(n)
				w.tickets = append(w.tickets, map[string]any{"uri": uri, "cid": "cid-open", "author": botDID, "state": rec["state"], "value": rec})
				reply = map[string]any{"uri": uri, "cid": "cid-open"}
			} else if body["collection"] == tangled.NSIDComment {
				w.n++
				uri := "at://" + repoDID + "/" + tangled.NSIDComment + "/c" + strconv.Itoa(w.n)
				w.comments = append(w.comments, map[string]any{"uri": uri, "cid": "cc", "subject": rec["subject"], "replyTo": rec["replyTo"], "editor": botDID, "body": rec["body"]})
				reply = map[string]any{"uri": uri, "cid": "cc"}
			} else {
				reply = map[string]any{"uri": "at://" + botDID + "/att/1", "cid": "ca"}
			}
		}
		w.mu.Unlock()
		rw.Header().Set("Content-Type", "application/json")
		json.NewEncoder(rw).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type fixture struct {
	svc  *service.Service
	p    *Poller
	tw   *tangledWorld
	logs *bytes.Buffer
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	src, bare := filepath.Join(dir, "src"), filepath.Join(dir, "remote.git")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", src},
		{"-C", src, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "first"},
		{"clone", "-q", "--bare", src, bare},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	svc, err := service.Open(filepath.Join(dir, "home"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	if _, err := svc.AddAccount("orange.test", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.AddRepo(remote.Remote{Name: repoName, Forge: remote.Tangled, URL: "file://" + bare}, "", "true"); err != nil {
		t.Fatal(err)
	}
	tw := &tangledWorld{}
	srv := tw.serve(t)
	c := tangled.New(srv.URL)
	c.Logf = t.Logf
	pds := atclient.NewAPIClient(srv.URL)
	did, _ := syntax.ParseDID(botDID)
	pds.AccountDID = &did
	c.UsePDS(pds)
	c.KnowHandle(ownerDID, "owner.example")
	c.KnowHandle(friend, "friend.example")
	c.KnowHandle(stranger, "stranger.example")
	c.KnowHandle(botDID, "orange.test")
	logs := &bytes.Buffer{}
	p := New(svc, 0)
	p.Log = log.New(logs, "", 0)
	p.Client = func(context.Context) (*tangled.Client, error) { return c, nil }
	return &fixture{svc: svc, p: p, tw: tw, logs: logs}
}

func (f *fixture) item(t *testing.T, n int) service.Item {
	t.Helper()
	it, err := f.svc.Item(repoName, n)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func TestIssuesBecomeItems(t *testing.T) {
	f := setup(t)
	issue := f.tw.issue(5, "Add a README", "open", botDID)
	f.tw.issue(6, "Not for orange", "open", friend)
	f.tw.mu.Lock()
	f.tw.tickets = append(f.tw.tickets, map[string]any{"uri": "at://" + repoDID + "/" + tangled.NSIDTicket + "/7", "state": "open",
		"value": map[string]any{"title": "a PR", "targetBranch": "main", "assignees": []string{botDID}}})
	f.tw.mu.Unlock()

	f.p.Step(context.Background())
	items := f.svc.Items(service.Filter{})
	if len(items) != 1 {
		t.Fatalf("%d items, want only #5", len(items))
	}
	it := items[0]
	if it.Number != 5 || it.Title != "Add a README" || it.Body != "Body of Add a README" || it.State != "plan" || len(it.History) != 1 || it.History[0].Actor.ID != "owner.example" ||
		it.Link == nil || it.Link.Ref != issue || it.CreatedBy.ID != "owner.example" || it.CreatedBy.Source != "tangled" {
		t.Errorf("item = %+v (link %+v, by %+v)", it, it.Link, it.CreatedBy)
	}
	f.p.Step(context.Background())
	if n := len(f.svc.Items(service.Filter{})); n != 1 {
		t.Errorf("%d items after another poll", n)
	}
}

func TestComments(t *testing.T) {
	f := setup(t)
	issue := f.tw.issue(5, "Add a README", "open", botDID)
	f.tw.comment(issue, ownerDID, "Keep it short.")
	f.tw.comment(issue, stranger, "/abandon")
	f.tw.comment(issue, botDID, "something orange said")
	f.tw.comment(issue, friend, "/abandon please go\nand mind the tone")
	f.p.Step(context.Background())
	f.p.Step(context.Background()) // nothing twice

	it := f.item(t, 5)
	if it.State != "abandoned" {
		t.Errorf("state %s, want abandoned (by the collaborator, not the stranger)", it.State)
	}
	var comments, notes []string
	for _, s := range it.Sections {
		switch s.Kind {
		case "comment":
			comments = append(comments, s.Heading+": "+s.Body)
		case "note":
			notes = append(notes, s.Body)
		}
	}
	if len(comments) != 1 || comments[0] != "Comment from @owner.example: Keep it short." {
		t.Errorf("comments = %q", comments)
	}
	if len(notes) != 1 || notes[0] != "please go\nand mind the tone" {
		t.Errorf("fire notes = %q", notes)
	}
	last := it.History[len(it.History)-1]
	if last.Actor.ID != "friend.example" || last.Actor.Source != "tangled" {
		t.Errorf("fired by %+v", last.Actor)
	}
}

func TestRefusedFireIsAnsweredOnce(t *testing.T) {
	f := setup(t)
	issue := f.tw.issue(5, "Add a README", "open", botDID)
	bogus := f.tw.comment(issue, ownerDID, "/approve")
	f.p.Step(context.Background())
	f.p.Step(context.Background())
	replies := f.tw.botReplies()
	if len(replies) != 1 {
		t.Fatalf("%d replies, want 1", len(replies))
	}
	text := replies[0]["body"].(map[string]any)["text"].(string)
	if !strings.Contains(text, "couldn't do `/approve` on #5") || !strings.Contains(text, "In `plan` you can use: `/abandon`.") ||
		replies[0]["replyTo"].(map[string]any)["uri"] != bogus {
		t.Errorf("reply = %q to %v", text, replies[0]["replyTo"])
	}
	it := f.item(t, 5)
	if it.State != "plan" || !f.svc.HasRef(it.ID, bogus) {
		t.Errorf("state %s; handled %v", it.State, f.svc.HasRef(it.ID, bogus))
	}
	// A reply already there (orange stopped after replying) isn't repeated.
	again := f.tw.comment(issue, ownerDID, "/retry")
	f.tw.mu.Lock()
	f.tw.n++
	f.tw.comments = append(f.tw.comments, map[string]any{"uri": "at://x/earlier-reply", "cid": "c", "subject": map[string]any{"uri": issue},
		"replyTo": map[string]any{"uri": again}, "editor": botDID, "body": map[string]any{"text": "orange couldn't do /retry"}})
	f.tw.mu.Unlock()
	f.p.Step(context.Background())
	if n := len(f.tw.botReplies()); n != 2 {
		t.Errorf("%d replies, want the earlier one only", n)
	}
	if !f.svc.HasRef(it.ID, again) {
		t.Error("the refused /retry wasn't marked handled")
	}
}

func TestClosingOrUnassigningAbandons(t *testing.T) {
	f := setup(t)
	f.tw.issue(5, "Closed later", "open", botDID)
	f.tw.issue(6, "Unassigned later", "open", botDID)
	f.p.Step(context.Background())
	f.tw.issue(5, "Closed later", "closed", botDID)
	f.tw.issue(6, "Unassigned later", "open", friend)
	f.p.Step(context.Background())
	f.p.Step(context.Background())
	for n, why := range map[int]string{5: "was closed", 6: "no longer assigned to orange.test"} {
		it := f.item(t, n)
		if it.State != "abandoned" || len(it.History) != 2 || !strings.Contains(it.Sections[len(it.Sections)-1].Body, why) {
			t.Errorf("#%d: %s, history %d, %+v", n, it.State, len(it.History), it.Sections)
		}
	}
	// Assigned again: not a new item (its number is taken), said once.
	f.tw.issue(6, "Unassigned later", "open", botDID)
	f.p.Step(context.Background())
	f.p.Step(context.Background())
	if n := strings.Count(f.logs.String(), "assigned to orange again"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, f.logs)
	}
}

func TestIdleUntilSignedIn(t *testing.T) {
	f := setup(t)
	f.p.Client = func(context.Context) (*tangled.Client, error) { return nil, service.ErrNotSignedIn }
	f.p.Step(context.Background())
	f.p.Step(context.Background())
	if n := strings.Count(f.logs.String(), "not reading Tangled"); n != 1 {
		t.Errorf("logged %d times:\n%s", n, f.logs)
	}
}

func TestParseCommand(t *testing.T) {
	signals := map[string]bool{"approve": true, "revise": true, "retry": true, "start": true}
	for in, want := range map[string][3]string{
		"/approve":                    {"approve", "", "true"},
		"  /revise shorter please  ":  {"revise", "shorter please", "true"},
		"/retry\nuse main\nnot trunk": {"retry", "use main\nnot trunk", "true"},
		"/usr/bin is missing":         {"", "", "false"},
		"/approved!":                  {"", "", "false"},
		"/fire approve":               {"", "", "false"},
		"please /approve":             {"", "", "false"},
		"looks good":                  {"", "", "false"},
		"/":                           {"", "", "false"},
	} {
		s, n, ok := ParseCommand(in, func(w string) bool { return signals[w] })
		if s != want[0] || n != want[1] || strconv.FormatBool(ok) != want[2] {
			t.Errorf("ParseCommand(%q) = %q, %q, %v; want %v", in, s, n, ok, want)
		}
	}
}

func (w *tangledWorld) botPosts() []string {
	var out []string
	for _, c := range w.botReplies() {
		out = append(out, c["body"].(map[string]any)["text"].(string))
	}
	return out
}

var engineActor = domain.Actor{Kind: domain.KindEngine, ID: "orange", Source: "engine"}

func TestLabelsFollowTheState(t *testing.T) {
	f := setup(t)
	issue := f.tw.issue(5, "Add a README", "open", botDID)
	f.tw.mu.Lock()
	f.tw.ticket(issue)["value"].(map[string]any)["tangledLabels"] = []any{map[string]any{"key": "bug"}, map[string]any{"key": "orange-draft"}}
	f.tw.mu.Unlock()
	f.p.Step(context.Background())
	if got := f.tw.labelsOf(5); !reflect.DeepEqual(got, []string{"bug", "orange-plan"}) {
		t.Errorf("labels = %v", got)
	}
	f.tw.mu.Lock()
	n := len(f.tw.labels)
	name := f.tw.labels["orange-code-review"]
	f.tw.mu.Unlock()
	if n != len(f.svc.Workflow().States) || name != "orange:code-review" {
		t.Errorf("%d labels defined; orange-code-review is %q", n, name)
	}
	f.svc.Fire(repoName, 5, "start", engineActor, "plan", nil)
	f.p.Step(context.Background())
	if got := f.tw.labelsOf(5); !reflect.DeepEqual(got, []string{"bug", "orange-planning"}) {
		t.Errorf("labels after start = %v", got)
	}
}

func TestPostsOnce(t *testing.T) {
	f := setup(t)
	issue := f.tw.issue(5, "Add a README", "open", botDID)
	f.tw.comment(issue, ownerDID, "Mind the tone.")
	f.p.Step(context.Background())
	// The engine plans it.
	f.svc.Fire(repoName, 5, "start", engineActor, "plan", nil)
	f.svc.Fire(repoName, 5, "done", engineActor, "planning", &domain.Section{Kind: "plan", Heading: "Plan", Body: "## Summary\n\nAdd README.md."})
	f.p.Step(context.Background())
	f.p.Step(context.Background())
	// In the order things happened: the notice, then the plan.
	posts := f.tw.botPosts()
	if len(posts) != 2 || !strings.HasPrefix(posts[0], "orange is planning this.") || !strings.HasPrefix(posts[1], "### Plan") {
		t.Fatalf("posts = %q", posts)
	}
	all := strings.Join(posts, "\n---\n")
	for _, want := range []string{"orange is planning this.", "Add README.md.", "`/approve`", "<!-- orange:"} {
		if !strings.Contains(all, want) {
			t.Errorf("posts lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "Mind the tone") {
		t.Error("a comment from Tangled was said back")
	}

	// Blocked, posted; and a post already made (orange stopped before
	// recording it) isn't made again.
	f.svc.Fire(repoName, 5, "approve", me, "plan-review", nil)
	f.svc.Fire(repoName, 5, "start", engineActor, "code", nil)
	it, _ := f.svc.Fire(repoName, 5, "blocked", engineActor, "coding", &domain.Section{Kind: "blocked", Heading: "Blocked", Body: "Questions:\n\n- Which license?"})
	key := fmt.Sprintf("section-%d", len(it.Sections)-1)
	f.tw.mu.Lock()
	f.tw.n++
	f.tw.comments = append(f.tw.comments, map[string]any{"uri": "at://x/early", "cid": "c", "subject": map[string]any{"uri": issue},
		"editor": botDID, "body": map[string]any{"text": "### Blocked …\n\n" + marker(key)}})
	f.tw.mu.Unlock()
	f.p.Step(context.Background())
	blocked := 0
	for _, p := range f.tw.botPosts() {
		if strings.Contains(p, marker(key)) {
			blocked++
		}
	}
	if blocked != 1 {
		t.Errorf("the blocked note was posted %d times", blocked)
	}
	if !strings.Contains(strings.Join(f.tw.botPosts(), "\n"), "orange is coding this.") {
		t.Error("no coding notice")
	}
}

func TestFinishedIssues(t *testing.T) {
	f := setup(t)
	f.tw.issue(5, "Lands", "open", botDID)
	f.tw.issue(6, "Dropped", "open", botDID)
	f.p.Step(context.Background())
	// #5 lands; #6 is abandoned from orange's CLI (not from Tangled).
	for _, s := range []struct {
		sig string
		by  domain.Actor
	}{{"start", engineActor}, {"done", engineActor}, {"approve", me}, {"start", engineActor}, {"done", engineActor}, {"merged", engineActor}} {
		if _, err := f.svc.Fire(repoName, 5, s.sig, s.by, "", nil); err != nil {
			t.Fatalf("%s: %v", s.sig, err)
		}
	}
	f.svc.Fire(repoName, 6, "abandon", domain.Actor{Kind: domain.KindHuman, ID: "rcy", Source: "cli"}, "", nil)
	f.p.Step(context.Background())
	if f.tw.stateOf(5) != "completed" || f.tw.stateOf(6) != "closed" {
		t.Errorf("issues: #5 %s, #6 %s", f.tw.stateOf(5), f.tw.stateOf(6))
	}
	if got := f.tw.labelsOf(5); !reflect.DeepEqual(got, []string{"orange-done"}) {
		t.Errorf("#5 labels = %v", got)
	}
	if got := f.tw.labelsOf(6); !reflect.DeepEqual(got, []string{"orange-abandoned"}) {
		t.Errorf("#6 labels = %v", got)
	}
	// Closing it didn't count as abandoning it again.
	if it := f.item(t, 6); len(it.History) != 2 { // started, abandoned
		t.Errorf("#6 history = %+v", it.History)
	}
}

// TestShowsAtOnce: while running, the poller updates an issue the moment
// its item moves, not at the next poll.
func TestShowsAtOnce(t *testing.T) {
	f := setup(t)
	f.tw.issue(5, "Add a README", "open", botDID)
	f.p.Step(context.Background()) // take it in
	f.p.Interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- f.p.Run(ctx) }()
	defer func() { cancel(); <-done }()

	time.Sleep(200 * time.Millisecond) // Run's own first poll
	f.svc.Fire(repoName, 5, "start", me, "", nil)
	f.svc.Fire(repoName, 5, "start", engineActor, "plan", nil)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := f.tw.labelsOf(5); len(got) == 1 && got[0] == "orange-planning" && strings.Contains(strings.Join(f.tw.botPosts(), "\n"), "orange is planning this.") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("not shown at once: labels %v, posts %q", f.tw.labelsOf(5), f.tw.botPosts())
}

// TestStepIssues: a step's issue, opened by orange, is taken in as that
// step (if the poller sees it before the engine records it), and splits
// and step notes are posted.
func TestStepIssues(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.tw.issue(5, "Big job", "open", botDID)
	f.p.Step(ctx)
	p := f.item(t, 5)
	steps := []domain.Step{{Title: "One", Request: "Do one."}, {Title: "Two", Request: "Do two."}}
	f.svc.Fire(repoName, 5, "start", me, "draft", nil)
	f.svc.Fire(repoName, 5, "start", engineActor, "plan", nil)
	f.svc.Fire(repoName, 5, "done", engineActor, "planning", &domain.Section{Kind: "split", Heading: "Split", Body: "In two.", Steps: steps})

	f.tw.mu.Lock()
	uri := "at://" + repoDID + "/" + tangled.NSIDTicket + "/6"
	f.tw.tickets = append(f.tw.tickets, map[string]any{"uri": uri, "cid": "c6", "author": botDID, "state": "open",
		"value": map[string]any{"title": map[string]any{"text": "One"}, "body": map[string]any{"text": "Do one.\n\n" + service.StepMarker(p.ID, 1)},
			"assignees": []string{botDID}, "state": "open"}})
	f.tw.mu.Unlock()
	f.p.Step(ctx)
	one := f.item(t, 6)
	if one.Parent == nil || one.Parent.Number != 5 || one.Step != 1 || one.Body != "Do one." || one.CreatedBy.Kind != domain.KindEngine {
		t.Errorf("step issue taken in as %+v (parent %+v)", one, one.Parent)
	}
	if again, err := f.svc.NewStep(ctx, f.item(t, 5), 1, engineActor); err != nil || again.ID != one.ID {
		t.Errorf("the engine, after: %v, #%d", err, again.Number)
	}

	var split bool
	for _, post := range f.tw.botPosts() {
		split = split || strings.HasPrefix(post, "### Split") && strings.Contains(post, "In two.") && strings.Contains(post, "`/approve`")
	}
	if !split {
		t.Errorf("no split post on #5: %q", f.tw.botPosts())
	}
}
