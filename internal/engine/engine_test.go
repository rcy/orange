package engine

import (
	"context"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"orange/internal/agent/agenttest"
	"orange/internal/domain"
	"orange/internal/remote"
	"orange/internal/service"
)

var me = domain.Actor{Kind: domain.KindHuman, ID: "rcy", Source: "test"}

// world is a service with one repo ("app", from a local bare remote whose
// test command is `sh test.sh`), an engine using a fake claude, and a
// person's clone of the remote ("mine") to merge with.
type world struct {
	svc    *service.Service
	eng    *Engine
	fake   *agenttest.Fake
	remote string
	mine   string
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newWorld(t *testing.T) *world {
	t.Helper()
	for k, v := range map[string]string{"GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@t", "GIT_COMMITTER_NAME": "t", "GIT_COMMITTER_EMAIL": "t@t"} {
		t.Setenv(k, v)
	}
	dir := t.TempDir()
	w := &world{remote: filepath.Join(dir, "remote.git"), mine: filepath.Join(dir, "mine")}
	git(t, "", "init", "-q", "--bare", "-b", "main", w.remote)
	git(t, "", "clone", "-q", w.remote, w.mine)
	os.WriteFile(filepath.Join(w.mine, "test.sh"), []byte("test ! -f broken\n"), 0o644)
	git(t, w.mine, "add", "-A")
	git(t, w.mine, "commit", "-q", "-m", "first")
	git(t, w.mine, "push", "-q", "origin", "main")

	svc, err := service.Open(filepath.Join(dir, "home"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	if _, err := svc.AddAccount("orange.test", "git"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.AddRepo(remote.Remote{Name: "app", Forge: remote.Git, URL: "file://" + w.remote}, "", "sh test.sh"); err != nil {
		t.Fatal(err)
	}
	w.svc = svc
	w.fake = agenttest.New(t)
	w.eng = New(svc, Config{Claude: w.fake.Bin, Log: log.New(io.Discard, "", 0)})
	return w
}

// item creates an item and fires start, so it waits in plan.
func (w *world) item(t *testing.T, title string) service.Item {
	t.Helper()
	it, err := w.svc.CreateItem("app", title, "Do the thing.", me)
	if err != nil {
		t.Fatal(err)
	}
	if it, err = w.svc.Fire("app", it.Number, "start", me, "", nil); err != nil {
		t.Fatal(err)
	}
	return it
}

func (w *world) get(t *testing.T, n int) service.Item {
	t.Helper()
	it, err := w.svc.Item("app", n)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func lastSection(it service.Item) service.Section {
	if len(it.Sections) == 0 {
		return service.Section{}
	}
	return it.Sections[len(it.Sections)-1]
}

func (w *world) planned(t *testing.T, title string) service.Item {
	t.Helper()
	it := w.item(t, title)
	w.fake.Respond(agenttest.Init(), agenttest.Text("Reading."), agenttest.Result(map[string]any{"plan": "## Summary\n\nAdd b.txt."}, 0.1))
	w.eng.Step(context.Background(), false)
	it = w.get(t, it.Number)
	if it.State != "plan-review" {
		t.Fatalf("after planning: %s, want plan-review; %+v", it.State, lastSection(it))
	}
	return it
}

func (w *world) coded(t *testing.T, title string) service.Item {
	t.Helper()
	it := w.planned(t, title)
	if _, err := w.svc.Fire("app", it.Number, "approve", me, "plan-review", nil); err != nil {
		t.Fatal(err)
	}
	w.fake.Before("echo work > b.txt")
	w.fake.Respond(agenttest.Init(), agenttest.ToolUse("Write", map[string]any{"file_path": "b.txt"}),
		agenttest.Result(map[string]any{"status": "done", "summary": "Added b.txt.", "commit_message": "Add b.txt"}, 0.3))
	w.eng.Step(context.Background(), false)
	it = w.get(t, it.Number)
	if it.State != "code-review" {
		t.Fatalf("after coding: %s, want code-review; %s", it.State, lastSection(it).Body)
	}
	return it
}

func TestPlan(t *testing.T) {
	w := newWorld(t)
	it := w.planned(t, "Add b")
	if s := lastSection(it); s.Kind != "plan" || !strings.Contains(s.Body, "Add b.txt.") {
		t.Errorf("plan section = %+v", s)
	}
	if len(it.Runs) != 1 || it.Runs[0].Stage != "plan" || it.Runs[0].Outcome != "done" || it.Runs[0].CostUSD != 0.1 || it.Runs[0].Messages != 3 {
		t.Errorf("runs = %+v", it.Runs)
	}
	if !strings.Contains(w.fake.Stdin(), "# Add b") {
		t.Errorf("the agent got:\n%s", w.fake.Stdin())
	}
	if want, _ := filepath.EvalSymlinks(w.eng.worktreeFor(it)); w.fake.Cwd() != want {
		t.Errorf("ran in %s, want the item's worktree %s", w.fake.Cwd(), want)
	}
	if args := strings.Join(w.fake.Args(), " "); !strings.Contains(args, "Bash(sh test.sh:*)") {
		t.Errorf("the planner can't run the tests: %s", args)
	}
	tr, _ := w.svc.Transcript(it.Runs[0].ID)
	if !strings.Contains(tr.Started.Input, "# Add b") || len(tr.Messages) != 3 {
		t.Errorf("transcript: input %q, %d messages", tr.Started.Input, len(tr.Messages))
	}
}

func TestPlanFails(t *testing.T) {
	w := newWorld(t)
	it := w.item(t, "Too hard")
	w.fake.Respond(agenttest.Init(), agenttest.Failure("error_max_turns", 1.25))
	w.eng.Step(context.Background(), false)
	it = w.get(t, it.Number)
	if it.State != "plan-blocked" {
		t.Fatalf("state %s, want plan-blocked", it.State)
	}
	if s := lastSection(it); !strings.Contains(s.Body, "orange run ") || !strings.Contains(s.Body, "orange retry 1") {
		t.Errorf("note = %s", s.Body)
	}
	if r := it.Runs[0]; r.Outcome != "failed" || r.CostUSD != 1.25 {
		t.Errorf("run = %+v", r)
	}
	// It waits for you; another step doesn't retry it.
	w.eng.Step(context.Background(), false)
	if it = w.get(t, 1); it.State != "plan-blocked" || len(it.Runs) != 1 {
		t.Errorf("after another step: %s with %d runs", it.State, len(it.Runs))
	}
}

func TestCode(t *testing.T) {
	w := newWorld(t)
	it := w.coded(t, "Add b")
	b := it.Branch
	if b == nil || b.Name != "orange/1-add-b" || b.HeadSHA == "" || b.BaseSHA == "" {
		t.Fatalf("branch = %+v", b)
	}
	if got := git(t, "", "--git-dir", w.remote, "rev-parse", "refs/heads/orange/1-add-b"); got != b.HeadSHA {
		t.Errorf("remote branch at %s, want %s", got, b.HeadSHA)
	}
	if got := git(t, "", "--git-dir", w.remote, "show", b.HeadSHA+":b.txt"); got != "work" {
		t.Errorf("b.txt on the branch = %q", got)
	}
	if got := git(t, "", "--git-dir", w.remote, "log", "-1", "--format=%s", b.HeadSHA); got != "Add b.txt" {
		t.Errorf("commit message = %q", got)
	}
	if s := lastSection(it); s.Kind != "implemented" || !strings.Contains(s.Body, "`sh test.sh` passed") {
		t.Errorf("note = %s", s.Body)
	}
	if len(it.Runs) != 2 || it.Runs[1].Stage != "implement" || it.Runs[1].Outcome != "done" {
		t.Errorf("runs = %+v", it.Runs)
	} // Any command but git.
	args := w.fake.Args()
	allowed, denied := after(args, "--allowedTools"), after(args, "--disallowedTools")
	if !slices.Contains(allowed, "Bash") || !slices.Contains(denied, "Bash(git:*)") || !slices.Contains(denied, "mcp__*") {
		t.Errorf("implementer rules: allowed %v, denied %v", allowed, denied)
	}
}

// after is the values of a variadic flag in args.
func after(args []string, flag string) []string {
	var out []string
	for i, a := range args {
		if a == flag {
			for _, v := range args[i+1:] {
				if strings.HasPrefix(v, "--") {
					break
				}
				out = append(out, v)
			}
		}
	}
	return out
}

func TestCodeBlocked(t *testing.T) {
	w := newWorld(t)
	it := w.planned(t, "Ask")
	w.svc.Fire("app", 1, "approve", me, "", nil)
	w.fake.Before("echo half > half.txt")
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"status": "blocked", "summary": "Unclear.", "questions": []string{"Which file?"}}, 0.2))
	w.eng.Step(context.Background(), false)
	it = w.get(t, 1)
	if it.State != "code-blocked" {
		t.Fatalf("state %s", it.State)
	}
	s := lastSection(it)
	if !strings.Contains(s.Body, "- Which file?") || !strings.Contains(s.Body, "wip: ask") || !strings.Contains(s.Body, "is pushed") {
		t.Errorf("note = %s", s.Body)
	}
	if it.Branch == nil {
		t.Error("the wip wasn't pushed")
	}
	if it.Runs[1].Outcome != "blocked" {
		t.Errorf("run = %+v", it.Runs[1])
	}
}

func TestCodeTestsFail(t *testing.T) {
	w := newWorld(t)
	w.planned(t, "Break it")
	w.svc.Fire("app", 1, "approve", me, "", nil)
	w.fake.Before("echo x > broken")
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"status": "done", "summary": "Done.", "commit_message": "Break"}, 0.2))
	w.eng.Step(context.Background(), false)
	it := w.get(t, 1)
	if it.State != "code-blocked" || lastSection(it).Heading != "Tests failed" {
		t.Errorf("state %s, note %+v", it.State, lastSection(it))
	}
}

