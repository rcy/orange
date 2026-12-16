package agent

import (
	"encoding/json"
	"testing"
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
