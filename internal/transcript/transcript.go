// Package transcript turns an agent's stream-json messages (claude -p
// --output-format stream-json) into lines a person can read: what the
// agent said, the tools it called and what came back, and how it ended.
package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
)

// maxResult is how much of a tool result is shown.
const maxResult = 300

// Lines returns the readable lines for one message, or none for messages
// not worth showing (rate limits, token estimates, empty thinking).
// truncated and size describe a message the store cut short.
func Lines(msg json.RawMessage, truncated bool, size int) []string {
	if truncated {
		return []string{fmt.Sprintf("  (a %d-byte message, too large to keep whole)", size)}
	}
	var m struct {
		Type    string   `json:"type"`
		Subtype string   `json:"subtype"`
		Model   string   `json:"model"`
		Tools   []string `json:"tools"`
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Result           string          `json:"result"`
		IsError          bool            `json:"is_error"`
		NumTurns         int             `json:"num_turns"`
		TotalCostUSD     float64         `json:"total_cost_usd"`
		StructuredOutput json.RawMessage `json:"structured_output"`
	}
	if json.Unmarshal(msg, &m) != nil {
		return []string{"  (unreadable message)"}
	}
	switch m.Type {
	case "system":
		if m.Subtype == "init" {
			return []string{fmt.Sprintf("── session: %s; tools %s", m.Model, strings.Join(m.Tools, ", "))}
		}
		return nil
	case "assistant":
		return assistant(m.Message.Content)
	case "user":
		return toolResults(m.Message.Content)
	case "result":
		head := fmt.Sprintf("── result: %s, %d turns, $%.2f", m.Subtype, m.NumTurns, m.TotalCostUSD)
		if m.IsError {
			head += " (error)"
		}
		lines := []string{head}
		if len(m.StructuredOutput) > 0 && string(m.StructuredOutput) != "null" {
			lines = append(lines, indent(pretty(m.StructuredOutput))...)
		} else if m.Result != "" {
			lines = append(lines, indent(m.Result)...)
		}
		return lines
	}
	return nil
}

type block struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Thinking string          `json:"thinking"`
	Name     string          `json:"name"`
	Input    json.RawMessage `json:"input"`
	Content  json.RawMessage `json:"content"`
	IsError  bool            `json:"is_error"`
}

func blocks(content json.RawMessage) []block {
	var bs []block
	if json.Unmarshal(content, &bs) != nil {
		var s string
		if json.Unmarshal(content, &s) == nil && s != "" {
			return []block{{Type: "text", Text: s}}
		}
	}
	return bs
}

func assistant(content json.RawMessage) []string {
	var lines []string
	for _, b := range blocks(content) {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				lines = append(lines, t)
			}
		case "thinking":
			if t := strings.TrimSpace(b.Thinking); t != "" {
				lines = append(lines, "  (thinking) "+firstLine(t, 200))
			}
		case "tool_use":
			lines = append(lines, "→ "+b.Name+" "+toolArgs(b.Name, b.Input))
		}
	}
	return lines
}

func toolResults(content json.RawMessage) []string {
	var lines []string
	for _, b := range blocks(content) {
		if b.Type != "tool_result" {
			continue
		}
		text := resultText(b.Content)
		prefix := "  ← "
		if b.IsError {
			prefix = "  ← error: "
		}
		n := strings.Count(strings.TrimRight(text, "\n"), "\n") + 1
		line := prefix + firstLine(text, maxResult)
		if n > 1 {
			line += fmt.Sprintf("  (%d lines)", n)
		}
		lines = append(lines, line)
	}
	return lines
}

// resultText is a tool result's text, whether a string or text blocks.
func resultText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var parts []string
	for _, b := range blocks(content) {
		if b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// toolArgs summarizes a tool call's input: the argument that says what it
// does for the common tools, else the input as compact JSON.
func toolArgs(name string, input json.RawMessage) string {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, key := range []string{"command", "file_path", "pattern", "path", "url", "query"} {
		if v, ok := in[key].(string); ok {
			s := v
			if key == "pattern" {
				if p, ok := in["path"].(string); ok {
					s += " in " + p
				}
			}
			return firstLine(s, 200)
		}
	}
	data, _ := json.Marshal(in) // keys sorted
	return firstLine(string(data), 200)
}

// firstLine is s's first line, cut to max characters.
func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i] + " …"
	}
	if len(s) > max {
		s = s[:max] + "…"
	}
	return s
}

func pretty(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	data, _ := json.MarshalIndent(v, "", "  ")
	return string(data)
}

func indent(s string) []string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return lines
}
