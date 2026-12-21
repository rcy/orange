package domain

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/rcy/evoke"

	"orange/internal/workflow"
)

// ItemCreated: a new item in the repo RepoID, in the workflow's first state
// (draft).
type ItemCreated struct {
	RepoID uuid.UUID `json:"repo_id"`
	Number int       `json:"number"`
	Slug   string    `json:"slug"`
	Title  string    `json:"title"`
	Body   string    `json:"body"`
	State  string    `json:"state"`
	Actor  Actor     `json:"actor"`
	// Ref is where the item came from outside orange, if it did: a
	// Tangled issue's at-uri.
	Ref string `json:"ref,omitempty"`
	// Parent and Step: the item is step Step (from 1) of the split of the
	// item Parent.
	Parent uuid.UUID `json:"parent,omitzero"`
	Step   int       `json:"step,omitempty"`
}

// ItemFieldSet: one of ItemFields changed.
type ItemFieldSet struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Actor Actor  `json:"actor"`
}

// Transitioned: Signal, fired by Actor, moved the item from From to To.
type Transitioned struct {
	Signal string `json:"signal"`
	From   string `json:"from"`
	To     string `json:"to"`
	Actor  Actor  `json:"actor"`
	Ref    string `json:"ref,omitempty"` // what fired it, if outside orange (a command comment's at-uri)
}

// BranchPushed: the item's branch was pushed to the repo's remote, at
// HeadSHA, made from the base at BaseSHA. A reviewer fetches Branch; the
// work is the diff BaseSHA..HeadSHA.
type BranchPushed struct {
	Branch  string `json:"branch"`
	BaseSHA string `json:"base_sha"`
	HeadSHA string `json:"head_sha"`
	Remote  string `json:"remote"`
	Actor   Actor  `json:"actor"`
}

// SectionAppended: a section was added to the item's text.
type SectionAppended struct {
	Section
	Actor Actor  `json:"actor"`
	Ref   string `json:"ref,omitempty"` // what it came from, if outside orange (a comment's at-uri)
}

// PullLinked: the item's work is up for review in the pull request Ref
// (on Tangled, its ticket's at-uri).
type PullLinked struct {
	Ref   string `json:"ref"`
	Actor Actor  `json:"actor"`
}

// RefHandled: something from outside orange (a comment) was dealt with
// without changing the item (a refused command, answered with a reply).
type RefHandled struct {
	Ref   string `json:"ref"`
	Actor Actor  `json:"actor"`
}

// Section is a titled part of an item's text after its body: a plan,
// feedback, answers, a Blocked note.
type Section struct {
	Kind    string `json:"kind"`    // what it is, e.g. "plan", "feedback", "answers", "blocked", "note"
	Heading string `json:"heading"` // its title; defaults to Kind, capitalized
	Body    string `json:"body"`
	// Steps are a split's steps, in order (only on a "split" section).
	Steps []Step `json:"steps,omitempty"`
}

// Step is one step of a split: it becomes its own item, titled Title,
// whose body is Request (what to do, self-contained).
type Step struct {
	Title   string `json:"title"`
	Request string `json:"request"`
}

// ItemFields are the item settings SetItemField may change. An empty test
// or base means the repo's.
var ItemFields = []string{"title", "test", "base"}

// CreateItem creates item ID (a new random ID), numbered Number in the repo
// RepoID. The service picks the number.
type CreateItem struct {
	ID     uuid.UUID
	RepoID uuid.UUID
	Number int
	Slug   string
	Title  string
	Body   string
	Actor  Actor
	Ref    string
	Parent uuid.UUID // with Step: a step of Parent's split
	Step   int
}

func (c CreateItem) AggregateID() uuid.UUID { return c.ID }

// SetItemField sets one of ItemFields.
type SetItemField struct {
	ID         uuid.UUID
	Key, Value string
	Actor      Actor
}

func (c SetItemField) AggregateID() uuid.UUID { return c.ID }

// Fire moves the item by firing Signal: the workflow's transition for it
// from the item's state, recorded as a Transitioned event. If ExpectState is set, the item must be in
// it (so two clients can't both act on the same state). Note, if set, is
// appended as a section in the same record as the move: feedback with a
// revise, answers with a retry.
type Fire struct {
	ID          uuid.UUID
	Signal      string
	Actor       Actor
	ExpectState string
	Note        *Section
	Ref         string // what this came from, if outside orange; refused if seen before
}

func (c Fire) AggregateID() uuid.UUID { return c.ID }

