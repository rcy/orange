package service

import (
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rcy/evoke"

	"orange/internal/domain"
	"orange/internal/workflow"
)

// Repo is a registered repo as the API shows it.
type Repo struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Forge string    `json:"forge"`
	URL   string    `json:"url"`
	Base  string    `json:"base"`
	Test  string    `json:"test"`
	Dir   string    `json:"dir"` // the service's clone
}

// Item is an item as the API shows it.
type Item struct {
	ID       uuid.UUID `json:"id"`
	RepoID   uuid.UUID `json:"repo_id"`
	Repo     string    `json:"repo"` // the repo's current name
	Number   int       `json:"number"`
	Slug     string    `json:"slug"`
	Title    string    `json:"title"`
	Body     string    `json:"body"`
	State    string    `json:"state"`
	Owner    string    `json:"owner"`   // who acts next: human, engine, or "" when done
	Waiting  bool      `json:"waiting"` // a human acts next
	Events   []string  `json:"events"`  // the events valid in State
	Test     string    `json:"test,omitempty"`
	Base     string    `json:"base,omitempty"`
	Sections []Section `json:"sections"`
	History  []Change  `json:"history"`
	Created  time.Time `json:"created"`
	Updated  time.Time `json:"updated"`
	Path     string    `json:"path"` // the rendered markdown file
}

// Section is a section of an item's text, with who added it and when.
type Section struct {
	domain.Section
	Actor domain.Actor `json:"actor"`
	At    time.Time    `json:"at"`
}

// Change is one transition in an item's history.
type Change struct {
	Seq   int64        `json:"seq"`
	At    time.Time    `json:"at"`
	Event string       `json:"event"`
	From  string       `json:"from"`
	To    string       `json:"to"`
	Actor domain.Actor `json:"actor"`
}

// Filter selects items: by repo and state when set; Waiting keeps only
// items a human acts on next.
type Filter struct {
	Repo    string
	State   string
	Waiting bool
}

// index is the projection the service reads from: every repo and item,
// rebuilt by replay and kept current by the store's publisher. It renders
// each item it changes.
type index struct {
	mu      sync.RWMutex
	wf      workflow.Workflow
	itemDir string // where items are rendered
	repoDir string // where repos are cloned

	repos   map[uuid.UUID]*Repo
	byName  map[string]uuid.UUID
	items   map[uuid.UUID]*Item
	byRef   map[itemKey]uuid.UUID
	lastNum map[uuid.UUID]int // by repo ID
	seq     int64             // the last event applied
}

func newIndex(wf workflow.Workflow, itemDir, repoDir string) *index {
	return &index{
		wf: wf, itemDir: itemDir, repoDir: repoDir,
		repos: map[uuid.UUID]*Repo{}, byName: map[string]uuid.UUID{},
		items: map[uuid.UUID]*Item{}, byRef: map[itemKey]uuid.UUID{},
		lastNum: map[uuid.UUID]int{},
	}
}

// itemKey finds an item by its repo's ID and its number.
type itemKey struct {
	repo uuid.UUID
	n    int
}

// ref is how messages name an item: rcy.sh/test#3.
func ref(repo string, n int) string { return fmt.Sprintf("%s#%d", repo, n) }

// Publish applies one recorded event. During replay items aren't rendered;
// Open renders them all once it's done. A projection error is logged, not
// returned: the event is already stored, and failing here would only stop
// the views from seeing the events after it.
func (x *index) Publish(rec evoke.RecordedEvent, replay bool) error {
	x.mu.Lock()
	it, err := x.apply(rec)
	x.mu.Unlock()
	if err != nil {
		log.Printf("index: event %d (%s): %v", rec.Sequence, rec.EventType, err)
		return nil
	}
	if it != nil && !replay {
		x.mu.RLock()
		err := x.render(it)
		x.mu.RUnlock()
		if err != nil {
			log.Printf("render %s: %v", ref(it.Repo, it.Number), err)
		}
	}
	return nil
}

