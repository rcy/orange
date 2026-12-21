package engine

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"orange/internal/agent"
	"orange/internal/service"
)

// run is an agent run being recorded as events.
type run struct {
	e       *Engine
	id      uuid.UUID
	started time.Time
}

// startAgent runs r on item it for stage, recording it: StartRun with the
// prompt, the item as the agent gets it (service.Markdown) and the tools,
// then each message as it arrives. The caller decides how the run went and
// calls finish.
func (e *Engine) startAgent(it service.Item, stage string, r agent.Run) (*run, *agent.Event, error) {
	r.Bin = e.cfg.Claude
	r.Ctx = e.ctx
	r.Input = service.Markdown(it)
	id, err := e.svc.StartRun(it.ID, stage, r.Prompt, r.Input, r.Tools, "", e.actor)
	if err != nil {
		return nil, nil, err
	}
	rn := &run{e: e, id: id, started: time.Now()}
	r.OnMessage = func(m json.RawMessage) {
		if err := e.svc.AppendRunOutput(id, m); err != nil {
			e.log.Printf("%s#%d: recording run %s: %v", it.Repo, it.Number, short(id.String()), err)
		}
	}
	e.log.Printf("%s#%d: %s run %s started", it.Repo, it.Number, stage, short(id.String()))
	ev, err := r.Start()
	if e.ctx != nil && e.ctx.Err() != nil {
		// orange is stopping and stopped the agent. Record nothing more: the
		// item stays in planning or coding with the run still open, and
		// Recover blocks it, with a note, when orange starts again.
		return rn, ev, errStopped
	}
	return rn, ev, err
}

// errStopped means the run was cut short because orange is stopping.
var errStopped = errors.New("orange is stopping")

// finish records how the run ended: outcome (done, blocked or failed), a
// short result, the cost from the agent's result event (if any), and the
// error, if it failed.
func (rn *run) finish(outcome, result string, ev *agent.Event, err error) {
	var cost float64
	if ev != nil {
		cost = ev.TotalCostUSD
	}
	var errText string
	if err != nil {
		errText = err.Error()
	}
	if ferr := rn.e.svc.FinishRun(rn.id, outcome, result, cost, time.Since(rn.started), errText, rn.e.actor); ferr != nil {
		rn.e.log.Printf("finishing run %s: %v", short(rn.id.String()), ferr)
	}
}
