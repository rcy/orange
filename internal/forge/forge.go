// Package forge connects orange to the forges its repos live on: it takes
// work and signals in from them. For now that is Tangled: on each repo
// registered as owner/name on Tangled, an issue assigned to orange's
// account becomes an item (numbered like the issue) and is started at
// once (planned), comments from the repo's owner and collaborators become
// notes on it, a command (`/<signal> [text]`: /approve, /revise
// <feedback>, /retry <answers>, /abandon) moves it, and closing the issue
// or unassigning orange abandons it. The other way, the issue shows the item (show.go): an orange:<state>
// label, orange's plan, questions and work as comments, and the issue
// completed or closed when the item is finished.
//
// Everything taken in carries its source (the issue's or comment's
// at-uri) as a ref, and an item refuses a ref it has seen, so polling the
// same issues and comments again, or restarting halfway, never applies
// anything twice. The one thing written back here, a reply to a refused
// command, is checked for before it's written, so it isn't written twice
// either.
package forge

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"

	"orange/internal/domain"
	"orange/internal/remote"
	"orange/internal/service"
	"orange/internal/tangled"
	"orange/internal/workflow"
)

// Poller polls Tangled for each Tangled repo, every Interval.
type Poller struct {
	svc      *service.Service
	Interval time.Duration
	Log      *log.Logger
	// Client is the signed-in Tangled client (default: the service's).
	Client func(ctx context.Context) (*tangled.Client, error)
	// Finish, once closed, makes Run do a last poll and return (orange is
	// shutting down, and the engine is done).
	Finish <-chan struct{}

	repos   map[string]tangled.Repo // by name, looked up once
	defined map[string]bool         // repos whose orange labels are defined
	idle    string                  // why it last did nothing, logged once
	warned  map[string]bool         // things logged once
}

// New returns a poller for svc's repos.
func New(svc *service.Service, interval time.Duration) *Poller {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	return &Poller{svc: svc, Interval: interval, Log: log.Default(), Client: svc.Tangled,
		repos: map[string]tangled.Repo{}, defined: map[string]bool{}, warned: map[string]bool{}}
}

// Run polls Tangled every Interval, until ctx is done. Between polls it
// follows orange's own events: the moment an item from a Tangled issue
// moves or gets a section, its issue is brought up to date (label and
// posts), rather than at the next poll.
func (p *Poller) Run(ctx context.Context) error {
	tick := time.NewTicker(p.Interval)
	defer tick.Stop()
	events, stop := p.svc.Subscribe()
	defer func() { stop() }()
	p.Step(ctx)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-p.Finish:
			// Shutting down, and the engine is done: bring every issue up to
			// date once more, then stop.
			p.Step(ctx)
			return nil
		case <-tick.C:
			p.Step(ctx)
		case rec, ok := <-events:
			if !ok { // fell behind: subscribe again, and catch up by polling
				events, stop = p.svc.Subscribe()
				p.Step(ctx)
				continue
			}
			// Take every event already waiting, then show each item once.
			changed := map[uuid.UUID]bool{}
			for more := true; more; {
				if rec.Type == "Transitioned" || rec.Type == "SectionAppended" {
					changed[rec.AggregateID] = true
				}
				select {
				case rec, more = <-events:
				default:
					more = false
				}
			}
			for id := range changed {
				p.showItem(ctx, id)
			}
		}
	}
}

// showItem brings the issue of item id up to date now, reading the issue
// from its knot (which has it at once; bobbin's listings can lag).
func (p *Poller) showItem(ctx context.Context, id uuid.UUID) {
	it, err := p.svc.ItemByID(id)
	if err != nil || it.Link == nil {
		return
	}
	r, err := p.svc.Repo(it.Repo)
	if err != nil || r.Forge != remote.Tangled {
		return
	}
	c, err := p.Client(ctx)
	if err != nil {
		return // the next poll says why
	}
	tr, err := p.repo(ctx, c, r)
	if err != nil {
		p.Log.Printf("%s: %v", r.Name, err)
		return
	}
	t, err := c.Ticket(ctx, tr, it.Link.Ref)
	if err != nil {
		p.Log.Printf("%s#%d: reading its issue: %v", r.Name, it.Number, err)
		return
	}
	p.show(ctx, c, r, tr, it, t)
}

