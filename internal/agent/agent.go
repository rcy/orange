// Package agent runs `claude -p` in an explicitly minimal environment and
// checks, from its init event, that the environment is what was asked for.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Event holds the fields orange reads from claude's stream-json output.
type Event struct {
	Type              string            `json:"type"`
	Subtype           string            `json:"subtype"`
	Tools             []string          `json:"tools"`
	MCPServers        []json.RawMessage `json:"mcp_servers"`
	IsError           bool              `json:"is_error"`
	Result            string            `json:"result"`
	StructuredOutput  json.RawMessage   `json:"structured_output"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
	TotalCostUSD      float64           `json:"total_cost_usd"`
}

// Run describes one `claude -p` invocation.
type Run struct {
	Ctx       context.Context       // if set, the agent is stopped when it's done
	Bin       string                // the claude binary (default "claude"; tests use a fake)
	Dir       string                // working directory
	Input     string                // text piped on stdin (the item), if Stdin isn't set
	Stdin     string                // a file piped on stdin instead (the legacy queue)
	Prompt    string                // passed as the -p argument
	LogPath   string                // if set, stream-json output is copied here (the legacy queue)
	OnMessage func(json.RawMessage) // if set, called with each stream-json message as it arrives
	Tools     []string              // built-in tools that may exist (--tools)
	InitExtra []string              // tools other flags add (e.g. StructuredOutput)
	Allowed   []string              // --allowedTools permission rules, one per entry
	Extra     []string              // more flags
	MaxTurns  string
}

// Start runs claude in an explicitly minimal environment, hands each
// stream-json message to OnMessage (and the log, if any), and returns the
// final result event.
//
//	--restricted          ignore user/project/local settings (inherited allow
//	                      rules); confine file tools to the working directory
//	--tools               only these built-in tools exist at all
//	--strict-mcp-config   no MCP servers (none passed via --mcp-config)
//
// If the init event shows any tool outside r.Tools or any MCP server, the
// agent and everything it spawned are killed before it does anything else.
// A non-success result is an error.
func (r Run) Start() (*Event, error) {
	args := []string{"-p", r.Prompt,
		"--restricted",
		"--tools", strings.Join(r.Tools, ","),
		"--disallowedTools", "mcp__*",
		"--strict-mcp-config",
		"--permission-mode", "dontAsk",
		"--max-turns", r.MaxTurns,
		"--output-format", "stream-json", "--verbose",
	}
	args = append(args, r.Extra...)
	// Last, since the flag takes a variable number of values. Separate
	// values, so a rule like Bash(cmd a,b:*) survives intact.
	args = append(append(args, "--allowedTools"), r.Allowed...)
	bin := r.Bin
	if bin == "" {
		bin = "claude"
	}
	cmd := exec.Command(bin, args...)
	cmd.Dir = r.Dir
	cmd.Stderr = os.Stderr
	// Own process group, so an abort also kills anything claude spawned.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second

	if r.Stdin != "" {
		in, err := os.Open(r.Stdin)
		if err != nil {
			return nil, err
		}
		defer in.Close()
		cmd.Stdin = in
	} else {
		cmd.Stdin = strings.NewReader(r.Input)
	}

	var logFile io.Writer = io.Discard
	if r.LogPath != "" {
		f, err := os.Create(r.LogPath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		logFile = f
	}

	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting claude: %w", err)
	}
	exited := make(chan struct{})
	defer close(exited)
	if r.Ctx != nil {
		go func() {
			select {
			case <-r.Ctx.Done():
				// Stop it and everything it started; insist after a grace period.
				syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
				select {
				case <-time.After(5 * time.Second):
					syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				case <-exited:
				}
			case <-exited:
			}
		}()
	}

	var (
		sawInit bool
		last    *Event // last result event
		envErr  error
	)
	br := bufio.NewReader(out)
	for {
		line, readErr := br.ReadBytes('\n')
		if len(line) > 0 {
			logFile.Write(line)
			msg := bytes.TrimSpace(line)
			if r.OnMessage != nil && json.Valid(msg) {
				r.OnMessage(json.RawMessage(append([]byte{}, msg...)))
			}
			var ev Event
			if json.Unmarshal(msg, &ev) == nil {
				switch {
				case ev.Type == "system" && ev.Subtype == "init" && !sawInit:
					sawInit = true
					envErr = CheckInit(ev, append(slices.Clone(r.Tools), r.InitExtra...))
				case ev.Type == "result":
					last = &ev
				}
			}
			if envErr == nil && !sawInit && ev.Type != "" && ev.Type != "system" {
				envErr = errors.New("no init event before agent output")
			}
			if envErr != nil {
				syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				break
			}
		}
		if readErr != nil {
			break
		}
	}
	waitErr := cmd.Wait()
	if envErr != nil {
		// Second sweep: a child forked while the first kill was landing
		// escapes it but is still in the group.
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	switch {
	case envErr != nil:
		return nil, fmt.Errorf("environment check failed; run aborted: %w", envErr)
	case !sawInit:
		return nil, errors.New("environment check failed: no init event seen")
	case waitErr != nil:
		return last, fmt.Errorf("claude: %w", waitErr)
	case last == nil:
		return nil, errors.New("no result (none)")
	case last.Subtype != "success" || last.IsError:
		return last, fmt.Errorf("no successful result (%s)", last.Subtype)
	}
	return last, nil
}

// CheckInit rejects any tool outside allowed and any MCP server.
func CheckInit(ev Event, allowed []string) error {
	var extra []string
	for _, t := range ev.Tools {
		if !slices.Contains(allowed, t) {
			extra = append(extra, t)
		}
	}
	if len(extra) > 0 || len(ev.MCPServers) > 0 {
		return fmt.Errorf("unexpected tools %v, %d MCP server(s)", extra, len(ev.MCPServers))
	}
	return nil
}
