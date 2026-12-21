package service

import (
	"fmt"
	"strings"
	"time"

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
	if it.Link != nil {
		if it.Link.URL != "" {
			fmt.Fprintf(&b, "issue: %s\n", it.Link.URL)
		} else {
			fmt.Fprintf(&b, "from: %s\n", it.Link.Ref)
		}
	}
	if it.Pull != nil && it.Pull.URL != "" {
		fmt.Fprintf(&b, "pull: %s\n", it.Pull.URL)
	}
	if it.Parent != nil {
		fmt.Fprintf(&b, "step: %d of %d of #%d\n", it.Step, it.Steps, it.Parent.Number)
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
	if len(it.Children) > 0 {
		b.WriteString("\n## Steps\n\n")
		for _, c := range it.Children {
			fmt.Fprintf(&b, "%d. #%d (%s)\n", c.Step, c.Number, c.State)
		}
	}
	if br := it.Branch; br != nil {
		fmt.Fprintf(&b, "\n## Branch\n\n`%s` on %s at `%s` (from `%s`), pushed %s\n", br.Name, br.Remote, short(br.HeadSHA), short(br.BaseSHA), br.At.Format(stamp))
	}
	if len(it.Runs) > 0 {
		b.WriteString("\n## Runs\n\n")
		for _, r := range it.Runs {
			fmt.Fprintf(&b, "- %s %s %s (%s)\n", r.Started.Format(stamp), r.ID.String()[:8], r.Stage, RunSummary(r))
		}
	}
	b.WriteString("\n## History\n\n")
	fmt.Fprintf(&b, "- %s created in %s\n", it.Created.Format(stamp), firstState(it))
	for _, c := range it.History {
		fmt.Fprintf(&b, "- %s %s --%s--> %s (%s)\n", c.At.Format(stamp), c.From, c.Signal, c.To, who(c.Actor))
	}
	if it.Waiting {
		fmt.Fprintf(&b, "\nWaiting for you: %s\n", strings.Join(it.Signals, ", "))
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

// short abbreviates a commit SHA.
func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// RunSummary describes how a run went: "running, 12 messages" or
// "done, $0.42, 3m10s".
func RunSummary(r RunInfo) string {
	if r.Running {
		return fmt.Sprintf("running, %d messages", r.Messages)
	}
	s := fmt.Sprintf("%s, $%.2f, %s", r.Outcome, r.CostUSD, (time.Duration(r.DurationMS) * time.Millisecond).Round(time.Second))
	if r.Error != "" {
		s += ": " + r.Error
	}
	return s
}
