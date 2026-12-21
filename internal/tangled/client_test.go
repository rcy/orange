package tangled

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

const (
	repoDID = "did:plc:repo"
	botDID  = "did:plc:bot"
)

// fake is one server standing in for bobbin, the repo's knot and the
// bot's PDS (they are told apart by method). It records every call.
type fake struct {
	t     *testing.T
	mu    sync.Mutex
	calls []call
	// handlers by method; a nil reply means {}.
	on map[string]func(c call) (int, any)
}

type call struct {
	Method string
	Query  map[string]string
	Body   map[string]any
	Auth   string
}

func newFake(t *testing.T) (*fake, *httptest.Server) {
	f := &fake{t: t, on: map[string]func(call) (int, any){}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{Method: strings.TrimPrefix(r.URL.Path, "/xrpc/"), Query: map[string]string{}, Auth: r.Header.Get("Authorization")}
		for k, v := range r.URL.Query() {
			c.Query[k] = v[0]
		}
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			json.Unmarshal(data, &c.Body)
		}
		f.mu.Lock()
		f.calls = append(f.calls, c)
		h := f.on[c.Method]
		f.mu.Unlock()
		status, reply := 200, any(map[string]any{})
		if h != nil {
			status, reply = h(c)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fake) callsTo(method string) []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// client is a signed-in client whose bobbin, knot and PDS are the fake.
func client(t *testing.T, srv *httptest.Server) (*Client, Repo) {
	c := New(srv.URL)
	c.Logf = t.Logf
	pds := atclient.NewAPIClient(srv.URL)
	did, _ := syntax.ParseDID(botDID)
	pds.AccountDID = &did
	c.UsePDS(pds)
	return c, Repo{Name: "rcy.sh/test", DID: repoDID, Knot: srv.URL}
}

// writes answers a write with a record ref and change ID, and a service
// token for getServiceAuth.
func (f *fake) writes() {
	f.on["com.atproto.server.getServiceAuth"] = func(c call) (int, any) { return 200, map[string]any{"token": "svc-" + c.Query["lxm"]} }
	n := 0
	answer := func(c call) (int, any) {
		n++
		rkey, _ := c.Body["rkey"].(string)
		if rkey == "" {
			rkey = "9"
		}
		return 200, map[string]any{"uri": "at://" + repoDID + "/" + c.Body["collection"].(string) + "/" + rkey, "cid": "cid-new", "x-tngl-change": "chg-1"}
	}
	f.on["com.atproto.repo.createRecord"] = func(c call) (int, any) {
		if c.Body["collection"] == NSIDAttestation {
			return 200, map[string]any{"uri": "at://" + botDID + "/att/1", "cid": "cid-att"}
		}
		return answer(c)
	}
	f.on["com.atproto.repo.putRecord"] = answer
}

func TestRepo(t *testing.T) {
	f, srv := newFake(t)
	f.on["org.tangled.temp.repo.getRepoByName"] = func(c call) (int, any) {
		if c.Query["owner"] != "did:plc:owner" || c.Query["name"] != "test" {
			return 400, map[string]any{"error": "InvalidRequest"}
		}
		return 200, map[string]any{"uri": "at://" + repoDID + "/sh.tangled.repo/self", "knot": "knot1.example"}
	}
	r, err := New(srv.URL).Repo(context.Background(), "did:plc:owner/test")
	if err != nil {
		t.Fatal(err)
	}
	if r.DID != repoDID || r.Knot != "https://knot1.example" {
		t.Errorf("repo = %+v", r)
	}
	if _, err := New(srv.URL).Repo(context.Background(), "nope"); err == nil {
		t.Error("want an error for a name without owner/")
	}
}

func TestReadsPage(t *testing.T) {
	f, srv := newFake(t)
	f.on["org.tangled.repo.listIssues"] = func(c call) (int, any) {
		if c.Query["cursor"] == "" {
			return 200, map[string]any{"cursor": "p2", "items": []any{
				map[string]any{"uri": "at://" + repoDID + "/" + NSIDTicket + "/6", "cid": "c6", "state": "open",
					"value": map[string]any{"title": map[string]any{"$type": NSIDInline, "text": "Six"}, "assignees": []string{botDID},
						"tangledLabels": []any{map[string]any{"$type": NSIDLabelToken, "key": "orange-plan"}}}},
			}}
		}
		return 200, map[string]any{"items": []any{
			map[string]any{"uri": "at://" + repoDID + "/" + NSIDTicket + "/7", "cid": "c7", "state": "completed",
				"value": map[string]any{"title": "Seven", "targetBranch": "main"}},
		}}
	}
	c, r := client(t, srv)
	got, err := c.Tickets(context.Background(), r, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Number() != 6 || got[1].Number() != 7 {
		t.Fatalf("tickets = %+v", got)
	}
	if Text(got[0].Value.Title) != "Six" || Text(got[1].Value.Title) != "Seven" {
		t.Errorf("titles %q %q", Text(got[0].Value.Title), Text(got[1].Value.Title))
	}
	if !got[0].Value.AssignedTo(botDID) || got[0].Value.IsPull() || !got[1].Value.IsPull() || got[0].Value.Labels[0].Key != "orange-plan" {
		t.Errorf("ticket fields: %+v / %+v", got[0].Value, got[1].Value)
	}
	if calls := f.callsTo("org.tangled.repo.listIssues"); len(calls) != 2 || calls[0].Query["subject"] != repoDID || calls[1].Query["cursor"] != "p2" {
		t.Errorf("listIssues calls = %+v", calls)
	}
}

func TestCommentWritesAsTheAccount(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	c, r := client(t, srv)
	ticket := StrongRef{URI: "at://" + repoDID + "/" + NSIDTicket + "/6", CID: "c6"}
	ref, err := c.Comment(context.Background(), r, ticket, nil, "Planning now.")
	if err != nil {
		t.Fatal(err)
	}
	if ref.CID != "cid-new" {
		t.Errorf("ref = %+v", ref)
	}
	// A service token for exactly this write...
	tok := f.callsTo("com.atproto.server.getServiceAuth")
	if len(tok) != 1 || tok[0].Query["aud"] != repoDID || tok[0].Query["lxm"] != "com.atproto.repo.createRecord" {
		t.Fatalf("getServiceAuth = %+v", tok)
	}
	// ...used on the knot...
	var write call
	for _, cr := range f.callsTo("com.atproto.repo.createRecord") {
		if cr.Body["collection"] == NSIDComment {
			write = cr
		}
	}
	if write.Auth != "Bearer svc-com.atproto.repo.createRecord" || write.Body["repo"] != repoDID {
		t.Errorf("knot write: auth %q, body %v", write.Auth, write.Body)
	}
	rec := write.Body["record"].(map[string]any)
	if rec["$type"] != NSIDComment || rec["body"].(map[string]any)["text"] != "Planning now." || rec["subject"].(map[string]any)["uri"] != ticket.URI {
		t.Errorf("comment record = %v", rec)
	}
	// ...then attested on the account's own repo.
	var att call
	for _, cr := range f.callsTo("com.atproto.repo.createRecord") {
		if cr.Body["collection"] == NSIDAttestation {
			att = cr
		}
	}
	arec, _ := att.Body["record"].(map[string]any)
	if att.Body["repo"] != botDID || arec["change"] != "chg-1" || arec["subject"].(map[string]any)["uri"] != ref.URI {
		t.Errorf("attestation = %v", att.Body)
	}
}

func TestCreateIssueAndDefineLabel(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	c, r := client(t, srv)
	ref, err := c.CreateIssue(context.Background(), r, "Add a README", "Short, please.", []string{botDID})
	if err != nil || Number(ref.URI) != 9 {
		t.Fatalf("issue = %+v, %v", ref, err)
	}
	var rec map[string]any
	for _, cr := range f.callsTo("com.atproto.repo.createRecord") {
		if cr.Body["collection"] == NSIDTicket {
			rec = cr.Body["record"].(map[string]any)
		}
	}
	if rec["title"].(map[string]any)["text"] != "Add a README" || rec["title"].(map[string]any)["$type"] != NSIDInline ||
		rec["state"] != "open" || !reflect.DeepEqual(rec["assignees"], []any{botDID}) {
		t.Errorf("issue record = %v", rec)
	}

	// A new label is created, keyed by its key (knots take putRecord only
	// as an update of a known version).
	if _, err := c.DefineLabel(context.Background(), r, "orange-plan", "orange:plan", "#f97316"); err != nil {
		t.Fatal(err)
	}
	var def call
	for _, cr := range f.callsTo("com.atproto.repo.createRecord") {
		if cr.Body["collection"] == NSIDLabelDefinition {
			def = cr
		}
	}
	if def.Body["rkey"] != "orange-plan" || def.Body["record"].(map[string]any)["name"] != "orange:plan" {
		t.Errorf("label definition = %+v", def.Body)
	}
	if n := len(f.callsTo("com.atproto.repo.putRecord")); n != 0 {
		t.Errorf("%d putRecords for a new label", n)
	}
}

func TestDefineExistingLabel(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	name := "orange:plan"
	f.on["com.atproto.repo.getRecord"] = func(c call) (int, any) {
		return 200, map[string]any{"uri": "at://" + repoDID + "/" + NSIDLabelDefinition + "/orange-plan", "cid": "cid-def",
			"value": map[string]any{"$type": NSIDLabelDefinition, "name": name, "color": "#f97316", "createdAt": "2026-01-01T00:00:00Z"}}
	}
	c, r := client(t, srv)
	// Already defined as asked (the knot uppercases colors): nothing
	// written.
	if _, err := c.DefineLabel(context.Background(), r, "orange-plan", "orange:plan", "#F97316"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.callsTo("com.atproto.server.getServiceAuth")); n != 0 {
		t.Errorf("%d writes for an unchanged label", n)
	}
	// Defined differently: updated, swapping on the version read.
	if _, err := c.DefineLabel(context.Background(), r, "orange-plan", "orange:plan", "#000000"); err != nil {
		t.Fatal(err)
	}
	put := f.callsTo("com.atproto.repo.putRecord")
	if len(put) != 1 || put[0].Body["swapRecord"] != "cid-def" || put[0].Body["record"].(map[string]any)["color"] != "#000000" ||
		put[0].Body["record"].(map[string]any)["createdAt"] != "2026-01-01T00:00:00Z" {
		t.Errorf("update = %+v", put)
	}
}

// TestSetLabels: only orange's labels change, everything else in the
// ticket is written back as read, and a concurrent change is re-read, not
// overwritten.
func TestSetLabels(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	reads := 0
	f.on["com.atproto.repo.getRecord"] = func(c call) (int, any) {
		reads++
		labels := []any{
			map[string]any{"$type": NSIDLabelToken, "key": "orange-plan"},
			map[string]any{"$type": NSIDLabelToken, "key": "bug"},
		}
		if reads > 1 { // someone added a label meanwhile
			labels = append(labels, map[string]any{"$type": NSIDLabelToken, "key": "urgent"})
		}
		return 200, map[string]any{"uri": c.Query["rkey"], "cid": "cid-" + string(rune('0'+reads)), "value": map[string]any{
			"$type": NSIDTicket, "title": map[string]any{"text": "T"}, "state": "open", "somethingNew": 42, "tangledLabels": labels,
		}}
	}
	puts := 0
	f.on["com.atproto.repo.putRecord"] = func(c call) (int, any) {
		puts++
		if puts == 1 {
			return 400, map[string]any{"error": "InvalidSwap", "message": "record changed"}
		}
		return 200, map[string]any{"uri": "at://" + repoDID + "/" + NSIDTicket + "/6", "cid": "cid-new"}
	}
	c, r := client(t, srv)
	orange := func(k string) bool { return !strings.HasPrefix(k, "orange-") }
	if _, err := c.SetLabels(context.Background(), r, "at://"+repoDID+"/"+NSIDTicket+"/6", orange, []string{"orange-planning"}); err != nil {
		t.Fatal(err)
	}
	put := f.callsTo("com.atproto.repo.putRecord")
	if len(put) != 2 || put[0].Body["swapRecord"] != "cid-1" || put[1].Body["swapRecord"] != "cid-2" {
		t.Fatalf("puts = %+v", put)
	}
	rec := put[1].Body["record"].(map[string]any)
	var keys []string
	for _, l := range rec["tangledLabels"].([]any) {
		keys = append(keys, l.(map[string]any)["key"].(string))
	}
	if !reflect.DeepEqual(keys, []string{"bug", "urgent", "orange-planning"}) {
		t.Errorf("labels = %v", keys)
	}
	if rec["somethingNew"] != float64(42) || rec["state"] != "open" {
		t.Errorf("fields orange doesn't know weren't kept: %v", rec)
	}
}

func TestWritesNeedAnAccount(t *testing.T) {
	_, srv := newFake(t)
	r := Repo{DID: repoDID, Knot: srv.URL}
	if _, err := New(srv.URL).Comment(context.Background(), r, StrongRef{}, nil, "x"); !errors.Is(err, ErrNotSignedIn) {
		t.Errorf("write without an account: %v, want ErrNotSignedIn", err)
	}
}

func TestRecordShapes(t *testing.T) {
	// A ticket as bobbin returned it for rcy.sh/test (trimmed).
	raw := `{"author":"did:plc:wvh6","cid":"c5","commentCount":2,"state":"closed","uri":"at://did:plc:nxyg/org.tangled.track.ticket/5",
	  "value":{"$type":"org.tangled.track.ticket","assignees":["did:plc:walr"],"createdAt":"2026-12-20T17:29:04Z","state":"closed",
	  "tangledLabels":[{"$type":"org.tangled.label.defs#labelToken","key":"state-planning"}],
	  "title":{"$type":"org.tangled.markup.markdown#inline","text":"make a fun game"}}}`
	var v TicketView
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	if v.Number() != 5 || v.Author != "did:plc:wvh6" || Text(v.Value.Title) != "make a fun game" || v.Value.Labels[0].Key != "state-planning" || !v.Value.AssignedTo("did:plc:walr") {
		t.Errorf("ticket = %+v", v)
	}
	def := LabelDefinitionView{URI: "at://did:plc:nxyg/org.tangled.label.definition/state-planning"}
	if def.Key() != "state-planning" {
		t.Errorf("label key = %q", def.Key())
	}
}

func TestCollaboratorsAndReplied(t *testing.T) {
	f, srv := newFake(t)
	f.on["com.atproto.repo.listRecords"] = func(c call) (int, any) {
		if c.Query["collection"] != "org.tangled.graph.collaborator" || c.Query["repo"] != repoDID {
			return 400, map[string]any{"error": "InvalidRequest"}
		}
		return 200, map[string]any{"cursor": nil, "records": []any{
			map[string]any{"uri": "at://" + repoDID + "/org.tangled.graph.collaborator/" + botDID, "value": map[string]any{}},
			map[string]any{"uri": "at://" + repoDID + "/org.tangled.graph.collaborator/did:plc:friend", "value": map[string]any{}},
		}}
	}
	ticket := "at://" + repoDID + "/" + NSIDTicket + "/9"
	f.on["org.tangled.feed.listComments"] = func(c call) (int, any) {
		return 200, map[string]any{"items": []any{
			map[string]any{"uri": "at://x/c/1", "editor": "did:plc:owner", "body": map[string]any{"text": "/fire bogus"}},
			map[string]any{"uri": "at://x/c/2", "editor": botDID, "replyTo": map[string]any{"uri": "at://x/c/1", "cid": "c"}, "body": map[string]any{"text": "no"}},
		}}
	}
	c, r := client(t, srv)
	got, err := c.Collaborators(context.Background(), r)
	if err != nil || !reflect.DeepEqual(got, []string{botDID, "did:plc:friend"}) {
		t.Errorf("collaborators = %v, %v", got, err)
	}
	if ok, err := c.Replied(context.Background(), ticket, "at://x/c/1"); err != nil || !ok {
		t.Errorf("replied to c/1 = %v, %v", ok, err)
	}
	if ok, _ := c.Replied(context.Background(), ticket, "at://x/c/2"); ok {
		t.Error("replied to its own comment?")
	}
	c.handles = map[string]string{"did:plc:owner": "rcy.sh"}
	if h := c.Handle(context.Background(), "did:plc:owner"); h != "rcy.sh" {
		t.Errorf("cached handle = %q", h)
	}
}

// TestCommentOnAMovedSubject: a comment naming an older version of its
// ticket is refused by the knot; Comment reads the current version and
// tries again.
func TestCommentOnAMovedSubject(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	f.on["com.atproto.repo.getRecord"] = func(c call) (int, any) {
		return 200, map[string]any{"uri": "at://" + repoDID + "/" + NSIDTicket + "/6", "cid": "c6-new", "value": map[string]any{"state": "open"}}
	}
	create := f.on["com.atproto.repo.createRecord"]
	f.on["com.atproto.repo.createRecord"] = func(c call) (int, any) {
		if c.Body["collection"] == NSIDComment {
			if cid := c.Body["record"].(map[string]any)["subject"].(map[string]any)["cid"]; cid != "c6-new" {
				return 400, map[string]any{"error": "InvalidRequest", "message": "The subject's strongRef CID is " + cid.(string) + ", but the record now has version c6-new"}
			}
		}
		return create(c)
	}
	cl, r := client(t, srv)
	ref, err := cl.Comment(context.Background(), r, StrongRef{URI: "at://" + repoDID + "/" + NSIDTicket + "/6", CID: "c6-old"}, nil, "hi")
	if err != nil || ref.CID == "" {
		t.Fatalf("comment = %+v, %v", ref, err)
	}
	var tries int
	for _, c := range f.callsTo("com.atproto.repo.createRecord") {
		if c.Body["collection"] == NSIDComment {
			tries++
		}
	}
	if tries != 2 {
		t.Errorf("%d comment writes, want 2 (refused, then the current version)", tries)
	}
}

func TestSetDefaultBranch(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	c, r := client(t, srv)
	if err := c.SetDefaultBranch(context.Background(), r, "main"); err != nil {
		t.Fatal(err)
	}
	calls := f.callsTo("org.tangled.git.setDefaultBranch")
	tok := f.callsTo("com.atproto.server.getServiceAuth")
	if len(calls) != 1 || calls[0].Body["repo"] != repoDID || calls[0].Body["branch"] != "main" || calls[0].Auth != "Bearer svc-org.tangled.git.setDefaultBranch" ||
		len(tok) != 1 || tok[0].Query["lxm"] != "org.tangled.git.setDefaultBranch" {
		t.Errorf("calls = %+v; token %+v", calls, tok)
	}
}

func TestPullAndPatch(t *testing.T) {
	f, srv := newFake(t)
	f.writes()
	f.on["org.tangled.review.submitPatch"] = func(c call) (int, any) {
		return 200, map[string]any{"uri": "at://" + repoDID + "/org.tangled.review.patch/bafyp", "cid": "bafyp"}
	}
	c, r := client(t, srv)
	pull, err := c.CreatePull(context.Background(), r, "Add a README", "For #5.", "main")
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	for _, cr := range f.callsTo("com.atproto.repo.createRecord") {
		if cr.Body["collection"] == NSIDTicket {
			rec = cr.Body["record"].(map[string]any)
		}
	}
	if rec["targetBranch"] != "main" || rec["state"] != "open" || rec["assignees"] != nil {
		t.Errorf("pull record = %v", rec)
	}
	patch, err := c.SubmitPatch(context.Background(), r, pull.URI, "aaa", "bbb", "orange/5-readme")
	if err != nil || patch.CID != "bafyp" {
		t.Fatalf("patch = %+v, %v", patch, err)
	}
	sp := f.callsTo("org.tangled.review.submitPatch")
	p := sp[0].Body["patch"].(map[string]any)
	if sp[0].Body["repo"] != repoDID || sp[0].Auth != "Bearer svc-org.tangled.review.submitPatch" || p["ticket"] != "9" ||
		p["base"].(map[string]any)["oid"] != "aaa" || p["head"].(map[string]any)["oid"] != "bbb" || p["sourceRepo"] != repoDID || p["sourceBranch"] != "orange/5-readme" {
		t.Errorf("submitPatch = %+v", sp[0])
	}
	attested := false
	for _, cr := range f.callsTo("com.atproto.repo.createRecord") {
		if cr.Body["collection"] == NSIDAttestation && cr.Body["record"].(map[string]any)["subject"].(map[string]any)["cid"] == "bafyp" {
			attested = true
		}
	}
	if !attested {
		t.Error("the patch wasn't attested")
	}
}
