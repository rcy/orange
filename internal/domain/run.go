package domain

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/rcy/evoke"
)

// A Run is one agent run on an item: what it was asked (prompt and input),
// everything it said (one RunOutput per stream-json message), and how it
// ended. Runs are aggregates of their own, so an item's stream, which item
// commands load whole, never holds a transcript.

// RunStarted: an agent run began on item ItemID.
type RunStarted struct {
	ItemID uuid.UUID `json:"item_id"`
	Stage  string    `json:"stage"`  // "plan" or "implement"
	Prompt string    `json:"prompt"` // the -p prompt
	Input  string    `json:"input"`  // what the agent got on stdin: the item as markdown
	Tools  []string  `json:"tools"`
	Model  string    `json:"model,omitempty"`
}

// RunOutput: one stream-json message from the agent. A message larger than
// MaxRunMessage is stored cut short, as a JSON string of its start, with
// Truncated set and Bytes its original size.
type RunOutput struct {
	Message   json.RawMessage `json:"message"`
	Truncated bool            `json:"truncated,omitempty"`
	Bytes     int             `json:"bytes,omitempty"`
}

// RunFinished: the run ended.
type RunFinished struct {
	Outcome    string  `json:"outcome"` // one of RunOutcomes
	Result     string  `json:"result,omitempty"`
	CostUSD    float64 `json:"cost_usd"`
	DurationMS int64   `json:"duration_ms"`
	Error      string  `json:"error,omitempty"`
}

// RunOutcomes are how a run can end: done (it did its job), blocked (it
// stopped with questions), failed (it, or orange around it, went wrong).
var RunOutcomes = []string{"done", "blocked", "failed"}

// MaxRunMessage is the largest message a RunOutput holds whole (256 KB).
// Agent messages are rarely near it; it keeps one huge tool result from
// bloating the store, and every event well under NATS's 1 MB limit.
const MaxRunMessage = 256 << 10

// StartRun begins run ID on ItemID. Only the engine runs agents.
type StartRun struct {
	ID     uuid.UUID
	ItemID uuid.UUID
	Stage  string
	Prompt string
	Input  string
	Tools  []string
	Model  string
	Actor  Actor
}

func (c StartRun) AggregateID() uuid.UUID { return c.ID }

// FinishRun ends run ID.
type FinishRun struct {
	ID         uuid.UUID
	Outcome    string
	Result     string
	CostUSD    float64
	DurationMS int64
	Error      string
	Actor      Actor
}

func (c FinishRun) AggregateID() uuid.UUID { return c.ID }

// NewRunOutput makes the event for one agent message, cutting it short if
// it is over MaxRunMessage. msg must be valid JSON.
//
// Appending output isn't a command on the Run aggregate: evoke's handler
// loads an aggregate's whole stream for every command, which for a run
// means its whole transcript for every message. The service checks the run
// is started and not finished (from its index, under its lock) and records
// the event directly.
func NewRunOutput(msg json.RawMessage) (RunOutput, error) {
	if !json.Valid(msg) {
		return RunOutput{}, fmt.Errorf("run output is not JSON: %w", ErrInvalid)
	}
	if len(msg) <= MaxRunMessage {
		return RunOutput{Message: msg}, nil
	}
	head, _ := json.Marshal(string(msg[:MaxRunMessage]))
	return RunOutput{Message: head, Truncated: true, Bytes: len(msg)}, nil
}

// Run is one agent run.
type Run struct {
	ID       uuid.UUID
	Started  bool
	Finished bool
}

// NewRun returns the empty Run aggregate for id.
func NewRun(id uuid.UUID) *Run { return &Run{ID: id} }

func (r *Run) HandleCommand(cmd evoke.Command) ([]evoke.Event, error) {
	switch c := cmd.(type) {
	case StartRun:
		if c.Actor.Kind != KindEngine {
			return nil, fmt.Errorf("only the engine runs agents: %w", ErrNotAllowed)
		}
		if r.Started {
			return nil, fmt.Errorf("run %s: %w", c.ID, ErrExists)
		}
		if c.ItemID == uuid.Nil || c.Stage == "" {
			return nil, fmt.Errorf("a run needs an item and a stage: %w", ErrInvalid)
		}
		return []evoke.Event{RunStarted{ItemID: c.ItemID, Stage: c.Stage, Prompt: c.Prompt, Input: c.Input, Tools: c.Tools, Model: c.Model}}, nil
	case FinishRun:
		if c.Actor.Kind != KindEngine {
			return nil, fmt.Errorf("only the engine runs agents: %w", ErrNotAllowed)
		}
		if !r.Started {
			return nil, fmt.Errorf("run %s: %w", c.ID, ErrNotFound)
		}
		if r.Finished {
			return nil, fmt.Errorf("run %s already finished: %w", c.ID, ErrConflict)
		}
		if !slices.Contains(RunOutcomes, c.Outcome) {
			return nil, fmt.Errorf("run outcome %q (want one of %v): %w", c.Outcome, RunOutcomes, ErrInvalid)
		}
		return []evoke.Event{RunFinished{Outcome: c.Outcome, Result: c.Result, CostUSD: c.CostUSD, DurationMS: c.DurationMS, Error: c.Error}}, nil
	}
	return nil, fmt.Errorf("run: unknown command %T", cmd)
}

func (r *Run) Apply(e evoke.Event) error {
	switch e.(type) {
	case RunStarted:
		r.Started = true
	case RunOutput:
	case RunFinished:
		r.Finished = true
	default:
		return fmt.Errorf("run: unknown event %T", e)
	}
	return nil
}
