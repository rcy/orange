package domain

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/rcy/evoke"

	"orange/internal/workflow"
)

var (
	me     = Actor{Kind: KindHuman, ID: "rcy", Source: "test"}
	engine = Actor{Kind: KindEngine, Source: "test"}
	repoID = uuid.New()
)

// do handles cmd on agg and applies the events it returns, as the store
// would after recording them.
func do(t *testing.T, agg evoke.Aggregate, cmd evoke.Command) ([]evoke.Event, error) {
	t.Helper()
	evs, err := agg.HandleCommand(cmd)
	if err != nil {
		return nil, err
	}
	for _, e := range evs {
		if err := agg.Apply(e); err != nil {
			t.Fatalf("Apply(%T): %v", e, err)
		}
	}
	return evs, nil
}

func must(t *testing.T, agg evoke.Aggregate, cmd evoke.Command) []evoke.Event {
	t.Helper()
	evs, err := do(t, agg, cmd)
	if err != nil {
		t.Fatalf("%T: %v", cmd, err)
	}
	return evs
}

func newItem(t *testing.T) *Item {
	t.Helper()
	it := NewItem(uuid.New(), workflow.Default)
	must(t, it, CreateItem{ID: it.ID, RepoID: repoID, Number: 1, Slug: "dark-mode", Title: "Dark mode", Body: "Add it.", Actor: me})
	return it
}

func TestRepo(t *testing.T) {
	r := NewRepo(uuid.New())
	if _, err := do(t, r, SetRepoField{ID: r.ID, Key: "test", Value: "go test ./..."}); !errors.Is(err, ErrNotFound) {
		t.Errorf("set on unregistered repo: %v, want ErrNotFound", err)
	}
	if _, err := do(t, r, RegisterRepo{ID: r.ID, Name: "rcy.sh/test", Forge: "tangled", URL: "git@tangled.org:rcy.sh/test"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("register without base: %v, want ErrInvalid", err)
	}
	reg := RegisterRepo{ID: r.ID, Name: "rcy.sh/test", Forge: "tangled", URL: "git@tangled.org:rcy.sh/test", Base: "main"}
	must(t, r, reg)
	if _, err := do(t, r, reg); !errors.Is(err, ErrExists) {
		t.Errorf("second register: %v, want ErrExists", err)
	}
	must(t, r, SetRepoField{ID: r.ID, Key: "test", Value: "go test ./..."})
	if r.Test != "go test ./..." || r.Base != "main" {
		t.Errorf("repo = %+v", r.RepoRegistered)
	}
	if _, err := do(t, r, SetRepoField{ID: r.ID, Key: "url", Value: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("set url: %v, want ErrInvalid", err)
	}
	if _, err := do(t, r, SetRepoField{ID: r.ID, Key: "base", Value: ""}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty base: %v, want ErrInvalid", err)
	}
}

func TestCreateItem(t *testing.T) {
	it := newItem(t)
	if it.State != "draft" {
		t.Errorf("new item in %q, want draft", it.State)
	}
	if _, err := do(t, it, CreateItem{ID: it.ID, RepoID: repoID, Number: 1, Slug: "x", Title: "X", Actor: me}); !errors.Is(err, ErrExists) {
		t.Errorf("create twice: %v, want ErrExists", err)
	}
	blank := NewItem(uuid.New(), workflow.Default)
	if _, err := do(t, blank, CreateItem{ID: blank.ID, RepoID: repoID, Number: 1, Slug: "x", Title: "  ", Actor: me}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no title: %v, want ErrInvalid", err)
	}
	if _, err := do(t, blank, CreateItem{ID: blank.ID, Number: 1, Slug: "x", Title: "X", Actor: me}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no repo: %v, want ErrInvalid", err)
	}
	if _, err := do(t, blank, Fire{ID: blank.ID, Signal: "start", Actor: me}); !errors.Is(err, ErrNotFound) {
		t.Errorf("fire on missing item: %v, want ErrNotFound", err)
	}
}

// TestWalk moves an item through the whole default workflow, each event
// fired by the actor that owns the state it leaves.
func TestWalk(t *testing.T) {
	it := newItem(t)
	for _, step := range []struct {
		signal string
		actor  Actor
		to     string
	}{
		{"start", me, "plan"},
		{"start", engine, "planning"},
		{"done", engine, "plan-review"},
		{"revise", me, "plan"},
		{"start", engine, "planning"},
		{"done", engine, "plan-review"},
		{"approve", me, "code"},
		{"start", engine, "coding"},
		{"blocked", engine, "code-blocked"},
		{"retry", me, "code"},
		{"start", engine, "coding"},
		{"done", engine, "code-review"},
		{"revise", me, "code"},
		{"start", engine, "coding"},
		{"done", engine, "code-review"},
		{"merged", engine, "done"},
	} {
		from := it.State
		evs := must(t, it, Fire{ID: it.ID, Signal: step.signal, Actor: step.actor, ExpectState: from})
		tr, ok := evs[len(evs)-1].(Transitioned)
		if !ok || tr.From != from || tr.To != step.to || tr.Actor != step.actor {
			t.Fatalf("%s --%s--> got %+v, want to %s", from, step.signal, evs[len(evs)-1], step.to)
		}
		if it.State != step.to {
			t.Fatalf("after %s: state %s, want %s", step.signal, it.State, step.to)
		}
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "start", Actor: engine}); !errors.Is(err, ErrBadSignal) {
		t.Errorf("signal out of done: %v, want ErrBadSignal", err)
	}
}

// TestPlanBlocked: a failed planning run waits for you instead of going
// straight back to plan.
func TestPlanBlocked(t *testing.T) {
	it := newItem(t)
	for _, f := range []Fire{
		{ID: it.ID, Signal: "start", Actor: me},
		{ID: it.ID, Signal: "start", Actor: engine},
		{ID: it.ID, Signal: "fail", Actor: engine, Note: &Section{Kind: "blocked", Body: "the agent failed"}},
	} {
		must(t, it, f)
	}
	if it.State != "plan-blocked" {
		t.Fatalf("after a failed plan: %s, want plan-blocked", it.State)
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "retry", Actor: engine}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("engine retries: %v, want ErrNotAllowed", err)
	}
	must(t, it, Fire{ID: it.ID, Signal: "retry", Actor: me})
	if it.State != "plan" {
		t.Errorf("after retry: %s, want plan", it.State)
	}
}

