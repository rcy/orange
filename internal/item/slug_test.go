package item

import "testing"

func TestSlugFor(t *testing.T) {
	for in, want := range map[string]string{
		"dark-mode.md":      "dark-mode",
		"Add Dark Mode!.md": "add-dark-mode",
		"..weird//name..md": "weird-name",
		"v1.2_fix.md":       "v1.2_fix",
	} {
		if got := SlugFor(in); got != want {
			t.Errorf("SlugFor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShortSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix Login!": "fix-login",
		"Add a dark mode toggle to the settings page and remember it": "add-a-dark-mode-toggle-to-the-settings",
		"abcdefghijklmnopqrstuvwxyzabcdefghijklmnopqrstuvwxyz":        "abcdefghijklmnopqrstuvwxyzabcdefghijklmn",
		"!!!": "",
	} {
		got := ShortSlug(in, 40)
		if got != want {
			t.Errorf("ShortSlug(%q) = %q, want %q", in, got, want)
		}
		if len(got) > 40 {
			t.Errorf("ShortSlug(%q) is %d chars", in, len(got))
		}
	}
}

func TestCleanDescription(t *testing.T) {
	for raw, want := range map[string]string{
		NewItemTemplate + "Add a thing\n":  "---\ntest: make test\n---\n\n" + NewItemHeading + "\n\nAdd a thing",
		"\n\n  body  \n\n":                 "body",
		"  " + NewItemHeading + "  \n\n\n": NewItemHeading,
	} {
		if got := CleanDescription(raw); got != want {
			t.Errorf("CleanDescription(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestDescriptionBody(t *testing.T) {
	for in, want := range map[string]string{
		NewItemTemplate:                          "",
		NewItemTemplate + "Add a thing\n":        "Add a thing",
		"---\nrepo: ~/app\n---\nAnother thing":   "Another thing",
		NewItemHeading + "\n\nbody\n":            "body",
		"just text\n\nmore":                      "just text\n\nmore",
		NewItemHeading + "\n# Heading\n\nbody\n": "# Heading\n\nbody",
	} {
		if got := DescriptionBody(in); got != want {
			t.Errorf("DescriptionBody(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFallbackSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Fix Login Page\nmore detail here":                            "fix-login-page",
		"\n\n  Add Dark Mode  \n":                                     "add-dark-mode",
		"Add a dark mode toggle to the settings page and remember it": "add-a-dark-mode-toggle-to-the-settings",
		"!!! ???": "item",
		"":        "item",
	} {
		if got := FallbackSlug(in); got != want {
			t.Errorf("FallbackSlug(%q) = %q, want %q", in, got, want)
		}
	}
}
