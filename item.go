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

// setFrontmatter returns data with key set to value in its frontmatter: the
// key's line is replaced, or added before the closing ---. Without a
// frontmatter block, one holding just the key is prepended.
func setFrontmatter(data []byte, key, value string) []byte {
	entry := key + ": " + value + "\n"
	lines := strings.SplitAfter(string(data), "\n")
	if len(lines) > 0 && strings.TrimRight(lines[0], "\r\n") == "---" {
		for j := 1; j < len(lines); j++ {
			if strings.TrimRight(lines[j], "\r\n") != "---" {
				continue
			}
			for i := 1; i < j; i++ {
				if k, _, ok := strings.Cut(lines[i], ":"); ok && strings.TrimSpace(k) == key {
					lines[i] = entry
					return []byte(strings.Join(lines, ""))
				}
			}
			out := append(append(append([]string{}, lines[:j]...), entry), lines[j:]...)
			return []byte(strings.Join(out, ""))
		}
	}
	return []byte("---\n" + entry + "---\n" + string(data))
}

// writeAtomic replaces path with data through a temporary file in the same
// folder (".<name>.tmp", which mdFiles never lists) and a rename.
func writeAtomic(path string, data []byte) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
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
	_, err = fmt.Fprintf(f, "\n\n## %s (%s)\n\n%s\n", heading, time.Now().Format(stamp),strings.TrimSpace(body))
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
	return stampedPath(dir, name, stage, ".jsonl")
}

// diffPathFor is where a build-review run saves the branch's diff.
func diffPathFor(dir, name string) string {
	return stampedPath(dir, name, "review", ".diff")
}

// stampedPath returns <dir>/<name without .md>-<stage>-<timestamp><ext>.
func stampedPath(dir, name, stage, ext string) string {
	stamp := time.Now().Format("20060102-150405")
	return fmt.Sprintf("%s/%s-%s-%s%s", dir, strings.TrimSuffix(name, ".md"), stage, stamp, ext)
}
