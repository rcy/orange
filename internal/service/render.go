package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"orange/internal/domain"
)

// stamp is how rendered items show times.
const stamp = "2006-01-02 15:04"

// pathFor is where item it is rendered: items/<repo>/<N>-<slug>.md. A repo
// named owner/name nests one level deeper, which is fine.
func (x *index) pathFor(it *Item) string {
	return filepath.Join(x.itemDir, filepath.FromSlash(it.Repo), fmt.Sprintf("%d-%s.md", it.Number, it.Slug))
}

// render writes the item's markdown file, read-only, through a temp file and a
// rename so a reader never sees half of it. The caller holds x.mu.
func (x *index) render(it *Item) error {
	path := x.pathFor(it)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".render-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(Markdown(x.view(it))); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o444); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// renderAll renders every item; Open calls it after replay.
func (x *index) renderAll() error {
	x.mu.RLock()
	defer x.mu.RUnlock()
	for _, it := range x.items {
		if err := x.render(it); err != nil {
			return fmt.Errorf("render %s: %w", ref(it.Repo, it.Number), err)
		}
	}
	return nil
}

// Markdown renders an item: frontmatter (informational: the service never
// reads it back), the title and body, each section, and the history of
// moves. It is what agents will get on stdin.
func Markdown(it Item) string {
	var b strings.Builder
	fmt.Fprintf(&b, "---\nrepo: %s\nnumber: %d\nstate: %s\n", it.Repo, it.Number, it.State)
	if it.Owner != "" {
		fmt.Fprintf(&b, "owner: %s\n", it.Owner)
	}
	if it.Test != "" {
		fmt.Fprintf(&b, "test: %s\n", it.Test)
	}
	if it.Base != "" {
		fmt.Fprintf(&b, "base: %s\n", it.Base)
	}
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n", it.Title)
	if it.Body != "" {
		fmt.Fprintf(&b, "\n%s\n", it.Body)
	}
	for _, s := range it.Sections {
		fmt.Fprintf(&b, "\n## %s (%s, %s)\n\n%s\n", s.Heading, s.At.Format(stamp), who(s.Actor), s.Body)
	}
	b.WriteString("\n## History\n\n")
	fmt.Fprintf(&b, "- %s created in %s\n", it.Created.Format(stamp), firstState(it))
	for _, c := range it.History {
		fmt.Fprintf(&b, "- %s %s --%s--> %s (%s)\n", c.At.Format(stamp), c.From, c.Event, c.To, who(c.Actor))
	}
	if it.Waiting {
		fmt.Fprintf(&b, "\nWaiting for you: %s\n", strings.Join(it.Events, ", "))
	}
	return b.String()
}

func firstState(it Item) string {
	if len(it.History) > 0 {
		return it.History[0].From
	}
	return it.State
}

// who describes an actor: "rcy via cli" for a person, "engine" or
// "engine: rcy via cli" for the engine (the latter when driven by hand).
func who(a domain.Actor) string {
	s := a.ID
	if a.Kind != domain.KindHuman {
		s = strings.TrimSuffix(a.Kind+": "+a.ID, ": ")
	}
	if s == "" {
		s = a.Kind
	}
	if a.Source != "" {
		s += " via " + a.Source
	}
	return s
}
