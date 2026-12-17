package item

import (
	"regexp"
	"strings"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9._-]+`)

// SlugFor turns an item filename into a branch- and directory-safe name.
func SlugFor(name string) string {
	s := nonSlug.ReplaceAllString(strings.ToLower(strings.TrimSuffix(name, ".md")), "-")
	return strings.Trim(s, "-.")
}

// ShortSlug is SlugFor(text) cut to at most max characters at a word
// boundary.
func ShortSlug(text string, max int) string {
	s := SlugFor(text)
	if len(s) > max {
		s = s[:max]
		if i := strings.LastIndex(s, "-"); i > 0 {
			s = s[:i]
		}
		s = strings.TrimRight(s, "-.")
	}
	return s
}

// NewItemHeading is the heading `orange new` puts above the description. It
// stays in the item.
const NewItemHeading = "# brief description of the work"

// NewItemTemplate is the starting buffer `orange new` opens in $EDITOR.
const NewItemTemplate = "---\ntest: make test\n---\n\n" + NewItemHeading + "\n\n"

// CleanDescription trims surrounding whitespace, keeping the frontmatter and
// heading.
func CleanDescription(raw string) string {
	return strings.TrimSpace(raw)
}

// DescriptionBody is desc without a leading --- frontmatter block and
// without the NewItemHeading line: the text a person actually wrote.
func DescriptionBody(desc string) string {
	lines := strings.Split(desc, "\n")
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		for j := 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "---" {
				lines = lines[j+1:]
				break
			}
		}
	}
	var kept []string
	for _, l := range lines {
		if strings.TrimSpace(l) == NewItemHeading {
			continue
		}
		kept = append(kept, l)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// FallbackSlug names an item from the first non-empty line of its
// description.
func FallbackSlug(desc string) string {
	for _, l := range strings.Split(desc, "\n") {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if s := ShortSlug(l, 40); s != "" {
			return s
		}
		break
	}
	return "item"
}