// TestMergedByEither: you can say a branch was merged, as the engine can.
func TestMergedByEither(t *testing.T) {
	it := newItem(t)
	for _, f := range []Fire{
		{ID: it.ID, Signal: "start", Actor: me},
		{ID: it.ID, Signal: "start", Actor: engine},
		{ID: it.ID, Signal: "done", Actor: engine},
		{ID: it.ID, Signal: "approve", Actor: me},
		{ID: it.ID, Signal: "start", Actor: engine},
		{ID: it.ID, Signal: "done", Actor: engine},
	} {
		must(t, it, f)
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "revise", Actor: engine}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("engine revises: %v, want ErrNotAllowed", err)
	}
	must(t, it, Fire{ID: it.ID, Signal: "merged", Actor: me, ExpectState: "code-review"})
	if it.State != "done" {
		t.Errorf("after merged: %s", it.State)
	}
}

func TestFireRules(t *testing.T) {
	it := newItem(t)
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "approve", Actor: me}); !errors.Is(err, ErrBadSignal) {
		t.Errorf("approve a draft: %v, want ErrBadSignal", err)
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "abandon", Actor: engine}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("engine abandons a draft: %v, want ErrNotAllowed", err)
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "start", Actor: Actor{}}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("no actor kind: %v, want ErrNotAllowed", err)
	}
	must(t, it, Fire{ID: it.ID, Signal: "start", Actor: me})
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "start", Actor: me}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("human claims a plan: %v, want ErrNotAllowed", err)
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "start", Actor: engine, ExpectState: "draft"}); !errors.Is(err, ErrConflict) {
		t.Errorf("stale ExpectState: %v, want ErrConflict", err)
	}
	if it.State != "plan" {
		t.Errorf("rejected commands moved the item to %s", it.State)
	}
}

func TestFireWithNote(t *testing.T) {
	it := newItem(t)
	evs := must(t, it, Fire{ID: it.ID, Signal: "start", Actor: me, Note: &Section{Kind: "feedback", Body: "  use css vars \n"}})
	if len(evs) != 2 {
		t.Fatalf("got %d events, want section + transition", len(evs))
	}
	sec, ok := evs[0].(SectionAppended)
	if !ok || sec.Heading != "Feedback" || sec.Body != "use css vars" || sec.Actor != me {
		t.Errorf("section = %+v", evs[0])
	}
	if _, ok := evs[1].(Transitioned); !ok {
		t.Errorf("second event = %T, want Transitioned", evs[1])
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "start", Actor: engine, Note: &Section{Kind: "note"}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("empty note: %v, want ErrInvalid", err)
	}
	if it.State != "plan" {
		t.Errorf("a bad note still moved the item to %s", it.State)
	}
}