// apply updates the index for rec and returns the item it changed, if any.
func (x *index) apply(rec evoke.RecordedEvent) (*Item, error) {
	x.seq = rec.Sequence
	at := time.Unix(rec.RecordedAt, 0)
	switch e := rec.Event.(type) {
	case domain.RepoRegistered:
		x.repos[rec.AggregateID] = &Repo{ID: rec.AggregateID, Name: e.Name, Forge: e.Forge, URL: e.URL, Base: e.Base, Test: e.Test,
			Dir: filepath.Join(x.repoDir, filepath.FromSlash(e.Name))}
		x.byName[e.Name] = rec.AggregateID
		return nil, nil
	case domain.RepoFieldSet:
		r, ok := x.repos[rec.AggregateID]
		if !ok {
			return nil, fmt.Errorf("unknown repo %s", rec.AggregateID)
		}
		switch e.Key {
		case "base":
			r.Base = e.Value
		case "test":
			r.Test = e.Value
		}
		return nil, nil
	case domain.ItemCreated:
		r, ok := x.repos[e.RepoID]
		if !ok {
			return nil, fmt.Errorf("item %s: unknown repo %s", rec.AggregateID, e.RepoID)
		}
		it := &Item{
			ID: rec.AggregateID, RepoID: e.RepoID, Repo: r.Name, Number: e.Number, Slug: e.Slug,
			Title: e.Title, Body: e.Body, State: e.State,
			Sections: []Section{}, History: []Change{}, Created: at, Updated: at,
		}
		x.items[it.ID] = it
		x.byRef[itemKey{e.RepoID, e.Number}] = it.ID
		if e.Number > x.lastNum[e.RepoID] {
			x.lastNum[e.RepoID] = e.Number
		}
		return it, nil
	}

	it, ok := x.items[rec.AggregateID]
	if !ok {
		return nil, fmt.Errorf("unknown item %s", rec.AggregateID)
	}
	it.Updated = at
	switch e := rec.Event.(type) {
	case domain.ItemFieldSet:
		switch e.Key {
		case "title":
			it.Title = e.Value
		case "test":
			it.Test = e.Value
		case "base":
			it.Base = e.Value
		}
	case domain.Transitioned:
		it.State = e.To
		it.History = append(it.History, Change{Seq: rec.Sequence, At: at, Event: e.Event, From: e.From, To: e.To, Actor: e.Actor})
	case domain.SectionAppended:
		it.Sections = append(it.Sections, Section{Section: e.Section, Actor: e.Actor, At: at})
	default:
		return nil, fmt.Errorf("unhandled event %T", rec.Event)
	}
	return it, nil
}

// view returns a copy of it, safe to hand out, with its derived fields set.
func (x *index) view(it *Item) Item {
	v := *it
	if r, ok := x.repos[it.RepoID]; ok {
		v.Repo = r.Name // current, should the repo be renamed
	}
	v.Sections = append([]Section{}, it.Sections...)
	v.History = append([]Change{}, it.History...)
	st, _ := x.wf.State(it.State)
	v.Owner = domain.OwnerKind(st.Owner)
	v.Waiting = v.Owner == domain.KindHuman
	v.Events = x.wf.Events(it.State)
	if v.Events == nil {
		v.Events = []string{}
	}
	v.Path = x.pathFor(it)
	return v
}

func (x *index) repo(name string) (Repo, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	id, ok := x.byName[name]
	if !ok {
		return Repo{}, fmt.Errorf("repo %s: %w", name, domain.ErrNotFound)
	}
	return *x.repos[id], nil
}

func (x *index) repoList() []Repo {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := make([]Repo, 0, len(x.repos))
	for _, r := range x.repos {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (x *index) nextNumber(repo uuid.UUID) int {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return x.lastNum[repo] + 1
}

func (x *index) item(repo string, n int) (Item, error) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	id, ok := x.byRef[itemKey{x.byName[repo], n}]
	if !ok {
		return Item{}, fmt.Errorf("item %s: %w", ref(repo, n), domain.ErrNotFound)
	}
	return x.view(x.items[id]), nil
}

func (x *index) itemList(f Filter) []Item {
	x.mu.RLock()
	defer x.mu.RUnlock()
	out := []Item{}
	for _, it := range x.items {
		if f.Repo != "" && it.RepoID != x.byName[f.Repo] || f.State != "" && it.State != f.State {
			continue
		}
		v := x.view(it)
		if f.Waiting && !v.Waiting {
			continue
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Repo != out[j].Repo {
			return out[i].Repo < out[j].Repo
		}
		return out[i].Number < out[j].Number
	})
	return out
}
