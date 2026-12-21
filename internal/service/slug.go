package service

import (
	"regexp"
	"strings"
)

var nonSlug = regexp.MustCompile(`[^a-z0-9._-]+`)

// slugify turns text into a branch- and directory-safe name.
func slugify(text string) string {
	s := nonSlug.ReplaceAllString(strings.ToLower(text), "-")
	return strings.Trim(s, "-.")
}

// shortSlug is slugify(text) cut to at most max characters at a word
// boundary.
func shortSlug(text string, max int) string {
	s := slugify(text)
	if len(s) > max {
		s = s[:max]
		if i := strings.LastIndex(s, "-"); i > 0 {
			s = s[:i]
		}
		s = strings.TrimRight(s, "-.")
	}
	return s
}

// slugFor names an item from its title (its first line), or "item".
func slugFor(title string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(title), "\n")
	if s := shortSlug(first, 40); s != "" {
		return s
	}
	return "item"
}
