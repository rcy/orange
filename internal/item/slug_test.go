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
		NewItemComment + "\n\nAdd a thing\n":      "Add a thing",
		NewItemComment + "\n# Heading\n\nbody\n":  "# Heading\n\nbody",
		"  " + NewItemComment + "  \n\n\n":        "",
		NewItemComment + "\n":                     "",
		"first\n" + NewItemComment + "\nsecond\n": "first\nsecond",
	} {
		if got := CleanDescription(raw); got != want {
			t.Errorf("CleanDescription(%q) = %q, want %q", raw, got, want)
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
