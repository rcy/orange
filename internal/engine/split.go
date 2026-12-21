package engine

import (
	"errors"
	"fmt"
	"strings"

	"orange/internal/domain"
	"orange/internal/service"
	"orange/internal/workflow"
)

// splits carries out every approved split, one step at a time: each step
// is an item of its own (on Tangled, its own issue), made and started once
// the step before it is done. A split is done when its last step is.
func (e *Engine) splits() {
	for _, p := range e.svc.Items(service.Filter{State: "split"}) {
		if e.ctx.Err() != nil {
			return
		}
		e.advance(p)
	}
}

// advance does what's next for the split item p: wait for its current
// step, start the next one, or finish.
func (e *Engine) advance(p service.Item) {
	steps := service.LatestSplit(p.Sections)
	k := len(p.Children) // steps made so far
	if k > 0 {
		last := p.Children[k-1]
		switch last.State {
		case workflow.Final:
			// On to the next.
		case workflow.Abandoned:
			e.noteOnce(p, "step-abandoned:"+last.ID.String(), domain.Section{Kind: "steps", Heading: fmt.Sprintf("Step %d abandoned", last.Step),
				Body: fmt.Sprintf("Step %d of %d (#%d) was abandoned, so the steps after it wait. `/abandon` this to give up on the whole job.", last.Step, len(steps), last.Number)})
			return
		case "draft":
			// Made, but not started (orange stopped in between).
			e.startStep(p, last, len(steps))
			return
		default:
			return // under way
		}
	}
	if k >= len(steps) {
		var list []string
		for _, c := range p.Children {
			list = append(list, fmt.Sprintf("#%d", c.Number))
		}
		note := &domain.Section{Kind: "steps", Heading: "Done", Body: fmt.Sprintf("All %d steps are done: %s.", len(steps), strings.Join(list, ", "))}
		if _, err := e.svc.Fire(p.Repo, p.Number, "done", e.actor, "split", note); err != nil {
			e.log.Printf("%s#%d: finishing the split: %v", p.Repo, p.Number, err)
			return
		}
		e.log.Printf("%s#%d: all %d steps done", p.Repo, p.Number, len(steps))
		return
	}
	child, err := e.svc.NewStep(e.ctx, p, k+1, e.actor)
	if err != nil {
		e.logOnce(p, fmt.Sprintf("making step %d: %v", k+1, err))
		return
	}
	e.log.Printf("%s#%d: step %d of %d is #%d", p.Repo, p.Number, k+1, len(steps), child.Number)
	e.startStep(p, service.ItemRef{ID: child.ID, Repo: child.Repo, Number: child.Number, Step: child.Step, State: child.State}, len(steps))
}

// startStep says on p that step c has started, and starts it.
func (e *Engine) startStep(p service.Item, c service.ItemRef, n int) {
	e.noteOnce(p, "step-started:"+c.ID.String(), domain.Section{Kind: "steps", Heading: fmt.Sprintf("Step %d of %d", c.Step, n),
		Body: fmt.Sprintf("Step %d of %d is #%d.", c.Step, n, c.Number)})
	if _, err := e.svc.Fire(c.Repo, c.Number, "start", e.actor, "draft", nil); err != nil && !errors.Is(err, domain.ErrConflict) {
		e.log.Printf("%s#%d: starting step %d: %v", c.Repo, c.Number, c.Step, err)
	}
}

// noteOnce adds sec to p, once for ref.
func (e *Engine) noteOnce(p service.Item, ref string, sec domain.Section) {
	if e.svc.HasRef(p.ID, ref) {
		return
	}
	if _, err := e.svc.AppendSectionRef(p.Repo, p.Number, sec, e.actor, ref); err != nil && !errors.Is(err, domain.ErrExists) {
		e.log.Printf("%s#%d: %v", p.Repo, p.Number, err)
	}
}

// logOnce logs msg about p, unless it's what was last logged about p
// (the split pass runs often, and a failure may last).
func (e *Engine) logOnce(p service.Item, msg string) {
	if e.splitErr[p.ID] == msg {
		return
	}
	e.splitErr[p.ID] = msg
	e.log.Printf("%s#%d: %s", p.Repo, p.Number, msg)
}
