// Package remote turns what you pass to `orange init` into a repo the
// service can clone and push to.
//
// A Tangled repo is named the way Tangled shows it, owner/name, where owner
// is a handle (rcy.sh, optionally written @rcy.sh) or a DID. It maps to the
// SSH remote git@tangled.org:owner/name; orange needs no Tangled API to
// clone or push. Anything else that git understands as a remote (a URL with
// a scheme, scp-style user@host:path, or an absolute local path) is taken
// as a plain git remote, named after its last path element.
package remote

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// Forges a remote can belong to.
const (
	Tangled = "tangled" // a repo on tangled.org, named owner/name
	Git     = "git"     // any other git remote; orange only clones and pushes
)

// TangledHost is the SSH host Tangled repos are cloned from and pushed to.
const TangledHost = "tangled.org"

// Remote is a repo the service can register.
type Remote struct {
	Name  string // how orange refers to it: owner/name on Tangled, else the URL's last element
	Forge string // Tangled or Git
	URL   string // the git remote orange clones from and pushes to
}

// Parse returns the remote arg names. See the package comment for the
// forms it accepts.
func Parse(arg string) (Remote, error) {
	arg = strings.TrimSpace(arg)
	switch {
	case arg == "":
		return Remote{}, errors.New("no remote given; use owner/name for a Tangled repo, or a git URL")
	case strings.HasPrefix(arg, "did:"), strings.HasPrefix(arg, "@"):
		return parseTangled(arg)
	case strings.Contains(arg, "://"), strings.HasPrefix(arg, "/"), isSCP(arg):
		return parseGit(arg)
	}
	return parseTangled(arg)
}

// isSCP reports whether arg is scp-style user@host:path or host:path: a
// colon before any slash. A DID also has one, so Parse checks for those
// first.
func isSCP(arg string) bool {
	colon := strings.Index(arg, ":")
	slash := strings.Index(arg, "/")
	return colon > 0 && (slash < 0 || colon < slash)
}

// parseTangled parses owner/name.
func parseTangled(arg string) (Remote, error) {
	owner, name, ok := strings.Cut(strings.TrimPrefix(arg, "@"), "/")
	name = strings.TrimSuffix(name, ".git")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return Remote{}, fmt.Errorf("%q is not a Tangled repo (owner/name) or a git URL", arg)
	}
	if strings.HasPrefix(owner, "did:") {
		if strings.Count(owner, ":") < 2 {
			return Remote{}, fmt.Errorf("%q: %q is not a DID", arg, owner)
		}
	} else if !strings.Contains(owner, ".") || strings.ContainsAny(owner, ":@ ") {
		return Remote{}, fmt.Errorf("%q: owner %q is not a handle (like rcy.sh) or a DID", arg, owner)
	}
	if strings.ContainsAny(name, ": ") {
		return Remote{}, fmt.Errorf("%q: %q is not a repo name", arg, name)
	}
	full := owner + "/" + name
	return Remote{Name: full, Forge: Tangled, URL: "git@" + TangledHost + ":" + full}, nil
}

// parseGit takes arg as a plain git remote.
func parseGit(arg string) (Remote, error) {
	p := arg
	if _, rest, ok := strings.Cut(p, "://"); ok {
		p = rest
	} else if isSCP(p) {
		_, p, _ = strings.Cut(p, ":")
	}
	name := strings.TrimSuffix(path.Base(strings.TrimRight(p, "/")), ".git")
	if name == "" || name == "." || name == "/" {
		return Remote{}, fmt.Errorf("%q: can't tell the repo's name from it", arg)
	}
	return Remote{Name: name, Forge: Git, URL: arg}, nil
}
