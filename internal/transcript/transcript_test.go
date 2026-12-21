package transcript

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestLines(t *testing.T) {
	for _, c := range []struct {
		msg  string
		want []string
	}{
		{`{"type":"system","subtype":"init","model":"claude-opus-5-5","tools":["Read","Grep"]}`,
			[]string{"── session: claude-opus-5-5; tools Read, Grep"}},
		{`{"type":"system","subtype":"thinking_tokens"}`, nil},
		{`{"type":"rate_limit_event"}`, nil},
		{`{"type":"assistant","message":{"content":[{"type":"text","text":"Looking at the code.\n"}]}}`,
			[]string{"Looking at the code."}},
		{`{"type":"assistant","message":{"content":[{"type":"thinking","thinking":""}]}}`, nil},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"/w/main.go"}}]}}`,
			[]string{"→ Read /w/main.go"}},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"func main","path":"/w"}}]}}`,
			[]string{"→ Grep func main in /w"}},
		{`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`,
			[]string{"→ Bash go test ./..."}},
		{`{"type":"user","message":{"content":[{"type":"tool_result","content":"a.go\nb.go\nc.go"}]}}`,
			[]string{"  ← a.go …  (3 lines)"}},
		{`{"type":"user","message":{"content":[{"type":"tool_result","is_error":true,"content":[{"type":"text","text":"denied"}]}]}}`,
			[]string{"  ← error: denied"}},
		{`{"type":"result","subtype":"success","num_turns":4,"total_cost_usd":0.4242,"structured_output":{"kind":"plan"}}`,
			[]string{"── result: success, 4 turns, $0.42", "  {", `    "kind": "plan"`, "  }"}},
		{`{"type":"result","subtype":"error_max_turns","num_turns":40,"total_cost_usd":1,"is_error":true,"result":"stopped"}`,
			[]string{"── result: error_max_turns, 40 turns, $1.00 (error)", "  stopped"}},
	} {
		if got := Lines(json.RawMessage(c.msg), false, 0); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Lines(%s)\n got %q\nwant %q", c.msg, got, c.want)
		}
	}
	if got := Lines(json.RawMessage(`"xxxx"`), true, 300000); len(got) != 1 || !strings.Contains(got[0], "300000-byte") {
		t.Errorf("truncated = %q", got)
	}
	long := `{"type":"user","message":{"content":[{"type":"tool_result","content":"` + strings.Repeat("x", 1000) + `"}]}}`
	if got := Lines(json.RawMessage(long), false, 0); len(got[0]) > maxResult+10 {
		t.Errorf("tool result not cut: %d chars", len(got[0]))
	}
}
