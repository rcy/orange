package forge

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"orange/internal/domain"
	"orange/internal/service"
	"orange/internal/tangled"
)

// toReview takes issue 5's item from draft to code-review, as the engine
// would, with its branch pushed at head.
func (f *fixture) toReview(t *testing.T, head string) service.Item {
	t.Helper()
	it := f.item(t, 5)
	steps := []struct {
		signal, from string
		by           domain.Actor
		note         *domain.Section
	}{
		{"start", "draft", me, nil},
		{"start", "plan", engineActor, nil},
		{"done", "planning", engineActor, &domain.Section{Kind: "plan", Body: "Add it."}},
		{"approve", "plan-review", me, nil},
	}
	for _, s := range steps {
		if it.State == s.from {
			if _, err := f.svc.Fire(repoName, 5, s.signal, s.by, s.from, s.note); err != nil {
				t.Fatal(err)
			}
			it = f.item(t, 5)
		}
	}
	f.svc.Fire(repoName, 5, "start", engineActor, "code", nil)
	if _, err := f.svc.RecordPush(it.ID, "orange/5-add-a-readme", "base0", head, "origin", engineActor); err != nil {
		t.Fatal(err)
	}
	it, err := f.svc.Fire(repoName, 5, "done", engineActor, "coding", &domain.Section{Kind: "implemented", Heading: "Implemented", Body: "Added README.md (" + head + ")."})
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func (w *tangledWorld) pulls() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []map[string]any
	for _, t := range w.tickets {
		if _, ok := t["value"].(map[string]any)["targetBranch"]; ok {
			out = append(out, t)
		}
	}
	return out
}

func (w *tangledWorld) heads() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, p := range w.patches {
		out = append(out, p["value"].(map[string]any)["head"].(map[string]any)["oid"].(string))
	}
	return out
}

func (w *tangledWorld) setState(uri, state string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.ticket(uri)
	t["state"] = state
	t["value"].(map[string]any)["state"] = state
	w.n++
	t["cid"] = "cid-s" + strings.Repeat("x", w.n)
}

// TestPullRequests: orange opens a pull request when the work is up for
// review, adds a round for each push, takes in comments on it, and
// finishes when it's merged.
func TestPullRequests(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.tw.issue(5, "Add a README", "open", botDID)
	f.p.Step(ctx)
	f.toReview(t, "head1")
	f.p.Step(ctx)
	f.p.Step(ctx)

	pulls := f.tw.pulls()
	if len(pulls) != 1 {
		t.Fatalf("%d pull requests", len(pulls))
	}
	pr := pulls[0]
	v := pr["value"].(map[string]any)
	body := v["body"].(map[string]any)["text"].(string)
	it := f.item(t, 5)
	if v["targetBranch"] != "main" || pr["author"] != botDID || v["title"].(map[string]any)["text"] != "Add a README" ||
		!strings.Contains(body, "Added README.md (head1).") || !strings.Contains(body, "For [#5](https://tangled.org/"+repoName+"/issues/5).") || !strings.Contains(body, pullMarker(it.ID)) {
		t.Errorf("pull request = %v", pr)
	}
	if it.Pull == nil || it.Pull.Ref != pr["uri"] || !strings.HasSuffix(it.Pull.URL, fmt.Sprintf("/pulls/%d", tangled.Number(pr["uri"].(string)))) {
		t.Errorf("item's pull = %+v", it.Pull)
	}
	if got := f.tw.heads(); len(got) != 1 || got[0] != "head1" {
		t.Errorf("rounds = %v", got)
	}
	if posts := strings.Join(f.tw.botPosts(), "\n"); !strings.Contains(posts, fmt.Sprintf("Pull request [#%d](%s) is up for review", tangled.Number(pr["uri"].(string)), it.Pull.URL)) {
		t.Errorf("no pull request post on the issue:\n%s", posts)
	}

	// /revise on the pull request; recoded, pushed again: a second round.
	f.tw.comment(pr["uri"].(string), ownerDID, "/revise shorter, please")
	f.p.Step(ctx)
	if it = f.item(t, 5); it.State != "code" || !strings.Contains(it.Sections[len(it.Sections)-1].Body, "shorter, please") {
		t.Fatalf("after /revise on the pull request: %s", it.State)
	}
	f.toReview(t, "head2")
	f.p.Step(ctx)
	f.p.Step(ctx)
	if got := f.tw.heads(); len(got) != 2 || got[1] != "head2" || len(f.tw.pulls()) != 1 {
		t.Errorf("rounds = %v; %d pull requests", got, len(f.tw.pulls()))
	}

	// Merged on Tangled: done, and the issue completed.
	f.tw.setState(pr["uri"].(string), "completed")
	f.p.Step(ctx)
	f.p.Step(ctx)
	if it = f.item(t, 5); it.State != "done" {
		t.Errorf("after the merge: %s", it.State)
	}
	if s := f.tw.stateOf(5); s != "completed" {
		t.Errorf("issue: %s", s)
	}
}

// TestPullClosed: closing orange's pull request abandons the item; and a
// pull request orange opened but didn't record is found, not reopened.
func TestPullClosed(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.tw.issue(5, "Add a README", "open", botDID)
	f.p.Step(ctx)
	it := f.toReview(t, "head1")
	// Opened before orange stopped, unrecorded.
	f.tw.mu.Lock()
	uri := "at://" + repoDID + "/" + tangled.NSIDTicket + "/77"
	f.tw.tickets = append(f.tw.tickets, map[string]any{"uri": uri, "cid": "c77", "author": botDID, "state": "open",
		"value": map[string]any{"title": map[string]any{"text": "Add a README"}, "body": map[string]any{"text": "x\n\n" + pullMarker(it.ID)},
			"targetBranch": "main", "state": "open"}})
	f.tw.mu.Unlock()
	f.p.Step(ctx)
	if it = f.item(t, 5); it.Pull == nil || it.Pull.Ref != uri || len(f.tw.pulls()) != 1 {
		t.Fatalf("pull = %+v; %d pull requests", it.Pull, len(f.tw.pulls()))
	}
	f.tw.setState(uri, "closed")
	f.p.Step(ctx)
	if it = f.item(t, 5); it.State != "abandoned" {
		t.Errorf("after closing the pull request: %s", it.State)
	}
}

// TestPullFollowsAbandon: abandoned in orange, its pull request is closed.
func TestPullFollowsAbandon(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.tw.issue(5, "Add a README", "open", botDID)
	f.p.Step(ctx)
	f.toReview(t, "head1")
	f.p.Step(ctx)
	f.svc.Fire(repoName, 5, "abandon", me, "", nil)
	f.p.Step(ctx)
	f.p.Step(ctx)
	if pulls := f.tw.pulls(); len(pulls) != 1 || pulls[0]["state"] != "closed" {
		t.Errorf("pull requests = %v", pulls)
	}
}

func TestLinkNumbers(t *testing.T) {
	links := map[int]string{2: "https://x/issues/2", 3: "https://x/pulls/3"}
	got := linkNumbers("Step 1 of 2 is #2. All done: #2, #3, #9; not a#2 or #2x.", links)
	want := "Step 1 of 2 is [#2](https://x/issues/2). All done: [#2](https://x/issues/2), [#3](https://x/pulls/3), #9; not a#2 or #2x."
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}
