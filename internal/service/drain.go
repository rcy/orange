package service

import "time"

// Shutdown asks the service to stop once the work in progress is done:
// the engine starts no new work, and orange serve exits when it's idle.
// Asking again changes nothing.
func (s *Service) Shutdown() { s.drainOnce.Do(func() { close(s.drain) }) }

// Draining is closed once a shutdown has been asked for.
func (s *Service) Draining() <-chan struct{} { return s.drain }

// IsDraining reports whether a shutdown has been asked for.
func (s *Service) IsDraining() bool {
	select {
	case <-s.drain:
		return true
	default:
		return false
	}
}

// InProgress is an agent run under way, as shutdown reports it.
type InProgress struct {
	Repo    string    `json:"repo"`
	Number  int       `json:"number"`
	Title   string    `json:"title"`
	State   string    `json:"state"`
	Stage   string    `json:"stage"`
	Started time.Time `json:"started"`
}

// Running lists the agent runs under way.
func (s *Service) Running() []InProgress {
	out := []InProgress{}
	for _, it := range s.Items(Filter{}) {
		for _, r := range it.Runs {
			if r.Running {
				out = append(out, InProgress{Repo: it.Repo, Number: it.Number, Title: it.Title, State: it.State, Stage: r.Stage, Started: r.Started})
			}
		}
	}
	return out
}
