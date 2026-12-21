package service

import (
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rcy/evoke"
)

// Record is one event from the store, as the event stream sends it.
type Record struct {
	Seq         int64     `json:"seq"`
	At          time.Time `json:"at"`
	AggregateID uuid.UUID `json:"aggregate_id"`
	Type        string    `json:"type"`
	Event       any       `json:"event"`
}

func record(rec evoke.RecordedEvent) Record {
	return Record{Seq: rec.Sequence, At: time.Unix(rec.RecordedAt, 0), AggregateID: rec.AggregateID, Type: rec.EventType, Event: rec.Event}
}

// subBuffer is how many events a subscriber may fall behind by before it
// is dropped (its channel closed); it can catch up again with Replay.
const subBuffer = 256

// hub hands each newly recorded event to every subscriber. It is registered
// on the store after replay, so it only sees live events.
type hub struct {
	mu   sync.Mutex
	subs map[chan Record]bool
}

func (h *hub) Publish(rec evoke.RecordedEvent, replay bool) error {
	if replay {
		return nil
	}
	r := record(rec)
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- r:
		default: // too far behind: drop it rather than hold up the service
			delete(h.subs, ch)
			close(ch)
		}
	}
	return nil
}

// Subscribe returns a channel of every event recorded from now on, and a
// function that ends the subscription. The channel is closed when the
// subscription ends, or if the subscriber falls subBuffer events behind.
//
// To follow the log from a point without gaps, subscribe first, then
// Replay from that point, then read the channel, skipping events already
// replayed (an event recorded during the replay can arrive both ways).
func (s *Service) Subscribe() (<-chan Record, func()) {
	ch := make(chan Record, subBuffer)
	s.hub.mu.Lock()
	s.hub.subs[ch] = true
	s.hub.mu.Unlock()
	return ch, func() {
		s.hub.mu.Lock()
		defer s.hub.mu.Unlock()
		if s.hub.subs[ch] {
			delete(s.hub.subs, ch)
			close(ch)
		}
	}
}

// Replay calls fn with every stored event after sequence number since, in
// order.
func (s *Service) Replay(since int64, fn func(Record) error) error {
	return s.store.ReplayFrom(since+1, func(rec evoke.RecordedEvent, _ bool) error {
		return fn(record(rec))
	})
}