func TestSetItemFieldAndSection(t *testing.T) {
	it := newItem(t)
	must(t, it, SetItemField{ID: it.ID, Key: "test", Value: "make test", Actor: me})
	must(t, it, SetItemField{ID: it.ID, Key: "title", Value: "Dark mode toggle", Actor: me})
	if it.Test != "make test" || it.Title != "Dark mode toggle" {
		t.Errorf("fields: test %q, title %q", it.Test, it.Title)
	}
	if _, err := do(t, it, SetItemField{ID: it.ID, Key: "state", Value: "done", Actor: me}); !errors.Is(err, ErrInvalid) {
		t.Errorf("set state as a field: %v, want ErrInvalid", err)
	}
	evs := must(t, it, AppendSection{ID: it.ID, Section: Section{Kind: "note", Heading: "Context", Body: "see #3"}, Actor: me})
	if sec := evs[0].(SectionAppended); sec.Heading != "Context" {
		t.Errorf("heading = %q, want the one given", sec.Heading)
	}
}

// TestStoreRoundTrip records through evoke's SQLite store and handler, so
// the events survive JSON and come back as the pointer types Apply expects.
func TestStoreRoundTrip(t *testing.T) {
	store, err := evoke.NewFileStore(filepath.Join(t.TempDir(), "orange.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	RegisterEvents(store)

	repos := evoke.NewAggregateHandler(store, func(id uuid.UUID) evoke.Aggregate { return NewRepo(id) })
	items := evoke.NewAggregateHandler(store, func(id uuid.UUID) evoke.Aggregate { return NewItem(id, workflow.Default) })

	rid := uuid.New()
	if err := repos.Handle(RegisterRepo{ID: rid, Name: "r", Forge: "git", URL: "file:///r", Base: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := repos.Handle(RegisterRepo{ID: rid, Name: "r", Forge: "git", URL: "file:///r", Base: "main"}); !errors.Is(err, ErrExists) {
		t.Errorf("second register of the same ID through the store: %v, want ErrExists", err)
	}
	id := uuid.New()
	for _, cmd := range []evoke.Command{
		CreateItem{ID: id, RepoID: rid, Number: 1, Slug: "s", Title: "T", Body: "b", Actor: me},
		Fire{ID: id, Signal: "start", Actor: me, Note: &Section{Kind: "note", Body: "go"}},
		Fire{ID: id, Signal: "start", Actor: engine, ExpectState: "plan"},
	} {
		if err := items.Handle(cmd); err != nil {
			t.Fatalf("%T: %v", cmd, err)
		}
	}
	if err := items.Handle(Fire{ID: id, Signal: "start", Actor: engine, ExpectState: "plan"}); !errors.Is(err, ErrConflict) {
		t.Errorf("replayed state is wrong: %v, want ErrConflict", err)
	}

	recs, err := store.LoadStream(id)
	if err != nil {
		t.Fatal(err)
	}
	it := NewItem(id, workflow.Default)
	for _, rec := range recs {
		if err := it.Apply(rec.Event); err != nil {
			t.Fatal(err)
		}
	}
	if len(recs) != 4 || it.State != "planning" || it.Title != "T" || it.RepoID != rid {
		t.Errorf("%d records, state %s, title %q", len(recs), it.State, it.Title)
	}
}

func TestMark(t *testing.T) {
	err := Mark(errors.New("clone failed"), ErrInvalid)
	if err.Error() != "clone failed" || !errors.Is(err, ErrInvalid) || errors.Is(err, ErrNotFound) {
		t.Errorf("Mark = %q (Is invalid %v)", err, errors.Is(err, ErrInvalid))
	}
	if Mark(nil, ErrInvalid) != nil {
		t.Error("Mark(nil) != nil")
	}
}

func TestRun(t *testing.T) {
	r := NewRun(uuid.New())
	item := uuid.New()
	start := StartRun{ID: r.ID, ItemID: item, Stage: "plan", Prompt: "p", Input: "# item", Tools: []string{"Read"}, Actor: engine}
	if _, err := do(t, r, StartRun{ID: r.ID, ItemID: item, Stage: "plan", Actor: me}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a human starts a run: %v, want ErrNotAllowed", err)
	}
	if _, err := do(t, r, FinishRun{ID: r.ID, Outcome: "done", Actor: engine}); !errors.Is(err, ErrNotFound) {
		t.Errorf("finish before start: %v, want ErrNotFound", err)
	}
	evs := must(t, r, start)
	if s := evs[0].(RunStarted); s.ItemID != item || s.Input != "# item" {
		t.Errorf("started = %+v", s)
	}
	if _, err := do(t, r, start); !errors.Is(err, ErrExists) {
		t.Errorf("start twice: %v, want ErrExists", err)
	}
	if _, err := do(t, r, FinishRun{ID: r.ID, Outcome: "great", Actor: engine}); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown outcome: %v, want ErrInvalid", err)
	}
	must(t, r, FinishRun{ID: r.ID, Outcome: "done", CostUSD: 0.12, Actor: engine})
	if _, err := do(t, r, FinishRun{ID: r.ID, Outcome: "done", Actor: engine}); !errors.Is(err, ErrConflict) {
		t.Errorf("finish twice: %v, want ErrConflict", err)
	}
}

func TestNewRunOutput(t *testing.T) {
	small := json.RawMessage(`{"type":"assistant"}`)
	out, err := NewRunOutput(small)
	if err != nil || string(out.Message) != string(small) || out.Truncated {
		t.Errorf("small = %+v, %v", out, err)
	}
	if _, err := NewRunOutput(json.RawMessage(`{"type":`)); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad JSON: %v, want ErrInvalid", err)
	}
	big := json.RawMessage(`{"text":"` + strings.Repeat("x", MaxRunMessage) + `"}`)
	out, err = NewRunOutput(big)
	if err != nil || !out.Truncated || out.Bytes != len(big) || !json.Valid(out.Message) || len(out.Message) > MaxRunMessage+64 {
		t.Errorf("big: truncated %v, bytes %d, valid %v, stored %d; err %v", out.Truncated, out.Bytes, json.Valid(out.Message), len(out.Message), err)
	}
}

func TestRecordPushAndPrompts(t *testing.T) {
	it := newItem(t)
	if _, err := do(t, it, RecordPush{ID: it.ID, Branch: "orange/1-x", HeadSHA: "abc", Remote: "r", Actor: me}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("a human records a push: %v, want ErrNotAllowed", err)
	}
	if _, err := do(t, it, RecordPush{ID: it.ID, Branch: "orange/1-x", Actor: engine}); !errors.Is(err, ErrInvalid) {
		t.Errorf("push without a head: %v, want ErrInvalid", err)
	}
	must(t, it, RecordPush{ID: it.ID, Branch: "orange/1-x", BaseSHA: "b", HeadSHA: "abc", Remote: "r", Actor: engine})

	r := NewRepo(uuid.New())
	must(t, r, RegisterRepo{ID: r.ID, Name: "r", Forge: "git", URL: "file:///r", Base: "main"})
	must(t, r, SetRepoPrompt{ID: r.ID, Stage: "plan", Text: "Plan carefully."})
	if _, err := do(t, r, SetRepoPrompt{ID: r.ID, Stage: "merge", Text: "x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("prompt for an unknown stage: %v, want ErrInvalid", err)
	}
}

// TestRefsOnce: what came from outside orange (an issue, a comment) is
// taken in once, however often it is offered.
func TestRefsOnce(t *testing.T) {
	it := NewItem(uuid.New(), workflow.Default)
	must(t, it, CreateItem{ID: it.ID, RepoID: repoID, Number: 9, Slug: "s", Title: "T", Actor: me, Ref: "at://repo/ticket/9"})
	note := AppendSection{ID: it.ID, Section: Section{Kind: "comment", Body: "hi"}, Actor: me, Ref: "at://repo/comment/1"}
	must(t, it, note)
	if _, err := do(t, it, note); !errors.Is(err, ErrExists) {
		t.Errorf("same comment twice: %v, want ErrExists", err)
	}
	fire := Fire{ID: it.ID, Signal: "start", Actor: me, Ref: "at://repo/comment/2"}
	evs := must(t, it, fire)
	if tr := evs[len(evs)-1].(Transitioned); tr.Ref != fire.Ref {
		t.Errorf("transition ref = %q", tr.Ref)
	}
	if _, err := do(t, it, Fire{ID: it.ID, Signal: "abandon", Actor: me, Ref: fire.Ref}); !errors.Is(err, ErrExists) {
		t.Errorf("same /fire twice: %v, want ErrExists", err)
	}
	must(t, it, MarkHandled{ID: it.ID, Ref: "at://repo/comment/3", Actor: engine})
	if _, err := do(t, it, AppendSection{ID: it.ID, Section: Section{Kind: "comment", Body: "x"}, Actor: me, Ref: "at://repo/comment/3"}); !errors.Is(err, ErrExists) {
		t.Errorf("a handled comment taken in again: %v, want ErrExists", err)
	}
	// Without a ref, nothing is deduplicated.
	must(t, it, AppendSection{ID: it.ID, Section: Section{Kind: "note", Body: "a"}, Actor: me})
	must(t, it, AppendSection{ID: it.ID, Section: Section{Kind: "note", Body: "a"}, Actor: me})
}
