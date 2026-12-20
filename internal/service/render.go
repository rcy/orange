package service

import (
	"fmt"
	"strings"

	"orange/internal/domain"
)

// stamp is how rendered items show times.
const stamp = "2006-01-02 15:04"

// Markdown renders an item, on demand (nothing is kept on disk):
// frontmatter, the title and body, each section, and the history of moves.
// orange show prints it, and it is what agents will get on stdin.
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