// repo is r on Tangled, looked up once.
func (p *Poller) repo(ctx context.Context, c *tangled.Client, r service.Repo) (tangled.Repo, error) {
	if tr, ok := p.repos[r.Name]; ok {
		return tr, nil
	}
	tr, err := c.Repo(ctx, r.Name)
	if err == nil {
		p.repos[r.Name] = tr
	}
	return tr, err
}

// Step polls every Tangled repo once.
func (p *Poller) Step(ctx context.Context) {
	var repos []service.Repo
	for _, r := range p.svc.Repos() {
		if r.Forge == remote.Tangled {
			repos = append(repos, r)
		}
	}
	if len(repos) == 0 {
		return
	}
	c, err := p.Client(ctx)
	if err != nil {
		p.idleBecause(fmt.Sprintf("not reading Tangled: %v", err))
		return
	}
	if p.idle != "" {
		p.Log.Print("reading Tangled again")
		p.idle = ""
	}
	for _, r := range repos {
		if ctx.Err() != nil {
			return
		}
		if err := p.syncRepo(ctx, c, r); err != nil {
			p.Log.Printf("%s: reading Tangled: %v", r.Name, err)
		}
	}
}

func (p *Poller) idleBecause(why string) {
	if why != p.idle {
		p.Log.Print(why)
		p.idle = why
	}
}

func (p *Poller) once(key, format string, args ...any) {
	if !p.warned[key] {
		p.warned[key] = true
		p.Log.Printf(format, args...)
	}
}

// syncRepo takes in one repo's issues and their comments.
func (p *Poller) syncRepo(ctx context.Context, c *tangled.Client, r service.Repo) error {
	tr, err := p.repo(ctx, c, r)
	if err != nil {
		return err
	}
	// Who may act: the owner and collaborators, not orange itself.
	allowed := map[string]bool{tr.Owner: true}
	collabs, err := c.Collaborators(ctx, tr)
	if err != nil {
		return err
	}
	for _, d := range collabs {
		allowed[d] = true
	}
	delete(allowed, c.DID)

	tickets, err := c.Tickets(ctx, tr, "")
	if err != nil {
		return err
	}
	for _, t := range tickets {
		if t.Value.IsPull() || ctx.Err() != nil {
			continue
		}
		it, linked := p.svc.ItemByRef(t.URI)
		mine := t.State == "open" && t.Value.AssignedTo(c.DID)
		switch {
		case !linked && mine:
			if it, err = p.take(ctx, c, r, t); err != nil {
				p.Log.Printf("%s: issue #%d: %v", r.Name, t.Number(), err)
				continue
			}
		case !linked:
			continue // not orange's
		}
		final := p.svc.Workflow().IsFinal(it.State)
		switch {
		case final && mine && it.State == workflow.Abandoned && hasSignalFrom(it, "abandon", "tangled"):
			p.once("reassigned "+t.URI, "%s: issue #%d is assigned to orange again, but its item was abandoned; open a new issue to start again", r.Name, t.Number())
		case !final && !mine:
			p.abandon(ctx, c, r, it, t)
		case !final:
			if err := p.comments(ctx, c, r, tr, allowed, it, t); err != nil {
				p.Log.Printf("%s#%d: reading comments: %v", r.Name, it.Number, err)
			}
			if it.Pull != nil {
				if err := p.followPull(ctx, c, r, tr, allowed, it); err != nil {
					p.Log.Printf("%s#%d: reading its pull request: %v", r.Name, it.Number, err)
				}
			}
		}
		p.show(ctx, c, r, tr, it, t)
	}
	return nil
}

