package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"orange/internal/item"
)

// repoFor returns the `repo:` value from the item's frontmatter, with ~
// expanded, or fallback when there is none.
func repoFor(path, fallback string) (string, error) {
	fm, err := item.Frontmatter(path)
	if err != nil {
		return "", err
	}
	repo := fm["repo"]
	if repo == "" {
		if fallback == "" {
			return "", errors.New("no 'repo:' in frontmatter, and the queue is not a .orange/ inside a repo")
		}
		repo = fallback
	}
	if repo == "~" || strings.HasPrefix(repo, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		repo = home + repo[1:]
	}
	if err := exec.Command("git", "-C", repo, "rev-parse", "--is-inside-work-tree").Run(); err != nil {
		return "", fmt.Errorf("repo is not a git work tree: %s", repo)
	}
	return repo, nil
}

// defaultRepo is the repo for items without `repo:`: the directory holding
// the queue when the queue is a .orange/ directory, else "" (none).
func (q queue) defaultRepo() string {
	if filepath.Base(q.root) == queueDirName {
		return filepath.Dir(q.root)
	}
	return ""
}
