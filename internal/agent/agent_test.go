package agent

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"orange/internal/agent/agenttest"
)

func TestCheckInit(t *testing.T) {
	planner := []string{"Read", "Grep", "Glob"}
	implement := []string{"Read", "Grep", "Glob", "Edit", "Write", "Bash", "StructuredOutput"}
	cases := []struct {
		json    string
		allowed []string
		ok      bool
	}{
		{`{"tools":["Read","Grep","Glob"],"mcp_servers":[]}`, planner, true},
		{`{"tools":["Read"]}`, planner, true},
		{`{"tools":["Read","Bash"],"mcp_servers":[]}`, planner, false},
		{`{"tools":["Read"],"mcp_servers":[{"name":"fastmail"}]}`, planner, false},
		{`{"tools":["mcp__fastmail__read_email"]}`, planner, false},
		{`{"tools":["Bash","Edit","StructuredOutput","Write"]}`, implement, true},
		{`{"tools":["Bash","Agent"]}`, implement, false},
		{`{"tools":["WebFetch"]}`, implement, false},
	}
	for _, c := range cases {
		var ev Event
		if err := json.Unmarshal([]byte(c.json), &ev); err != nil {
			t.Fatal(err)
		}
		if err := CheckInit(ev, c.allowed); (err == nil) != c.ok {
			t.Errorf("CheckInit(%s) = %v, want ok=%v", c.json, err, c.ok)
		}
	}
}

func TestStartWithFake(t *testing.T) {
	fake := agenttest.New(t)
	fake.Respond(
		agenttest.Init("Read"),
		agenttest.Text("Looking."),
		agenttest.ToolUse("Read", map[string]any{"file_path": "a.go"}),
		agenttest.Result(map[string]any{"kind": "plan", "plan": "Do it."}, 0.25),
	)
	dir := t.TempDir()
	var got []string
	ev, err := Run{
		Bin: fake.Bin, Dir: dir, Input: "# the item\n", Prompt: "Plan it.",
		Tools: []string{"Read"}, Allowed: []string{"Read"}, MaxTurns: "5",
		OnMessage: func(m json.RawMessage) { got = append(got, string(m)) },
	}.Start()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 || !strings.Contains(got[1], "Looking.") {
		t.Errorf("OnMessage got %d messages: %q", len(got), got)
	}
	if ev.TotalCostUSD != 0.25 || !strings.Contains(string(ev.StructuredOutput), `"plan":"Do it."`) {
		t.Errorf("result = %+v", ev)
	}
	if fake.Stdin() != "# the item\n" {
		t.Errorf("stdin = %q", fake.Stdin())
	}
	if cwd, _ := filepath.EvalSymlinks(dir); fake.Cwd() != cwd {
		t.Errorf("ran in %s, want %s", fake.Cwd(), cwd)
	}
	if args := strings.Join(fake.Args(), " "); !strings.Contains(args, "-p Plan it.") || !strings.Contains(args, "--tools Read") {
		t.Errorf("args = %s", args)
	}
}

func TestStartFakeFailures(t *testing.T) {
	fake := agenttest.New(t)
	run := Run{Bin: fake.Bin, Dir: t.TempDir(), Tools: []string{"Read"}, Allowed: []string{"Read"}, MaxTurns: "5"}

	fake.Respond(agenttest.Init("Read", "Bash"), agenttest.Text("I could run anything"), agenttest.Result(nil, 0))
	if _, err := run.Start(); err == nil || !strings.Contains(err.Error(), "environment check failed") {
		t.Errorf("extra tool: %v, want the environment check to fail", err)
	}

	fake.Respond(agenttest.Init("Read"), agenttest.Failure("error_max_turns", 1.5))
	ev, err := run.Start()
	if err == nil || ev == nil || ev.TotalCostUSD != 1.5 {
		t.Errorf("failed result: %+v, %v; want the error with the result", ev, err)
	}
}