// take makes an item of an issue assigned to orange.
func (p *Poller) take(ctx context.Context, c *tangled.Client, r service.Repo, t tangled.TicketView) (service.Item, error) {
	by := p.person(ctx, c, t.Author)
	body, origin := tangled.Text(t.Value.Body), service.ItemOrigin{Number: t.Number(), Ref: t.URI}
	if parent, step, rest, ok := service.ParseStepMarker(body); ok && t.Author == c.DID {
		// A step of a split, opened by orange: whichever of the engine and
		// the poller gets to it first makes its item.
		if _, err := p.svc.ItemByID(parent); err == nil {
			body, origin.Parent, origin.Step = rest, parent, step
			by = domain.Actor{Kind: domain.KindEngine, ID: "orange", Source: "tangled"}
		}
	}
	it, err := p.svc.CreateItemAs(r.Name, tangled.Text(t.Value.Title), body, by, origin)
	if errors.Is(err, domain.ErrExists) && origin.Parent != uuid.Nil {
		if it, ok := p.svc.ItemByRef(t.URI); ok {
			return it, nil // the engine made it meanwhile
		}
	}
	if err != nil {
		return it, err
	}
	p.Log.Printf("%s#%d: taken in from Tangled (assigned to orange by %s's issue)", r.Name, it.Number, by.ID)
	if origin.Parent != uuid.Nil {
		return it, nil // a step: the engine starts it
	}
	// Assigning an issue to orange is asking it to plan it.
	started, err := p.svc.FireRef(r.Name, it.Number, "start", by, "draft", nil, t.URI+"#assigned")
	if err != nil {
		p.Log.Printf("%s#%d: starting it: %v", r.Name, it.Number, err)
		return it, nil
	}
	return started, nil
}

// abandon gives up on an item whose issue was closed or isn't assigned to
// orange any more. The ref is the issue at this version, so it's done
// once.
func (p *Poller) abandon(ctx context.Context, c *tangled.Client, r service.Repo, it service.Item, t tangled.TicketView) {
	why := fmt.Sprintf("Issue #%d was closed on Tangled.", t.Number())
	if t.State == "open" {
		why = fmt.Sprintf("Issue #%d is no longer assigned to %s on Tangled.", t.Number(), c.Handle(ctx, c.DID))
	}
	by := domain.Actor{Kind: domain.KindHuman, ID: "tangled", Source: "tangled"}
	_, err := p.svc.FireRef(r.Name, it.Number, "abandon", by, "", &domain.Section{Kind: "note", Heading: "Abandoned", Body: why}, t.URI+"#"+t.CID)
	if err != nil && !errors.Is(err, domain.ErrExists) {
		p.Log.Printf("%s#%d: abandoning: %v", r.Name, it.Number, err)
		return
	}
	if err == nil {
		p.Log.Printf("%s#%d: abandoned: %s", r.Name, it.Number, why)
	}
}

// comments takes in an issue's new comments from allowed people, oldest
// first: commands (`/approve`, `/revise <feedback>`, ...) fire their
// signal, the rest become notes.
func (p *Poller) comments(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, allowed map[string]bool, it service.Item, t tangled.TicketView) error {
	cs, err := c.Comments(ctx, t.URI)
	if err != nil {
		return err
	}
	for _, cm := range cs {
		if !allowed[cm.Editor] || p.svc.HasRef(it.ID, cm.URI) {
			continue // orange's own, someone else's, or taken in already
		}
		by := p.person(ctx, c, cm.Editor)
		text := strings.TrimSpace(cm.Body.Text)
		signal, note, isCommand := ParseCommand(text, p.svc.Workflow().IsSignal)
		if isCommand && note != "" {
			note = p.quoteLines(ctx, c, r, tr, it, note)
		}
		if !isCommand {
			text = p.quoteLines(ctx, c, r, tr, it, text)
			_, err := p.svc.AppendSectionRef(r.Name, it.Number, domain.Section{Kind: "comment", Heading: "Comment from @" + by.ID, Body: text}, by, cm.URI)
			if err != nil && !errors.Is(err, domain.ErrExists) {
				p.Log.Printf("%s#%d: taking in a comment: %v", r.Name, it.Number, err)
			}
			continue
		}
		var sec *domain.Section
		if note != "" {
			sec = &domain.Section{Kind: noteKind(signal), Body: note}
		}
		fired, err := p.svc.FireRef(r.Name, it.Number, signal, by, "", sec, cm.URI)
		switch {
		case err == nil:
			last := fired.History[len(fired.History)-1]
			p.Log.Printf("%s#%d: %s sent /%s on Tangled: %s → %s", r.Name, it.Number, by.ID, signal, last.From, last.To)
			it = fired
		case errors.Is(err, domain.ErrExists):
		default:
			p.refuse(ctx, c, r, tr, it, t, cm, signal, err)
		}
	}
	return nil
}

