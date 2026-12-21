// Package gitutil runs git for the orange service: its clones of the repos
// it works on, and the per-item worktrees made from them. It knows nothing
// about items.
package gitutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const testTimeout = 30 * time.Minute

// Run runs git in dir and returns its trimmed stdout.
func Run(dir string, args ...string) (string, error) {
	out, err := gitCommand(append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// WipCommit commits any uncommitted changes in the worktree with message
// msg and returns the short sha, or "" if there was nothing to commit.
func WipCommit(wt, msg string) (string, error) {
	dirty, err := Run(wt, "status", "--porcelain")
	if err != nil || dirty == "" {
		return "", err
	}
	if _, err := Run(wt, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := Run(wt, "commit", "-q", "-m", msg); err != nil {
		return "", err
	}
	return Run(wt, "rev-parse", "--short", "HEAD")
}

// SyncWithRef merges ref (a branch, or a remote-tracking branch such as
// origin/main) into the worktree's branch if the branch is behind it. It
// returns a description of what it merged (or "" if already up to date). On
// a conflict it aborts the merge, leaving the worktree as it was, and
// returns a markdown note for the human instead, ending with resume: what to
// do once it's resolved.
func SyncWithRef(wt, ref, branch, resume string) (merged, conflict string, err error) {
	if _, err := Run(wt, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return "", "", fmt.Errorf("%s does not exist", ref)
	}
	if gitCommand("-C", wt, "merge-base", "--is-ancestor", ref, "HEAD").Run() == nil {
		return "", "", nil // already contains everything on ref
	}
	commits, err := Run(wt, "log", "--oneline", "-n", "20", "HEAD.."+ref)
	if err != nil {
		return "", "", err
	}
	n := len(strings.Split(commits, "\n"))

	msg := fmt.Sprintf("Merge %s into %s", ref, branch)
	out, mergeErr := gitCommand("-C", wt, "merge", "--no-edit", "-m", msg, ref).CombinedOutput()
	if mergeErr == nil {
		return fmt.Sprintf("merged %d commit(s) from %s into %s", n, ref, branch), "", nil
	}

	files, _ := Run(wt, "diff", "--name-only", "--diff-filter=U")
	if abortErr := gitCommand("-C", wt, "merge", "--abort").Run(); abortErr != nil {
		return "", "", fmt.Errorf("merging %s failed, and `git merge --abort` also failed (%v); check %s by hand:\n\n```text\n%s\n```", ref, abortErr, wt, Tail(string(out), 40))
	}
	if files == "" { // failed for a reason other than conflicts
		return "", "", fmt.Errorf("merging %s into %s failed (aborted):\n\n```text\n%s\n```", ref, branch, Tail(string(out), 40))
	}

	var b strings.Builder
	fmt.Fprintf(&b, "`%s` has moved on since this branch was made, and merging it into `%s` conflicts in:\n\n", ref, branch)
	for _, f := range strings.Split(files, "\n") {
		fmt.Fprintf(&b, "- `%s`\n", f)
	}
	fmt.Fprintf(&b, "\nCommits on `%s` not yet on the branch (newest first, up to 20):\n\n```text\n%s\n```\n\n", ref, commits)
	fmt.Fprintf(&b, "The merge was aborted, so the worktree is as it was and the agent did not run. To resolve it:\n\n")
	fmt.Fprintf(&b, "```sh\ncd %s\ngit merge %s\n# fix the conflicts, then\ngit commit\n```\n\n%s", wt, ref, resume)
	return "", b.String(), nil
}

// RunTests runs testCmd with sh in dir and returns its combined output.
func RunTests(dir, testCmd string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", testCmd)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// Tail returns the last n lines of s.
func Tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// resolve returns path with symlinks resolved (macOS /tmp → /private/tmp),
// so it compares equal to what git prints.
func resolve(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	return path
}

// RemoteHead returns the branch a remote's HEAD points at (its default
// branch), asking the remote with `git ls-remote --symref`. It fails if the
// remote can't be read, so it also checks that url is reachable. An empty
// remote has no HEAD branch. sshCommand, if set, is the ssh git uses (to
// offer one account's key only).
func RemoteHead(url, sshCommand string) (string, error) {
	cmd := gitCommand(append(sshConfig(sshCommand), "ls-remote", "--symref", url, "HEAD")...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("reading %s: %w: %s", url, err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("reading %s: %w", url, err)
	}
	for _, l := range strings.Split(string(out), "\n") {
		// ref: refs/heads/main	HEAD
		if target, ok := strings.CutPrefix(l, "ref: refs/heads/"); ok {
			if branch, _, ok := strings.Cut(target, "\t"); ok {
				return branch, nil
			}
		}
	}
	return "", fmt.Errorf("%s has no default branch (is it empty?)", url)
}

// Clone clones url into dir (which must not exist, or be empty), checking
// out branch. It never prompts for credentials: a remote that needs them
// gets them from sshCommand (an account's key), else from ssh-agent or a
// credential helper. sshCommand is used for the clone only; SetConfig puts
// it in the clone's config for what follows.
func Clone(url, branch, dir, sshCommand string) error {
	cmd := gitCommand(append(sshConfig(sshCommand), "clone", "--quiet", "--branch", branch, url, dir)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clone %s: %w: %s", url, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// sshConfig is the -c options for one git command that talks to a remote:
// no credential helpers (they'd offer yours over https), and sshCommand,
// if set, as the ssh to use.
func sshConfig(sshCommand string) []string {
	opts := []string{"-c", "credential.helper="}
	if sshCommand != "" {
		opts = append(opts, "-c", "core.sshCommand="+sshCommand)
	}
	return opts
}

// NoSSH is the ssh command for a clone when orange has no account: it
// refuses, so nothing ever connects with your own keys.
const NoSSH = "sh -c 'echo orange has no account, so it does not connect to remotes: orange account add HANDLE >&2; exit 1'"

// SSHCommand is the ssh git should use to offer only the key in keyFile:
// not the agent's keys, not ~/.ssh's defaults. A forge that maps keys to
// accounts (Tangled's knot) then sees exactly that account.
func SSHCommand(keyFile string) string {
	return "ssh -i '" + strings.ReplaceAll(keyFile, "'", `'\''`) + "' -o IdentitiesOnly=yes -o IdentityAgent=none"
}

// SetConfig sets key to value in the repo at dir (its .git/config, which
// its worktrees share).
func SetConfig(dir, key, value string) error {
	_, err := Run(dir, "config", "--local", key, value)
	return err
}

// UnsetConfig removes key from the repo at dir's config, if it is set.
func UnsetConfig(dir, key string) error {
	if _, err := Run(dir, "config", "--local", "--get", key); err != nil {
		return nil // not set
	}
	_, err := Run(dir, "config", "--local", "--unset-all", key)
	return err
}

// gitCommand is git with args, run in an environment that can only use
// what orange configures: no prompts, and none of the variables through
// which your own credentials or identity would get in. GIT_SSH and
// GIT_SSH_COMMAND would override the clone's core.sshCommand (orange's
// key); SSH_AUTH_SOCK is your agent; the askpass helpers would supply
// passwords; GIT_AUTHOR_*/GIT_COMMITTER_* would override the commit
// identity; GIT_CONFIG_* could inject any config.
func gitCommand(args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Env = safeEnv()
	return cmd
}

// unsafeEnv are the variables gitCommand drops: exact names, and prefixes
// (ending in _).
var unsafeEnv = []string{
	"GIT_SSH", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "SSH_AUTH_SOCK", "SSH_ASKPASS", "GIT_ASKPASS",
	"GIT_AUTHOR_", "GIT_COMMITTER_", "GIT_CONFIG_", "GIT_TERMINAL_PROMPT",
}

// agentUnsafeEnv are credentials beyond git's, kept from agents.
var agentUnsafeEnv = []string{"SSH_AGENT_PID", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITLAB_TOKEN", "GIT_TOKEN", "TANGLED_"}

// AgentEnv is the environment agents run in: orange's own (so claude
// finds its login), without anything that would let a command act as you
// or as orange on a remote: no SSH agent, askpass, credential helpers,
// git identity or forge tokens. git there can't use SSH at all, and reads
// no global or system config (so no credential helper); orange does all
// the git that reaches a remote. Files in your home (~/.ssh keys) are
// still readable: that needs a sandbox.
func AgentEnv() []string {
	var env []string
outer:
	for _, kv := range safeEnv() {
		name, _, _ := strings.Cut(kv, "=")
		for _, u := range agentUnsafeEnv {
			if name == u || strings.HasSuffix(u, "_") && strings.HasPrefix(name, u) {
				continue outer
			}
		}
		env = append(env, kv)
	}
	return append(env, "GIT_SSH_COMMAND=false", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
}

func safeEnv() []string {
	var env []string
outer:
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		for _, u := range unsafeEnv {
			if name == u || strings.HasSuffix(u, "_") && strings.HasPrefix(name, u) {
				continue outer
			}
		}
		env = append(env, kv)
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}
