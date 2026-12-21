package forge

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"orange/internal/domain"
	"orange/internal/service"
	"orange/internal/tangled"
	"orange/internal/workflow"
)

// pullMarker is hidden in the pull request orange opens for an item, so it
// finds the one it opened rather than open another (if it stopped before
// recording it, or the write timed out).
func pullMarker(id uuid.UUID) string { return "<!-- orange:pull " + id.String() + " -->" }

// bot is orange acting on Tangled.
var bot = domain.Actor{Kind: domain.KindEngine, ID: "orange", Source: "tangled"}

// review keeps an item's work up for review in a pull request: opened as
// orange when the item reaches code-review with its branch pushed, and a
// round added whenever the branch has been pushed since (after a revise).
// It returns the item as it now is.
func (p *Poller) review(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item) (service.Item, error) {
	if it.State != "code-review" || it.Branch == nil {
		return it, nil
	}
	if it.Pull == nil {
		uri, err := p.openPull(ctx, c, r, tr, it)
		if err != nil {
			return it, fmt.Errorf("opening its pull request: %w", err)
		}
		linked, err := p.svc.LinkPull(r.Name, it.Number, uri, bot)
		if err != nil && !errors.Is(err, domain.ErrExists) {
			return it, err
		}
		if err == nil {
			it = linked
			p.Log.Printf("%s#%d: opened pull request #%d", r.Name, it.Number, tangled.Number(uri))
		}
	}
	br := it.Branch
	round := "round:" + br.HeadSHA
	if p.svc.HasRef(it.ID, round) {
		return it, nil
	}
	patches, err := c.Patches(ctx, tr, it.Pull.Ref)
	if err != nil {
		return it, err
	}
	have := false
	for _, pt := range patches {
		have = have || pt.Head == br.HeadSHA
	}
	if !have {
		if _, err := c.SubmitPatch(ctx, tr, it.Pull.Ref, br.BaseSHA, br.HeadSHA, br.Name); err != nil {
			return it, fmt.Errorf("adding a round to pull request #%d: %w", tangled.Number(it.Pull.Ref), err)
		}
		p.Log.Printf("%s#%d: pull request #%d has a new round (%s at %.7s)", r.Name, it.Number, tangled.Number(it.Pull.Ref), br.Name, br.HeadSHA)
	}
	if done, err := p.svc.MarkHandled(r.Name, it.Number, round, bot); err == nil {
		it = done
	} else if !errors.Is(err, domain.ErrExists) {
		return it, err
	}
	return it, nil
}

// openPull opens the pull request for it, or finds the one orange opened
// before, and returns its at-uri.
func (p *Poller) openPull(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item) (string, error) {
	marker := pullMarker(it.ID)
	find := func() (string, bool) {
		ps, err := c.Pulls(ctx, tr, "")
		if err != nil {
			return "", false
		}
		for _, pr := range ps {
			if pr.Author == c.DID && strings.Contains(tangled.Text(pr.Value.Body), marker) {
				return pr.URI, true
			}
		}
		return "", false
	}
	if uri, ok := find(); ok {
		return uri, nil
	}
	base := it.Base
	if base == "" {
		base = r.Base
	}
	ref, err := c.CreatePull(ctx, tr, it.Title, pullBody(it)+"\n\n"+marker, base)
	if err == nil {
		return ref.URI, nil
	}
	for i := 0; i < 5; i++ { // it may have landed anyway (a timeout)
		if uri, ok := find(); ok {
			return uri, nil
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(3 * time.Second):
		}
	}
	return "", err
}

// pullBody is what a pull request says: what was done, and for which
// issue.
func pullBody(it service.Item) string {
	var b strings.Builder
	for i := len(it.Sections) - 1; i >= 0; i-- {
		if it.Sections[i].Kind == "implemented" {
			b.WriteString(it.Sections[i].Body + "\n\n")
			break
		}
	}
	issue := fmt.Sprintf("#%d", it.Number)
	if it.Link != nil && it.Link.URL != "" {
		issue = "[" + issue + "](" + it.Link.URL + ")"
	}
	fmt.Fprintf(&b, "For %s. Merge it to finish; for changes, comment (on lines too), then `/revise` here or on the issue.", issue)
	return b.String()
}

// followPull takes in what happened on an item's pull request: comments,
// like the issue's, and its outcome. Merged, the item is done; closed
// without merging, it's abandoned.
func (p *Poller) followPull(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, allowed map[string]bool, it service.Item) error {
	pr, err := c.Ticket(ctx, tr, it.Pull.Ref)
	if err != nil {
		return err
	}
	if err := p.comments(ctx, c, r, tr, allowed, it, pr); err != nil {
		return err
	}
	cur, err := p.svc.Item(r.Name, it.Number)
	if err != nil || p.svc.Workflow().IsFinal(cur.State) {
		return err
	}
	by := domain.Actor{Kind: domain.KindHuman, ID: "tangled", Source: "tangled"}
	switch pr.State {
	case "completed":
		if cur.State != "code-review" {
			return nil // merged mid-revision: wait for the round under way
		}
		note := &domain.Section{Kind: "merged", Heading: "Merged", Body: fmt.Sprintf("Pull request #%d was merged on Tangled.", pr.Number())}
		_, err := p.svc.FireRef(r.Name, it.Number, "merged", by, "code-review", note, pr.URI+"#"+pr.CID)
		if err == nil {
			p.Log.Printf("%s#%d: pull request #%d merged; done", r.Name, it.Number, pr.Number())
		}
		return ignoreSeen(err)
	case "closed":
		note := &domain.Section{Kind: "note", Heading: "Abandoned", Body: fmt.Sprintf("Pull request #%d was closed without merging.", pr.Number())}
		_, err := p.svc.FireRef(r.Name, it.Number, "abandon", by, "", note, pr.URI+"#"+pr.CID)
		if err == nil {
			p.Log.Printf("%s#%d: pull request #%d closed; abandoned", r.Name, it.Number, pr.Number())
		}
		return ignoreSeen(err)
	}
	return nil
}

// finishPull makes a finished item's pull request agree with it, once:
// completed if the work landed some other way, closed if it was
// abandoned.
func (p *Poller) finishPull(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item) error {
	if it.Pull == nil || !p.svc.Workflow().IsFinal(it.State) || p.svc.HasRef(it.ID, "pull-finished") {
		return nil
	}
	pr, err := c.Ticket(ctx, tr, it.Pull.Ref)
	if err != nil {
		return err
	}
	if pr.State == "open" {
		state := "completed"
		if it.State == workflow.Abandoned {
			state = "closed"
		}
		if _, err := c.SetTicketState(ctx, tr, pr.URI, state); err != nil {
			return fmt.Errorf("marking pull request #%d %s: %w", pr.Number(), state, err)
		}
		p.Log.Printf("%s#%d: marked pull request #%d %s", r.Name, it.Number, pr.Number(), state)
	}
	_, err = p.svc.MarkHandled(r.Name, it.Number, "pull-finished", bot)
	return ignoreSeen(err)
}

func ignoreSeen(err error) error {
	if errors.Is(err, domain.ErrExists) {
		return nil
	}
	return err
}
