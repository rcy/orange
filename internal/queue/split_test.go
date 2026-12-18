package queue

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"orange/internal/item"
)

func splitParent(t *testing.T, path, repo, parent string, titles ...string) {
	t.Helper()
	var steps []item.Step
	for _, ti := range titles {
		steps = append(steps, item.Step{Title: ti, Request: "Do " + ti + "."})
	}
	fm := "---\nrepo: " + repo + "\n"
	if parent != "" {
		fm += "parent: " + parent + "\n"
	}
	fm += "state: build\n---\n"
	write(t, path, fm+"the job\n\n## Split (2026-12-16 03:00)\n\n"+item.FormatSplit("too big", steps)+"\n")
}

func TestSplitItemNaming(t *testing.T) {
	repo := t.TempDir()
	if err := exec.Command("git", "init", "-q", repo).Run(); err != nil {
		t.Skip("git not available")
	}
	q := newTestQueue(t)
	write(t, filepath.Join(q.completed, "9-other.md"), "---\nstate: done\n---\nx\n")
	parent := filepath.Join(q.root, "5-big-job.md")
	splitParent(t, parent, repo, "", "Add A", "Add B", "Add C")

	if err := q.splitItem(parent); err != nil {
		t.Fatal(err)
	}
	want := []string{"10-5-add-a", "11-5-add-b", "12-5-add-c"}
	for i, c := range want {
		p := filepath.Join(q.root, c+".md")
		fm, err := item.Frontmatter(p)
		if err != nil {
			t.Fatalf("child %s: %v", c, err)
		}
		if fm["parent"] != "5-big-job" {
			t.Errorf("%s parent = %q", c, fm["parent"])
		}
		wantAfter := ""
		if i > 0 {
			wantAfter = want[i-1]
		}
		if fm["after"] != wantAfter {
			t.Errorf("%s after = %q, want %q", c, fm["after"], wantAfter)
		}
	}
	if s, err := q.itemState(parent); err != nil || s != "split" {
		t.Errorf("parent state = %q, %v", s, err)
	}
	data, _ := os.ReadFile(parent)
	for _, c := range want {
		if !strings.Contains(string(data), "`"+c+"`") {
			t.Errorf("Split into note missing %s", c)
		}
	}

	// Splitting a child again lists every ancestor, closest first.
	child := filepath.Join(q.root, "10-5-add-a.md")
	splitParent(t, child, repo, "5-big-job", "Part one", "Part two")
	if err := q.splitItem(child); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"13-10-5-part-one", "14-10-5-part-two"} {
		fm, err := item.Frontmatter(filepath.Join(q.root, c+".md"))
		if err != nil {
			t.Fatalf("grandchild %s: %v", c, err)
		}
		if fm["parent"] != "10-5-add-a" {
			t.Errorf("%s parent = %q", c, fm["parent"])
		}
	}
}

func TestLineageNumbers(t *testing.T) {
	q := newTestQueue(t)
	write(t, filepath.Join(q.root, "1-root.md"), "---\nstate: split\n---\nx\n")
	write(t, filepath.Join(q.completed, "2-1-mid.md"), "---\nparent: 1-root\nstate: done\n---\nx\n")
	leaf := filepath.Join(q.root, "4-2-1-leaf.md")
	write(t, leaf, "---\nparent: 2-1-mid\nstate: plan\n---\nx\n")
	orphan := filepath.Join(q.root, "7-orphan.md")
	write(t, orphan, "---\nparent: 3-gone\nstate: plan\n---\nx\n")
	write(t, filepath.Join(q.root, "ANN-1-x.md"), "---\nparent: 1-root\nstate: plan\n---\nx\n")
	ann := filepath.Join(q.root, "8-1-y.md")
	write(t, ann, "---\nparent: ANN-1-x\nstate: plan\n---\nx\n")

	for _, tc := range []struct {
		path string
		want []string
	}{
		{filepath.Join(q.root, "1-root.md"), []string{"1"}},
		{leaf, []string{"4", "2", "1"}},
		{orphan, []string{"7"}},
		{ann, []string{"8", "1"}},
	} {
		if got := q.lineageNumbers(tc.path); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("lineageNumbers(%s) = %v, want %v", filepath.Base(tc.path), got, tc.want)
		}
	}
}
