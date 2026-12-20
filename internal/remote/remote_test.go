package remote

import "testing"

func TestParse(t *testing.T) {
	for in, want := range map[string]Remote{
		"rcy.sh/test":       {Name: "rcy.sh/test", Forge: Tangled, URL: "git@tangled.org:rcy.sh/test"},
		"@rcy.sh/test":      {Name: "rcy.sh/test", Forge: Tangled, URL: "git@tangled.org:rcy.sh/test"},
		" rcy.sh/test.git ": {Name: "rcy.sh/test", Forge: Tangled, URL: "git@tangled.org:rcy.sh/test"},
		"did:plc:nxyg33pemzg77dbonijo4boh/test": {Name: "did:plc:nxyg33pemzg77dbonijo4boh/test", Forge: Tangled,
			URL: "git@tangled.org:did:plc:nxyg33pemzg77dbonijo4boh/test"},
		"file:///tmp/x/remote.git":         {Name: "remote", Forge: Git, URL: "file:///tmp/x/remote.git"},
		"ssh://git@example.com/me/app.git": {Name: "app", Forge: Git, URL: "ssh://git@example.com/me/app.git"},
		"https://github.com/me/app/":       {Name: "app", Forge: Git, URL: "https://github.com/me/app/"},
		"git@github.com:me/app.git":        {Name: "app", Forge: Git, URL: "git@github.com:me/app.git"},
		"git@tangled.org:rcy.sh/test":      {Name: "test", Forge: Git, URL: "git@tangled.org:rcy.sh/test"},
		"host:app":                         {Name: "app", Forge: Git, URL: "host:app"},
		"/srv/git/app.git":                 {Name: "app", Forge: Git, URL: "/srv/git/app.git"},
	} {
		got, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("Parse(%q) = %+v, want %+v", in, got, want)
		}
	}
}

func TestParseRejects(t *testing.T) {
	for _, in := range []string{
		"",
		"test",          // no owner
		"rcy/test",      // owner isn't a handle
		"rcy.sh/",       // no name
		"rcy.sh/a/b",    // too many parts
		"did:plc/test",  // not a DID
		"@rcy.sh",       // no name
		"file:///",      // no name
		"rcy.sh/my app", // space in name
	} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", in, got)
		}
	}
}
