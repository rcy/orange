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

// NewItemComment is the first line of the file `orange new` opens. It is
// removed from what you write.
const NewItemComment = "# write a brief description of work you want done"

// CleanDescription removes the template comment and surrounding whitespace.
func CleanDescription(raw string) string {
	var kept []string
	for _, l := range strings.Split(raw, "\n") {
		if strings.TrimSpace(l) == NewItemComment {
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