// refuse answers a command orange can't do, once, and marks the comment
// handled.
func (p *Poller) refuse(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item, t tangled.TicketView, cm tangled.CommentView, signal string, why error) {
	cur, _ := p.svc.Item(r.Name, it.Number)
	msg := fmt.Sprintf("orange couldn't do `/%s` on #%d: %v.", signal, it.Number, why)
	var yours []string // what people may send now (not the engine's own signals)
	for _, s := range cur.Signals {
		if p.svc.Workflow().Allowed(cur.State, s, domain.KindHuman) {
			yours = append(yours, s)
		}
	}
	if len(yours) > 0 {
		msg += fmt.Sprintf(" In `%s` you can use: %s.", cur.State, "`/"+strings.Join(yours, "`, `/")+"`")
	}
	replied, err := c.Replied(ctx, t.URI, cm.URI)
	if err != nil {
		p.Log.Printf("%s#%d: checking for a reply: %v", r.Name, it.Number, err)
		return
	}
	if !replied {
		if _, err := c.Comment(ctx, tr, t.Ref(), &tangled.StrongRef{URI: cm.URI, CID: cm.CID}, msg); err != nil {
			p.Log.Printf("%s#%d: replying to a refused /%s: %v", r.Name, it.Number, signal, err)
			return // try again next poll
		}
	}
	bot := domain.Actor{Kind: domain.KindEngine, ID: "orange", Source: "tangled"}
	if _, err := p.svc.MarkHandled(r.Name, it.Number, cm.URI, bot); err != nil && !errors.Is(err, domain.ErrExists) {
		p.Log.Printf("%s#%d: %v", r.Name, it.Number, err)
	}
	p.Log.Printf("%s#%d: refused /%s: %v", r.Name, it.Number, signal, why)
}

// person is a Tangled user as an actor.
func (p *Poller) person(ctx context.Context, c *tangled.Client, did string) domain.Actor {
	return domain.Actor{Kind: domain.KindHuman, ID: c.Handle(ctx, did), Source: "tangled"}
}

// ParseCommand reads a command comment: one whose first line starts with
// /<signal> (isSignal says which words are signals: /approve, /revise,
// /retry, ...). It returns the signal, and the note: the rest of the first
// line, then any lines after it. A comment starting with any other /word
// (a path, say) isn't a command.
func ParseCommand(text string, isSignal func(string) bool) (signal, note string, ok bool) {
	first, rest, _ := strings.Cut(strings.TrimSpace(text), "\n")
	fields := strings.Fields(first)
	if len(fields) == 0 || !strings.HasPrefix(fields[0], "/") || !isSignal(fields[0][1:]) {
		return "", "", false
	}
	signal = fields[0][1:]
	note = strings.TrimSpace(strings.Join(fields[1:], " ") + "\n" + strings.TrimSpace(rest))
	return signal, note, true
}

// noteKind is what a command's note is: feedback with revise, answers with
// retry, else a note.
func noteKind(signal string) string {
	switch signal {
	case "revise":
		return "feedback"
	case "retry":
		return "answers"
	}
	return "note"
}
