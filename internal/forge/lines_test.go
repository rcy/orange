package forge

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseLineRefs(t *testing.T) {
	// As Tangled writes it (from rcy.sh/test's pull request 8).
	got := ParseLineRefs("[`README.md:9-13`](<https://tangled.org/rcy.sh/test/pulls/8/0#file-README.md:R9-13>) don't include the haiku here")
	if len(got) != 1 || got[0] != (LineRef{Pull: 8, Round: 0, Path: "README.md", New: true, From: 9, To: 13}) {
		t.Errorf("got %+v", got)
	}
	got = ParseLineRefs("[`a/b c.go:4`](<https://tangled.org/x/y/pulls/3/1#file-a/b%20c.go:L4>) and [x](https://tangled.org/x/y/pulls/3/1#file-d.go:R2-1)")
	if len(got) != 1 || got[0] != (LineRef{Pull: 3, Round: 1, Path: "a/b c.go", New: false, From: 4, To: 4}) {
		t.Errorf("got %+v", got)
	}
	if got := ParseLineRefs("see https://tangled.org/x/y/pulls/3"); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

// TestLineCommentsQuoteTheLines: a comment on lines of the pull request
// becomes a note that quotes those lines, as they were in that round.
func TestLineCommentsQuoteTheLines(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.tw.issue(5, "Add a README", "open", botDID)
	f.p.Step(ctx)
	repo, _ := f.svc.Repo(repoName)
	os.WriteFile(filepath.Join(repo.Dir, "README.md"), []byte("one\ntwo\nthree\nfour\n"), 0o644)
	for _, args := range [][]string{{"add", "README.md"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "readme"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo.Dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	head, _ := exec.Command("git", "-C", repo.Dir, "rev-parse", "HEAD").Output()
	f.toReview(t, strings.TrimSpace(string(head)))
	f.p.Step(ctx)
	it := f.item(t, 5)
	if it.Pull == nil {
		t.Fatal("no pull request")
	}
	n := strings.TrimPrefix(it.Pull.URL, "https://tangled.org/"+repoName+"/pulls/")
	f.tw.comment(it.Pull.Ref, ownerDID, "[`README.md:2-3`](<https://tangled.org/"+repoName+"/pulls/"+n+"/0#file-README.md:R2-3>) say it once")
	f.p.Step(ctx)
	it = f.item(t, 5)
	note := it.Sections[len(it.Sections)-1].Body
	if !strings.Contains(note, "On `README.md`, lines 2-3 (new version, round 1 of the pull request):\n\n```\n2  two\n3  three\n```") ||
		!strings.HasSuffix(note, "say it once") {
		t.Errorf("note:\n%s", note)
	}
}