func TestCodeNeedsATestCommand(t *testing.T) {
	w := newWorld(t)
	w.svc.SetRepoField("app", "test", "")
	w.planned(t, "Untested")
	w.svc.Fire("app", 1, "approve", me, "", nil)
	w.eng.Step(context.Background(), false)
	it := w.get(t, 1)
	if it.State != "code-blocked" || lastSection(it).Heading != "No test command" || len(it.Runs) != 1 {
		t.Errorf("state %s, note %+v, runs %d", it.State, lastSection(it), len(it.Runs))
	}
}

func TestMergeDetected(t *testing.T) {
	w := newWorld(t)
	it := w.coded(t, "Add b")
	w.eng.Step(context.Background(), true)
	if w.get(t, 1).State != "code-review" {
		t.Fatal("marked merged before anything landed")
	}
	// Squash-merge it on the "forge".
	git(t, w.mine, "pull", "-q", "origin", "main")
	git(t, w.mine, "fetch", "-q", "origin")
	git(t, w.mine, "merge", "-q", "--squash", "origin/"+it.Branch.Name)
	git(t, w.mine, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "Squashed")
	git(t, w.mine, "push", "-q", "origin", "main")

	w.eng.Step(context.Background(), false)
	if w.get(t, 1).State != "code-review" {
		t.Error("checked for merges on a step that shouldn't")
	}
	w.eng.Step(context.Background(), true)
	it = w.get(t, 1)
	if it.State != "done" {
		t.Fatalf("state %s, want done", it.State)
	}
	if s := lastSection(it); s.Kind != "merged" || !strings.Contains(s.Body, "applied") || !strings.Contains(s.Body, "Deleted `orange/1-add-b` on the remote") {
		t.Errorf("note = %s", s.Body)
	}
	if _, err := os.Stat(w.eng.worktreeFor(it)); err == nil {
		t.Error("worktree not removed")
	}
}

