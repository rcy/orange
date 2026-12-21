// Package agenttest is a fake `claude` for tests: a script that records
// what it was run with, optionally edits files in its working directory,
// then prints the stream-json messages the test scripted, as claude -p
// --output-format stream-json would.
package agenttest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const script = `#!/bin/sh
# A fake claude (orange/internal/agent/agenttest).
dir="$(dirname "$0")"
cat > "$dir/stdin"
printf '%s\n' "$@" > "$dir/args"
pwd -P > "$dir/cwd"
[ -f "$dir/before.sh" ] && sh "$dir/before.sh"
delay=0
[ -f "$dir/delay" ] && delay="$(cat "$dir/delay")"
while IFS= read -r line; do
  printf '%s\n' "$line"
  [ "$delay" != 0 ] && sleep "$delay"
done < "$dir/output.jsonl"
[ -f "$dir/exit" ] && exit "$(cat "$dir/exit")"
exit 0
`

// Fake is one fake claude. Bin is its path, for agent.Run.Bin.
type Fake struct {
	Dir string
	Bin string
	t   *testing.T
}

// New installs a fake claude in a temp dir. Until Respond is called it
// prints just an init event and a successful result.
func New(t *testing.T) *Fake {
	t.Helper()
	dir := t.TempDir()
	f := &Fake{Dir: dir, Bin: filepath.Join(dir, "claude"), t: t}
	f.write("claude", script, 0o755)
	f.Respond(Init(), Result(nil, 0))
	return f
}

func (f *Fake) write(name, text string, mode os.FileMode) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, name), []byte(text), mode); err != nil {
		f.t.Fatal(err)
	}
}

// Respond sets the messages the next runs print, one per line.
func (f *Fake) Respond(messages ...string) {
	f.write("output.jsonl", strings.Join(messages, "\n")+"\n", 0o644)
}

// Before sets a shell script the fake runs in its working directory before
// printing anything: how a test makes it edit files.
func (f *Fake) Before(sh string) { f.write("before.sh", sh, 0o644) }

// Exit makes the fake exit with code after printing.
func (f *Fake) Exit(code int) { f.write("exit", strconv.Itoa(code), 0o644) }

// Delay makes the fake pause after each message, in seconds ("0.2").
func (f *Fake) Delay(seconds string) { f.write("delay", seconds, 0o644) }

// Stdin is what the last run was given on stdin.
func (f *Fake) Stdin() string { return f.read("stdin") }

// Args are the last run's arguments.
func (f *Fake) Args() []string { return strings.Split(strings.TrimSuffix(f.read("args"), "\n"), "\n") }

// Cwd is the last run's working directory.
func (f *Fake) Cwd() string { return strings.TrimSpace(f.read("cwd")) }

// Ran reports whether the fake has run.
func (f *Fake) Ran() bool {
	_, err := os.Stat(filepath.Join(f.Dir, "args"))
	return err == nil
}

func (f *Fake) read(name string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.Dir, name))
	if err != nil {
		f.t.Fatalf("the fake claude hasn't run: %v", err)
	}
	return string(data)
}

// Init is the init event, listing tools (none: nothing beyond what was
// allowed, so the environment check passes).
func Init(tools ...string) string {
	return mustJSON(map[string]any{"type": "system", "subtype": "init", "model": "fake", "tools": tools, "mcp_servers": []any{}})
}

// Text is an assistant message saying text.
func Text(text string) string {
	return mustJSON(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}})
}

// ToolUse is an assistant message calling a tool.
func ToolUse(name string, input map[string]any) string {
	return mustJSON(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{
		map[string]any{"type": "tool_use", "id": "t1", "name": name, "input": input}}}})
}

// Result is a successful result with structured (nil for none) as its
// structured output, costing cost.
func Result(structured any, cost float64) string {
	m := map[string]any{"type": "result", "subtype": "success", "is_error": false, "num_turns": 3, "total_cost_usd": cost, "result": "ok"}
	if structured != nil {
		m["structured_output"] = structured
	}
	return mustJSON(m)
}

// Failure is a result that failed (subtype, e.g. "error_max_turns").
func Failure(subtype string, cost float64) string {
	return mustJSON(map[string]any{"type": "result", "subtype": subtype, "is_error": true, "num_turns": 40, "total_cost_usd": cost})
}

func mustJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(data)
}
