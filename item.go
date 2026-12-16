package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// frontmatter returns the key: value pairs between the leading --- lines.
func frontmatter(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	fm := map[string]string{}
	s := bufio.NewScanner(f)
	if s.Scan() && s.Text() == "---" {
		for s.Scan() && s.Text() != "---" {
			if k, v, ok := strings.Cut(s.Text(), ":"); ok {
				fm[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	return fm, s.Err()
}

// repoFor returns the `repo:` value from the item's frontmatter, with ~
// expanded, or fallback when there is none.
func repoFor(path, fallback string) (string, error) {
	fm, err := frontmatter(path)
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

// appendSection appends "## <heading> (<timestamp>)" and body to the item.
func appendSection(path, heading, body string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(f, "\n\n## %s (%s)\n\n%s\n", heading, time.Now().Format("2006-01-02 15:04"), strings.TrimSpace(body))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// git runs git in dir and returns its trimmed stdout.
func git(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

func logPathFor(dir, name, stage string) string {
	stamp := time.Now().Format("20060102-150405")
	return fmt.Sprintf("%s/%s-%s-%s.jsonl", dir, strings.TrimSuffix(name, ".md"), stage, stamp)
}
