package main

import (
	"flag"
	"reflect"
	"testing"
)

func TestSplitTitle(t *testing.T) {
	for in, want := range map[string][2]string{
		"Dark mode\n\nUse CSS vars.\n\n" + scissors + "\n# ignored\n": {"Dark mode", "Use CSS vars."},
		"\n\n# Dark mode\nline two\n":                                 {"Dark mode", "line two"},
		newTemplate("r"):                                              {"", ""},
	} {
		title, body := splitTitle(in)
		if title != want[0] || body != want[1] {
			t.Errorf("splitTitle(%q) = %q, %q; want %q, %q", in, title, body, want[0], want[1])
		}
	}
}

func TestSameRemote(t *testing.T) {
	for _, pair := range [][2]string{
		{"git@tangled.org:rcy.sh/test\n", "git@tangled.org:rcy.sh/test"},
		{"https://tangled.org/@rcy.sh/test", "git@tangled.org:rcy.sh/test"},
		{"https://tangled.sh/rcy.sh/test.git", "git@tangled.org:rcy.sh/test"},
		{"git@github.com:me/app.git", "git@github.com:me/app"},
	} {
		if !sameRemote(pair[0], pair[1]) {
			t.Errorf("sameRemote(%q, %q) = false", pair[0], pair[1])
		}
	}
	if sameRemote("git@tangled.org:rcy.sh/test", "git@tangled.org:rcy.sh/other") {
		t.Error("different repos matched")
	}
}

func TestParseInterspersed(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	m := fs.String("m", "", "")
	pos := parse(fs, []string{"3", "revise", "-m", "smaller"})
	if !reflect.DeepEqual(pos, []string{"3", "revise"}) || *m != "smaller" {
		t.Errorf("pos %v, -m %q", pos, *m)
	}
}
