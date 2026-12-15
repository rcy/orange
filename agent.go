package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
)

// event holds the fields tick reads from claude's stream-json output.
type event struct {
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

// agentRun describes one `claude -p` invocation.
type agentRun struct {
	dir       string   // working directory
	stdin     string   // file piped on stdin (the item)
	prompt    string   // passed as the -p argument
	logPath   string   // stream-json output is copied here
	tools     []string // built-in tools that may exist (--tools)
	initExtra []string // tools other flags add (e.g. StructuredOutput)
	allowed   []string // --allowedTools permission rules, one per entry
	extra     []string // more flags
	maxTurns  string
}

// run starts claude in an explicitly minimal environment, tees its
// stream-json output to the log, and returns the final result event.
//
//	--restricted          ignore user/project/local settings (inherited allow
//	                      rules); confine file tools to the working directory
//	--tools               only these built-in tools exist at all
//	--strict-mcp-config   no MCP servers (none passed via --mcp-config)
//
// If the init event shows any tool outside a.tools or any MCP server, the
// agent and everything it spawned are killed before it does anything else.
// A non-success result is an error.
func (a agentRun) run() (*event, error) {
	args := []string{"-p", a.prompt,
		"--restricted",
		"--tools", strings.Join(a.tools, ","),
		"--disallowedTools", "mcp__*",
		"--strict-mcp-config",
		"--permission-mode", "dontAsk",
		"--max-turns", a.maxTurns,
		"--output-format", "stream-json", "--verbose",
	}
	args = append(args, a.extra...)
	// Last, since the flag takes a variable number of values. Separate
	// values, so a rule like Bash(cmd a,b:*) survives intact.
	args = append(append(args, "--allowedTools"), a.allowed...)
	cmd := exec.Command("claude", args...)
	cmd.Dir = a.dir
	cmd.Stderr = os.Stderr
	// Own process group, so an abort also kills anything claude spawned.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 5 * time.Second

	in, err := os.Open(a.stdin)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	cmd.Stdin = in

	logFile, err := os.Create(a.logPath)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()

	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("starting claude: %w", err)
	}

	var (
		sawInit bool
		last    *event // last result event
		envErr  error
	)
	r := bufio.NewReader(out)
	for {
		line, readErr := r.ReadBytes('\n')
		if len(line) > 0 {
			logFile.Write(line)
			var ev event
			if json.Unmarshal(bytes.TrimSpace(line), &ev) == nil {
				switch {
				case ev.Type == "system" && ev.Subtype == "init" && !sawInit:
					sawInit = true
					envErr = checkInit(ev, append(slices.Clone(a.tools), a.initExtra...))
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

// checkInit rejects any tool outside allowed and any MCP server.
func checkInit(ev event, allowed []string) error {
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