// RecordPush records that the engine pushed the item's branch.
type RecordPush struct {
	ID                               uuid.UUID
	Branch, BaseSHA, HeadSHA, Remote string
	Actor                            Actor
}

func (c RecordPush) AggregateID() uuid.UUID { return c.ID }

// AppendSection adds a section to the item without moving it.
type AppendSection struct {
	ID      uuid.UUID
	Section Section
	Actor   Actor
	Ref     string // what this came from, if outside orange; refused if seen before
}

// MarkHandled records that Ref was dealt with without changing the item.
type MarkHandled struct {
	ID    uuid.UUID
	Ref   string
	Actor Actor
}

func (c MarkHandled) AggregateID() uuid.UUID { return c.ID }

// LinkPull records the pull request the item's work is reviewed in. An
// item has at most one.
type LinkPull struct {
	ID    uuid.UUID
	Ref   string
	Actor Actor
}

func (c LinkPull) AggregateID() uuid.UUID { return c.ID }

func (c AppendSection) AggregateID() uuid.UUID { return c.ID }

// Item is one piece of work. Its state changes only through Fire.
type Item struct {
	ID      uuid.UUID
	WF      workflow.Workflow
	Created bool
	ItemCreated
	Test, Base string
	Pull       string // the pull request, once linked
	// refs is everything from outside orange the item has taken in, so
	// that nothing is taken in twice.
	refs map[string]bool
}

// seen refuses a ref the item has already taken in.
func (it *Item) seen(ref string) error {
	if ref != "" && it.refs[ref] {
		return fmt.Errorf("%s was already taken in: %w", ref, ErrExists)
	}
	return nil
}

func (it *Item) remember(ref string) {
	if ref == "" {
		return
	}
	if it.refs == nil {
		it.refs = map[string]bool{}
	}
	it.refs[ref] = true
}

// NewItem returns the empty Item aggregate for id, following wf.
func NewItem(id uuid.UUID, wf workflow.Workflow) *Item { return &Item{ID: id, WF: wf} }

func (it *Item) HandleCommand(cmd evoke.Command) ([]evoke.Event, error) {
	if c, ok := cmd.(CreateItem); ok {
		return it.create(c)
	}
	if !it.Created {
		return nil, fmt.Errorf("item %s: %w", cmd.AggregateID(), ErrNotFound)
	}
	switch c := cmd.(type) {
	case SetItemField:
		if !slices.Contains(ItemFields, c.Key) {
			return nil, fmt.Errorf("item field %q (want one of %v): %w", c.Key, ItemFields, ErrInvalid)
		}
		if c.Key == "title" && strings.TrimSpace(c.Value) == "" {
			return nil, fmt.Errorf("title can't be empty: %w", ErrInvalid)
		}
		return []evoke.Event{ItemFieldSet{Key: c.Key, Value: c.Value, Actor: c.Actor}}, nil
	case Fire:
		if err := it.seen(c.Ref); err != nil {
			return nil, err
		}
		return it.fire(c)
	case MarkHandled:
		if c.Ref == "" {
			return nil, fmt.Errorf("nothing to mark handled: %w", ErrInvalid)
		}
		if err := it.seen(c.Ref); err != nil {
			return nil, err
		}
		return []evoke.Event{RefHandled{Ref: c.Ref, Actor: c.Actor}}, nil
	case LinkPull:
		if c.Ref == "" {
			return nil, fmt.Errorf("no pull request to link: %w", ErrInvalid)
		}
		if it.Pull != "" {
			return nil, fmt.Errorf("item #%d is already in %s: %w", it.Number, it.Pull, ErrExists)
		}
		return []evoke.Event{PullLinked{Ref: c.Ref, Actor: c.Actor}}, nil
	case RecordPush:
		if c.Actor.Kind != KindEngine {
			return nil, fmt.Errorf("only the engine pushes branches: %w", ErrNotAllowed)
		}
		if c.Branch == "" || c.HeadSHA == "" || c.Remote == "" {
			return nil, fmt.Errorf("a push needs a branch, a head and a remote: %w", ErrInvalid)
		}
		return []evoke.Event{BranchPushed{Branch: c.Branch, BaseSHA: c.BaseSHA, HeadSHA: c.HeadSHA, Remote: c.Remote, Actor: c.Actor}}, nil
	case AppendSection:
		if err := it.seen(c.Ref); err != nil {
			return nil, err
		}
		sec, err := checkSection(c.Section)
		if err != nil {
			return nil, err
		}
		return []evoke.Event{SectionAppended{Section: sec, Actor: c.Actor, Ref: c.Ref}}, nil
	}
	return nil, fmt.Errorf("item: unknown command %T", cmd)
}

