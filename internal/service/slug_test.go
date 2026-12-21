package service

import "testing"

func TestSlugFor(t *testing.T) {
	for in, want := range map[string]string{
		"Add Dark Mode!":   "add-dark-mode",
		"v1.2_fix":         "v1.2_fix",
		"..weird//name..":  "weird-name",
		"!!!":              "item",
		"First line\nmore": "first-line",
		"Add a dark mode toggle to the settings page and remember it": "add-a-dark-mode-toggle-to-the-settings",
	} {
		if got := slugFor(in); got != want {
			t.Errorf("slugFor(%q) = %q, want %q", in, got, want)
		}
	}
}
