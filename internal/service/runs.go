package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/rcy/evoke"

	"orange/internal/domain"
)

// StartRun records the start of an agent run on item itemID and returns
// its ID: the prompt and input it is given, and the tools it may use.
func (s *Service) StartRun(itemID uuid.UUID, stage, prompt, input string, tools []string, model string, by domain.Actor) (uuid.UUID, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.idx.itemByID(itemID); err != nil {
		return uuid.Nil, err
	}
	id := uuid.New()
	err := s.runs.Handle(domain.StartRun{ID: id, ItemID: itemID, Stage: stage, Prompt: prompt, Input: input, Tools: tools, Model: model, Actor: by})
	return id, clean(err)
}

// AppendRunOutput records one stream-json message from run id, which must
// have started and not finished. It records directly rather than through
// the Run aggregate (see domain.NewRunOutput for why); the index, checked
// under s.mu like every command, knows the run's state.
func (s *Service) AppendRunOutput(id uuid.UUID, msg json.RawMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.idx.run(id)
	if err != nil {
		return err
	}
	if !r.Running {
		return fmt.Errorf("run %s has finished: %w", id, domain.ErrConflict)
	}
	ev, err := domain.NewRunOutput(msg)
	if err != nil {
		return err
	}
	return s.store.Record(id, []evoke.Event{ev})
}

// FinishRun records how run id ended.
func (s *Service) FinishRun(id uuid.UUID, outcome, result string, cost float64, took time.Duration, errText string, by domain.Actor) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.idx.run(id); err != nil {
		return err
	}
	return clean(s.runs.Handle(domain.FinishRun{ID: id, Outcome: outcome, Result: result, CostUSD: cost,
		DurationMS: took.Milliseconds(), Error: errText, Actor: by}))
}

// FindRun returns the run whose ID is, or starts with, ref.
func (s *Service) FindRun(ref string) (RunInfo, error) { return s.idx.findRun(ref) }

// Transcript is everything a run recorded.
type Transcript struct {
	Run      RunInfo             `json:"run"`
	Item     string              `json:"item"` // repo#N
	Started  domain.RunStarted   `json:"started"`
	Messages []domain.RunOutput  `json:"messages"`
	Finished *domain.RunFinished `json:"finished,omitempty"`
}

// Transcript reads run id's events from the store; the index keeps only
// their summary.
func (s *Service) Transcript(id uuid.UUID) (Transcript, error) {
	info, err := s.idx.run(id)
	if err != nil {
		return Transcript{}, err
	}
	recs, err := s.store.LoadStream(id)
	if err != nil {
		return Transcript{}, err
	}
	t := Transcript{Run: info, Messages: []domain.RunOutput{}}
	if it, err := s.idx.itemByID(info.ItemID); err == nil {
		t.Item = ref(it.Repo, it.Number)
	}
	for _, rec := range recs {
		switch e := rec.Event.(type) {
		case domain.RunStarted:
			t.Started = e
		case domain.RunOutput:
			t.Messages = append(t.Messages, e)
		case domain.RunFinished:
			t.Finished = &e
		}
		// The stream may have moved on since the index was read.
		if rec.Sequence > t.Run.LastSeq {
			t.Run.LastSeq = rec.Sequence
		}
	}
	return t, nil
}

// ItemByID returns the item with id.
func (s *Service) ItemByID(id uuid.UUID) (Item, error) { return s.idx.itemByID(id) }

// RecordPush records that the engine pushed item id's branch.
func (s *Service) RecordPush(id uuid.UUID, branch, baseSHA, headSHA, remote string, by domain.Actor) (Item, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.idx.itemByID(id); err != nil {
		return Item{}, err
	}
	if err := s.items.Handle(domain.RecordPush{ID: id, Branch: branch, BaseSHA: baseSHA, HeadSHA: headSHA, Remote: remote, Actor: by}); err != nil {
		return Item{}, clean(err)
	}
	return s.idx.itemByID(id)
}

// SetRepoPrompt sets repo's own prompt for stage; empty text resets it to
// the default.
func (s *Service) SetRepoPrompt(repo, stage, text string) (Repo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.idx.repo(repo)
	if err != nil {
		return Repo{}, err
	}
	if err := s.repos.Handle(domain.SetRepoPrompt{ID: r.ID, Stage: stage, Text: text}); err != nil {
		return Repo{}, clean(err)
	}
	return s.idx.repo(repo)
}