func (it *Item) create(c CreateItem) ([]evoke.Event, error) {
	if it.Created {
		return nil, fmt.Errorf("item %s: %w", c.ID, ErrExists)
	}
	if c.RepoID == uuid.Nil || c.Number < 1 || c.Slug == "" || strings.TrimSpace(c.Title) == "" {
		return nil, fmt.Errorf("item needs a repo, a number, a slug and a title: %w", ErrInvalid)
	}
	if (c.Parent == uuid.Nil) != (c.Step == 0) || c.Step < 0 {
		return nil, fmt.Errorf("a step needs both its parent and its number: %w", ErrInvalid)
	}
	if len(it.WF.States) == 0 {
		return nil, fmt.Errorf("item: no workflow: %w", ErrInvalid)
	}
	return []evoke.Event{ItemCreated{
		RepoID: c.RepoID, Number: c.Number, Slug: c.Slug, Title: c.Title, Body: c.Body,
		State: it.WF.States[0].Name, Actor: c.Actor, Ref: c.Ref, Parent: c.Parent, Step: c.Step,
	}}, nil
}

func (it *Item) fire(c Fire) ([]evoke.Event, error) {
	from := it.State
	if c.ExpectState != "" && c.ExpectState != from {
		return nil, fmt.Errorf("item #%d is in %s, not %s: %w", it.Number, from, c.ExpectState, ErrConflict)
	}
	to, ok := it.WF.Next(from, c.Signal)
	if !ok {
		valid := "no signals leave it"
		if sigs := it.WF.Signals(from); len(sigs) > 0 {
			valid = "valid signals: " + strings.Join(sigs, ", ")
		}
		return nil, fmt.Errorf("%q in %s (%s): %w", c.Signal, from, valid, ErrBadSignal)
	}
	if !it.WF.Allowed(from, c.Signal, c.Actor.Kind) {
		return nil, fmt.Errorf("%s can't fire %q in %s; only %s can: %w",
			kindOrNobody(c.Actor.Kind), c.Signal, from, strings.Join(it.WF.Who(from, c.Signal), " or "), ErrNotAllowed)
	}
	var evs []evoke.Event
	if c.Note != nil {
		sec, err := checkSection(*c.Note)
		if err != nil {
			return nil, err
		}
		evs = append(evs, SectionAppended{Section: sec, Actor: c.Actor})
	}
	return append(evs, Transitioned{Signal: c.Signal, From: from, To: to, Actor: c.Actor, Ref: c.Ref}), nil
}

func kindOrNobody(kind string) string {
	if kind == "" {
		return "an actor with no kind"
	}
	return kind
}

func checkSection(s Section) (Section, error) {
	s.Kind = strings.TrimSpace(s.Kind)
	s.Body = strings.TrimSpace(s.Body)
	if s.Kind == "" || s.Body == "" {
		return s, fmt.Errorf("a section needs a kind and a body: %w", ErrInvalid)
	}
	if s.Kind == "split" && len(s.Steps) < 2 {
		return s, fmt.Errorf("a split needs at least two steps: %w", ErrInvalid)
	}
	for i, st := range s.Steps {
		if strings.TrimSpace(st.Title) == "" || strings.TrimSpace(st.Request) == "" {
			return s, fmt.Errorf("step %d needs a title and a request: %w", i+1, ErrInvalid)
		}
	}
	if strings.TrimSpace(s.Heading) == "" {
		s.Heading = strings.ToUpper(s.Kind[:1]) + s.Kind[1:]
	}
	return s, nil
}

func (it *Item) Apply(e evoke.Event) error {
	switch e := e.(type) {
	case ItemCreated:
		it.Created = true
		it.ItemCreated = e
		it.remember(e.Ref)
	case ItemFieldSet:
		switch e.Key {
		case "title":
			it.Title = e.Value
		case "test":
			it.Test = e.Value
		case "base":
			it.Base = e.Value
		}
	case Transitioned:
		it.State = e.To
		it.remember(e.Ref)
	case SectionAppended:
		it.remember(e.Ref)
	case RefHandled:
		it.remember(e.Ref)
	case PullLinked:
		it.Pull = e.Ref
		it.remember(e.Ref)
	case BranchPushed:
		// Text and push records; the aggregate's decisions don't depend on them.
	default:
		return fmt.Errorf("item: unknown event %T", e)
	}
	return nil
}
