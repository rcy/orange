package item

import (
	"os"
	"strings"
)

// SquashMessage builds the squash commit message from the item's last
// "## Implemented" section: its "Commit message:" line as the subject, its
// first paragraph (the agent's summary) wrapped as the body, and an
// Orange-Item trailer. It falls back to "orange: <slug>" for the subject.
func SquashMessage(itemPath, name, slug string) string {
	subject, summary := "", ""
	if data, err := os.ReadFile(itemPath); err == nil {
		lines := strings.Split(string(data), "\n")
		start := -1
		for i, l := range lines {
			if strings.HasPrefix(l, "## Implemented") {
				start = i + 1
			}
		}
		if start >= 0 {
			var section []string
			for _, l := range lines[start:] {
				if strings.HasPrefix(l, "## ") {
					break
				}
				section = append(section, l)
			}
			var para []string
			ended := false
			for _, l := range section {
				if v, ok := strings.CutPrefix(l, "Commit message: "); ok {
					subject = strings.TrimSpace(v)
					continue
				}
				l = strings.TrimSpace(l)
				switch {
				case ended:
				case l != "":
					para = append(para, l)
				case len(para) > 0:
					ended = true // the summary is the first paragraph
				}
			}
			summary = strings.Join(para, " ")
		}
	}
	if subject == "" {
		subject = "orange: " + slug
	}
	msg := subject + "\n"
	if summary != "" {
		msg += "\n" + wrap(summary, 72) + "\n"
	}
	msg += "\nOrange-Item: " + strings.TrimSuffix(name, ".md") + "\n"
	if fm, err := Frontmatter(itemPath); err == nil && fm["parent"] != "" {
		msg += "Orange-Parent: " + fm["parent"] + "\n"
	}
	return msg
}

// wrap word-wraps text to width columns.
func wrap(text string, width int) string {
	var b strings.Builder
	col := 0
	for _, w := range strings.Fields(text) {
		if col > 0 && col+1+len(w) > width {
			b.WriteString("\n")
			col = 0
		} else if col > 0 {
			b.WriteString(" ")
			col++
		}
		b.WriteString(w)
		col += len(w)
	}
	return b.String()
}
