package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"orange/internal/domain"
	"orange/internal/remote"
	"orange/internal/tangled"
)

// StepMarker is hidden in a step's issue: it names the split item and the
// step, so orange knows the issue for what it is (whoever reads it first,
// the engine that opened it or the poller), and never opens it twice.
func StepMarker(parent uuid.UUID, step int) string {
	return fmt.Sprintf("<!-- orange:step %s %d -->", parent, step)
}

var stepMarker = regexp.MustCompile(`\s*<!-- orange:step ([0-9a-f-]{36}) (\d+) -->\s*`)

// ParseStepMarker finds a step marker in text: the split item and the
// step, and the text without it.
func ParseStepMarker(text string) (parent uuid.UUID, step int, rest string, ok bool) {
	m := stepMarker.FindStringSubmatch(text)
	if m == nil {
		return uuid.Nil, 0, text, false
	}
	id, err := uuid.Parse(m[1])
	n, nerr := strconv.Atoi(m[2])
	if err != nil || nerr != nil || n < 1 {
		return uuid.Nil, 0, text, false
	}
	return id, n, strings.TrimSpace(stepMarker.ReplaceAllString(text, "\n\n")), true
}

// StepBody is the text of step k of p's split: its request, then where it
// fits in the whole job.
func StepBody(p Item, steps []domain.Step, k int) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(steps[k-1].Request))
	fmt.Fprintf(&b, "\n\n---\n\nStep %d of %d of #%d, %s.", k, len(steps), p.Number, p.Title)
	if body := strings.TrimSpace(p.Body); body != "" {
		b.WriteString(" The whole job:\n\n")
		for _, line := range strings.Split(body, "\n") {
			b.WriteString(strings.TrimRight("> "+line, " ") + "\n")
		}
	}
	b.WriteString("\nThe steps, done one at a time:\n\n")
	for i, s := range steps {
		if i+1 == k {
			fmt.Fprintf(&b, "%d. **%s** (this one)\n", i+1, s.Title)
		} else {
			fmt.Fprintf(&b, "%d. %s\n", i+1, s.Title)
		}
	}
	return strings.TrimSpace(b.String())
}

// NewStep makes the item for step k of the split item p, created by
// actor. On a Tangled repo the step is its own issue: orange opens it,
// assigned to itself, unless it already has (found by its marker; the
// poller may have taken it in too). Calling it again for the same step
// returns the same item.
func (s *Service) NewStep(ctx context.Context, p Item, k int, by domain.Actor) (Item, error) {
	steps := LatestSplit(p.Sections)
	if k < 1 || k > len(steps) {
		return Item{}, fmt.Errorf("%s#%d has no step %d: %w", p.Repo, p.Number, k, domain.ErrInvalid)
	}
	for _, c := range p.Children {
		if c.Step == k {
			return s.Item(c.Repo, c.Number)
		}
	}
	r, err := s.idx.repo(p.Repo)
	if err != nil {
		return Item{}, err
	}
	title, body := strings.TrimSpace(steps[k-1].Title), StepBody(p, steps, k)
	origin := ItemOrigin{Ref: fmt.Sprintf("step:%s:%d", p.ID, k), Parent: p.ID, Step: k}
	if r.Forge == remote.Tangled {
		uri, err := s.stepIssue(ctx, r, p, k, title, body)
		if err != nil {
			return Item{}, err
		}
		origin.Number, origin.Ref = tangled.Number(uri), uri
	}
	it, err := s.CreateItemAs(p.Repo, title, body, by, origin)
	if errors.Is(err, domain.ErrExists) {
		if it, ok := s.ItemByRef(origin.Ref); ok {
			return it, nil // the poller took the issue in first
		}
	}
	return it, err
}

// stepIssue opens the issue for step k of p, or finds the one orange
// opened before (by its marker), and returns its at-uri.
func (s *Service) stepIssue(ctx context.Context, r Repo, p Item, k int, title, body string) (string, error) {
	c, err := s.Tangled(ctx)
	if err != nil {
		return "", err
	}
	tr, err := c.Repo(ctx, r.Name)
	if err != nil {
		return "", err
	}
	marker := StepMarker(p.ID, k)
	find := func() (string, bool) {
		ts, err := c.Tickets(ctx, tr, "")
		if err != nil {
			return "", false
		}
		for _, t := range ts {
			if t.Author == c.DID && !t.Value.IsPull() && strings.Contains(tangled.Text(t.Value.Body), marker) {
				return t.URI, true
			}
		}
		return "", false
	}
	if uri, ok := find(); ok {
		return uri, nil
	}
	ref, err := c.CreateIssue(ctx, tr, title, body+"\n\n"+marker, []string{c.DID})
	if err == nil {
		log.Printf("%s#%d: opened #%d for step %d", r.Name, p.Number, tangled.Number(ref.URI), k)
		return ref.URI, nil
	}
	// It may have landed anyway (a timeout): look before giving up, giving
	// Tangled's index a moment.
	for i := 0; i < 5; i++ {
		if uri, ok := find(); ok {
			log.Printf("%s#%d: opening step %d's issue reported %v, but it was opened (#%d)", r.Name, p.Number, k, err, tangled.Number(uri))
			return uri, nil
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(3 * time.Second):
		}
	}
	return "", fmt.Errorf("opening step %d's issue on Tangled: %w", k, err)
}
