package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"

	"orange/internal/remote"
	"orange/internal/service"
	"orange/internal/tangled"
)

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
	n        int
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
			reply = map[string]any{"records": []any{map[string]any{"uri": "at://" + repoDID + "/org.tangled.graph.collaborator/" + friend}}}
		case "org.tangled.repo.listIssues":
			reply = map[string]any{"items": w.tickets}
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
		case "com.atproto.repo.createRecord":
			rec := body["record"].(map[string]any)
			if body["collection"] == tangled.NSIDComment {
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
	if it.Number != 5 || it.Title != "Add a README" || it.Body != "Body of Add a README" || it.State != "draft" ||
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
	f.tw.comment(issue, stranger, "/fire start")
	f.tw.comment(issue, botDID, "something orange said")
	f.tw.comment(issue, friend, "/fire start please go\nand mind the tone")
	f.p.Step(context.Background())
	f.p.Step(context.Background()) // nothing twice

	it := f.item(t, 5)
	if it.State != "plan" {
		t.Errorf("state %s, want plan (fired by the collaborator, not the stranger)", it.State)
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
	bogus := f.tw.comment(issue, ownerDID, "/fire approve")
	f.p.Step(context.Background())
	f.p.Step(context.Background())
	replies := f.tw.botReplies()
	if len(replies) != 1 {
		t.Fatalf("%d replies, want 1", len(replies))
	}
	text := replies[0]["body"].(map[string]any)["text"].(string)
	if !strings.Contains(text, "couldn't fire `approve` on #5") || !strings.Contains(text, "`start`, `abandon`") ||
		replies[0]["replyTo"].(map[string]any)["uri"] != bogus {
		t.Errorf("reply = %q to %v", text, replies[0]["replyTo"])
	}
	it := f.item(t, 5)
	if it.State != "draft" || !f.svc.HasRef(it.ID, bogus) {
		t.Errorf("state %s; handled %v", it.State, f.svc.HasRef(it.ID, bogus))
	}
	// A reply already there (orange stopped after replying) isn't repeated.
	again := f.tw.comment(issue, ownerDID, "/fire")
	f.tw.mu.Lock()
	f.tw.n++
	f.tw.comments = append(f.tw.comments, map[string]any{"uri": "at://x/earlier-reply", "cid": "c", "subject": map[string]any{"uri": issue},
		"replyTo": map[string]any{"uri": again}, "editor": botDID, "body": map[string]any{"text": "orange needs a signal"}})
	f.tw.mu.Unlock()
	f.p.Step(context.Background())
	if n := len(f.tw.botReplies()); n != 2 {
		t.Errorf("%d replies, want the earlier one only", n)
	}
	if !f.svc.HasRef(it.ID, again) {
		t.Error("the bare /fire wasn't marked handled")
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
		if it.State != "abandoned" || len(it.History) != 1 || !strings.Contains(it.Sections[len(it.Sections)-1].Body, why) {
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

func TestParseFire(t *testing.T) {
	for in, want := range map[string][3]string{
		"/fire approve":                    {"approve", "", "true"},
		"  /fire revise shorter please  ":  {"revise", "shorter please", "true"},
		"/fire retry\nuse main\nnot trunk": {"retry", "use main\nnot trunk", "true"},
		"/fire":                            {"", "", "true"},
		"/firestarter":                     {"", "", "false"},
		"please /fire approve":             {"", "", "false"},
		"looks good":                       {"", "", "false"},
	} {
		s, n, ok := ParseFire(in)
		if s != want[0] || n != want[1] || strconv.FormatBool(ok) != want[2] {
			t.Errorf("ParseFire(%q) = %q, %q, %v; want %v", in, s, n, ok, want)
		}
	}
}
