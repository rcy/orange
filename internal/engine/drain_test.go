package engine

import (
	"context"
	"testing"
	"time"

	"orange/internal/agent/agenttest"
)

// TestShutdownFinishesTheRun: asked to shut down mid-run, the engine
// finishes that run, starts nothing new, and returns.
func TestShutdownFinishesTheRun(t *testing.T) {
	w := newWorld(t)
	one := w.item(t, "First")
	two := w.item(t, "Second")
	w.fake.Delay("0.3")
	w.fake.Respond(agenttest.Init(), agenttest.Text("Thinking."), agenttest.Result(map[string]any{"plan": "A plan."}, 0.1))
	done := make(chan error)
	go func() { done <- w.eng.Run(context.Background()) }()

	deadline := time.Now().Add(5 * time.Second)
	for len(w.svc.Running()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no run started")
		}
		time.Sleep(20 * time.Millisecond)
	}
	w.svc.Shutdown()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the engine didn't stop")
	}
	if a, b := w.get(t, one.Number), w.get(t, two.Number); a.State != "plan-review" || b.State != "plan" || len(b.Runs) != 0 {
		t.Errorf("after shutdown: #%d %s, #%d %s (%d runs)", a.Number, a.State, b.Number, b.State, len(b.Runs))
	}
	if len(w.svc.Running()) != 0 {
		t.Error("a run is still marked running")
	}
}