func TestRecover(t *testing.T) {
	w := newWorld(t)
	it := w.item(t, "Interrupted")
	w.svc.Fire("app", 1, "start", Me, "plan", nil)
	id, _ := w.svc.StartRun(it.ID, "plan", "p", "in", nil, "", Me)
	w.eng.Recover()
	it = w.get(t, 1)
	if it.State != "plan-blocked" || lastSection(it).Heading != "Interrupted" {
		t.Errorf("state %s, note %+v", it.State, lastSection(it))
	}
	if r, _ := w.svc.FindRun(id.String()); r.Running || r.Outcome != "failed" {
		t.Errorf("run = %+v", r)
	}
}

// TestRunWakes: a running engine picks up an item as soon as you start it.
func TestRunWakes(t *testing.T) {
	w := newWorld(t)
	w.eng.cfg.Interval = time.Hour
	w.fake.Respond(agenttest.Init(), agenttest.Result(map[string]any{"plan": "A plan."}, 0))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- w.eng.Run(ctx) }()
	defer func() { cancel(); <-done }()

	w.item(t, "Wake up")
	for i := 0; i < 100; i++ {
		if w.get(t, 1).State == "plan-review" {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("still %s", w.get(t, 1).State)
}

// TestStopMidRun: stopping orange stops the agent promptly and records
// nothing more; Recover blocks the item when orange starts again.
func TestStopMidRun(t *testing.T) {
	w := newWorld(t)
	w.item(t, "Slow")
	w.fake.Delay("1")
	w.fake.Respond(agenttest.Init(), agenttest.Text("1"), agenttest.Text("2"), agenttest.Text("3"), agenttest.Text("4"),
		agenttest.Result(map[string]any{"plan": "late"}, 0))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.eng.Step(ctx, false); close(done) }()
	time.Sleep(1500 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("Step didn't return after the stop")
	}
	it := w.get(t, 1)
	if it.State != "planning" || len(it.Runs) != 1 || !it.Runs[0].Running {
		t.Fatalf("after the stop: %s, runs %+v", it.State, it.Runs)
	}
	w.eng.Recover()
	if it = w.get(t, 1); it.State != "plan-blocked" || lastSection(it).Heading != "Interrupted" || it.Runs[0].Running {
		t.Errorf("after recovery: %s, %+v, runs %+v", it.State, lastSection(it), it.Runs)
	}
}

