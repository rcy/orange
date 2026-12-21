package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"orange/internal/agent/agenttest"
)

// theirs lands a change to b.txt on main that conflicts with the item's.
func (w *world) theirs(t *testing.T) {
	t.Helper()
	git(t, w.mine, "pull", "-q", "origin", "main")
	os.WriteFile(filepath.Join(w.mine, "b.txt"), []byte("theirs\n"), 0o644)
	git(t, w.mine, "add", "b.txt")
	git(t, w.mine, "commit", "-q", "-m", "their b")
	git(t, w.mine, "push", "-q", "origin", "main")
}

// resolves makes the fake agent resolve a conflicted b.txt (and commit
// the merge, if commit).
func (w *world) resolves(commit bool) {
	sh := `if grep -q '^<<<<<<<' b.txt 2>/dev/null; then printf 'both\n' > b.txt`
	if commit {
		sh += `; git add b.txt && git commit -q --no-edit`
	}
	w.fake.Before(sh + "; fi")
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"status": "done", "summary": "Kept both.", "commit_message": "x"}, 0.2))
}

func TestConflictInReview(t *testing.T) {
	for _, commit := range []bool{true, false} {
		w := newWorld(t)
		it := w.coded(t, "Add b")
		w.theirs(t)
		w.resolves(commit)
		w.eng.Step(context.Background(), true)  // finds the conflict
		w.eng.Step(context.Background(), false) // resolves it
		it = w.get(t, it.Number)
		if it.State != "code-review" {
			t.Fatalf("commit=%v: %s; %s", commit, it.State, lastSection(it).Body)
		}
		var conflict bool
		for _, s := range it.Sections {
			conflict = conflict || s.Kind == "conflict" && strings.Contains(s.Body, "- `b.txt`")
		}
		if s := lastSection(it); !conflict || s.Kind != "resolved" || !strings.Contains(s.Body, "Kept both.") {
			t.Errorf("commit=%v: sections %+v", commit, it.Sections)
		}
		head := it.Branch.HeadSHA
		if got := git(t, "", "--git-dir", w.remote, "show", head+":b.txt"); got != "both" {
			t.Errorf("commit=%v: b.txt = %q", commit, got)
		}
		git(t, "", "--git-dir", w.remote, "merge-base", "--is-ancestor", "main", head)
		if r := it.Runs[len(it.Runs)-1]; r.Stage != "resolve" || r.Outcome != "done" {
			t.Errorf("commit=%v: run %+v", commit, r)
		}
		if args := strings.Join(w.fake.Args(), " "); !strings.Contains(args, "Bash(git push:*)") || !strings.Contains(args, "- b.txt") {
			t.Errorf("commit=%v: resolver args %s", commit, args)
		}
	}
}

// TestConflictWhenCoding: a revise whose branch no longer merges with the
// base resolves the conflict first, then codes.
func TestConflictWhenCoding(t *testing.T) {
	w := newWorld(t)
	it := w.coded(t, "Add b")
	w.theirs(t)
	w.svc.Fire("app", it.Number, "revise", me, "code-review", nil)
	w.resolves(false)
	w.eng.Step(context.Background(), false)
	it = w.get(t, it.Number)
	var path []string
	for _, h := range it.History {
		path = append(path, h.To)
	}
	got := strings.Join(path, " ")
	if !strings.HasSuffix(got, "code coding merge-conflict merge-conflict-resolving code coding code-review") {
		t.Errorf("history: %s; %s", got, lastSection(it).Body)
	}
}

func TestConflictBlocked(t *testing.T) {
	w := newWorld(t)
	it := w.coded(t, "Add b")
	w.theirs(t)
	w.fake.Before("")
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"status": "blocked", "summary": "Both sides rewrite it.", "questions": []string{"Which wins?"}}, 0.1))
	w.eng.Step(context.Background(), true)
	w.eng.Step(context.Background(), false)
	it = w.get(t, it.Number)
	if s := lastSection(it); it.State != "code-blocked" || !strings.Contains(s.Body, "Which wins?") || !strings.Contains(s.Body, "The merge was aborted") {
		t.Errorf("%s: %s", it.State, s.Body)
	}
	if strings.Contains(git(t, w.eng.worktreeFor(it), "status"), "merge") {
		t.Error("the merge wasn't aborted")
	}
}
