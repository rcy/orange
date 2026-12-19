package item

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Step is one child of a split, as written under "## Split".
type Step struct {
	Title   string `json:"title"`
	Request string `json:"request"`
}

// LatestPlanKind reports whether the item's latest planning section is a
// "## Plan (...)" or a "## Split (...)", or "" if it has neither.
func LatestPlanKind(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	kind := ""
	for _, l := range strings.Split(string(data), "\n") {
		switch {
		case strings.HasPrefix(l, "## Plan ("):
			kind = "plan"
		case strings.HasPrefix(l, "## Split ("):
			kind = "split"
		}
	}
	return kind
}

var stepHeading = regexp.MustCompile(`^###\s+(?:Step\s+\d+\s*[:.)-]\s*)?(.*?)\s*$`)

// ParseSteps reads the "### ..." subsections of the item's latest
// "## Split (...)" section, in file order. Each heading's text (minus an
// optional "Step N:" prefix) is the title; the lines below it are the
// request. Numbering comes from the order, so reordering by hand works.
func ParseSteps(path string) ([]Step, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, l := range lines {
		if strings.HasPrefix(l, "## Split (") {
			start = i + 1
		}
	}
	if start < 0 {
		return nil, errors.New("no '## Split' section")
	}
	var steps []Step
	var body []string
	flush := func() {
		if len(steps) > 0 {
			steps[len(steps)-1].Request = strings.TrimSpace(strings.Join(body, "\n"))
		}
		body = nil
	}
	for _, l := range lines[start:] {
		if strings.HasPrefix(l, "## ") {
			break
		}
		if strings.HasPrefix(l, "### ") {
			flush()
			title := stepHeading.FindStringSubmatch(l)[1]
			steps = append(steps, Step{Title: title})
			continue
		}
		if IsRecord(l) { // /event and # State records after the section
			continue
		}
		body = append(body, l)
	}
	flush()
	for i, s := range steps {
		if s.Title == "" || s.Request == "" {
			return nil, fmt.Errorf("step %d has no title or no request", i+1)
		}
	}
	if len(steps) < 2 {
		return nil, fmt.Errorf("a split needs at least 2 steps, found %d", len(steps))
	}
	return steps, nil
}

// FormatSplit renders a split for the item: the reason, then one
// "### Step N: title" subsection per step.
func FormatSplit(reason string, steps []Step) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(reason))
	for i, s := range steps {
		fmt.Fprintf(&b, "\n\n### Step %d: %s\n\n%s", i+1, strings.TrimSpace(s.Title), strings.TrimSpace(s.Request))
	}
	return b.String()
}

// Base is an item's name without ".md": what parent: and after: refer to.
func Base(name string) string { return strings.TrimSuffix(filepath.Base(name), ".md") }

// Request returns the item's body before its first "## " heading,
// without the frontmatter or /event and # State records: the original request.
func Request(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	i := 0
	if len(lines) > 0 && lines[0] == "---" {
		for i = 1; i < len(lines) && lines[i] != "---"; i++ {
		}
		i++
	}
	var out []string
	for ; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "## ") {
			break
		}
		if IsRecord(lines[i]) {
			continue
		}
		out = append(out, lines[i])
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// Quote renders text as a markdown blockquote.
func Quote(text string) string {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight("> "+l, " ")
	}
	return strings.Join(lines, "\n")
}