// TestCommitIdentity: the work is committed
// as the account, with trailers naming the item, the run and who asked.
func TestCommitIdentity(t *testing.T) {
	w := newWorld(t)
	// The world sets GIT_AUTHOR_* for its own commits; they'd override the
	// clone's config, which is what's under test. (t.Setenv restores them.)
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		os.Unsetenv(k)
	}
	it := w.coded(t, "Add b")
	got := git(t, "", "--git-dir", w.remote, "log", "-1", "--format=%an <%ae>|%cn <%ce>|%B", it.Branch.HeadSHA)
	parts := strings.SplitN(got, "|", 3)
	if parts[0] != "orange.test <orange.test>" || parts[1] != "orange.test <orange.test>" {
		t.Errorf("author|committer = %s|%s", parts[0], parts[1])
	}
	run := it.Runs[len(it.Runs)-1].ID.String()[:8]
	for _, want := range []string{"Add b.txt\n\n", "Orange-Item: app#1", "Orange-Run: " + run, "Requested-by: rcy"} {
		if !strings.Contains(parts[2], want) {
			t.Errorf("message lacks %q:\n%s", want, parts[2])
		}
	}
}

// TestNoAccountNoWork: with no account the engine fetches, runs and pushes
// nothing; items wait for one.
func TestNoAccountNoWork(t *testing.T) {
	w := newWorld(t)
	if _, err := w.svc.RemoveAccount(); err != nil {
		t.Fatal(err)
	}
	w.item(t, "Waits")
	w.eng.Step(context.Background(), true)
	if it := w.get(t, 1); it.State != "plan" || len(it.Runs) != 0 || w.fake.Ran() {
		t.Errorf("worked without an account: %s, %d runs, agent ran %v", it.State, len(it.Runs), w.fake.Ran())
	}
}

// TestAbandonMidRun: abandoned while the agent plans, the result is
// dropped and what was made for the item is cleaned up.
func TestAbandonMidRun(t *testing.T) {
	w := newWorld(t)
	w.item(t, "Changed my mind")
	w.fake.Delay("0.5")
	w.fake.Respond(agenttest.Init(), agenttest.Text("1"), agenttest.Text("2"), agenttest.Result(map[string]any{"plan": "too late"}, 0.1))
	done := make(chan struct{})
	go func() { w.eng.Step(context.Background(), false); close(done) }()
	for w.get(t, 1).State != "planning" {
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := w.svc.Fire("app", 1, "abandon", me, "", nil); err != nil {
		t.Fatal(err)
	}
	<-done
	it := w.get(t, 1)
	if it.State != "abandoned" || lastSection(it).Kind != "cleanup" {
		t.Fatalf("state %s, last section %+v", it.State, lastSection(it))
	}
	for _, s := range it.Sections {
		if s.Kind == "plan" {
			t.Error("the late plan was recorded")
		}
	}
	if _, err := os.Stat(w.eng.worktreeFor(it)); err == nil {
		t.Error("worktree not removed")
	}
	// Cleaned up once.
	w.eng.Step(context.Background(), false)
	n := 0
	for _, s := range w.get(t, 1).Sections {
		if s.Kind == "cleanup" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d cleanup sections", n)
	}
}

// TestAbandonInReview: a pushed branch is deleted from the remote too.
func TestAbandonInReview(t *testing.T) {
	w := newWorld(t)
	it := w.coded(t, "Add b")
	if _, err := w.svc.Fire("app", 1, "abandon", me, "code-review", &domain.Section{Kind: "note", Body: "not needed after all"}); err != nil {
		t.Fatal(err)
	}
	w.eng.Step(context.Background(), false)
	if s := lastSection(w.get(t, 1)); s.Kind != "cleanup" || !strings.Contains(s.Body, "Deleted `"+it.Branch.Name+"` on the remote") {
		t.Errorf("cleanup = %+v", s)
	}
	if out, _ := exec.Command("git", "--git-dir", w.remote, "branch", "--list", it.Branch.Name).Output(); len(out) != 0 {
		t.Error("remote branch still there")
	}
	// The engine may not abandon.
	if _, err := w.svc.Fire("app", 1, "abandon", Me, "", nil); err == nil {
		t.Error("the engine abandoned an item")
	}
}
