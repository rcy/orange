package tangled

import (
	"context"
	"fmt"
	"time"
)

// ProbeStep is one step of Probe: what it did, whether it worked, and for
// writes, how long bobbin took to show the change.
type ProbeStep struct {
	Name   string        `json:"name"`
	OK     bool          `json:"ok"`
	Detail string        `json:"detail"`
	Took   time.Duration `json:"took"`
	Seen   time.Duration `json:"seen,omitempty"` // until bobbin showed it
}

// ProbeLabel is the label Probe defines, adds and removes.
const ProbeLabel = "orange-probe"

// Probe checks, on a real repo, every read and write orange relies on, as
// c's account: it opens an issue assigned to the account, comments on it,
// defines a label and adds and removes it, and closes the issue, reading
// each change back through bobbin. It stops at the first failure, closing
// the issue if it got as far as opening one. step is called as each step
// finishes.
func Probe(ctx context.Context, c *Client, repo string, step func(ProbeStep)) (steps []ProbeStep) {
	do := func(name string, f func() (string, error), seen func() (bool, error)) bool {
		start := time.Now()
		detail, err := f()
		s := ProbeStep{Name: name, OK: err == nil, Detail: detail, Took: time.Since(start).Round(time.Millisecond)}
		if err != nil {
			s.Detail = err.Error()
		} else if seen != nil {
			at := time.Now()
			ok, err := waitFor(ctx, 45*time.Second, seen)
			s.Seen = time.Since(at).Round(100 * time.Millisecond)
			switch {
			case err != nil:
				s.OK, s.Detail = false, fmt.Sprintf("%s; reading it back: %v", detail, err)
			case !ok:
				s.OK, s.Detail = false, fmt.Sprintf("%s; bobbin didn't show it within 45s", detail)
			}
		}
		steps = append(steps, s)
		step(s)
		return s.OK
	}

	var r Repo
	if !do("look up the repo", func() (string, error) {
		var err error
		r, err = c.Repo(ctx, repo)
		return fmt.Sprintf("%s is %s on %s", repo, r.DID, r.Knot), err
	}, nil) {
		return steps
	}
	if !do("read its tickets and labels", func() (string, error) {
		ts, err := c.Tickets(ctx, r, "")
		if err != nil {
			return "", err
		}
		ls, err := c.LabelDefinitions(ctx, r)
		return fmt.Sprintf("%d tickets, %d labels defined", len(ts), len(ls)), err
	}, nil) {
		return steps
	}

	var issue StrongRef
	ticket := func() (TicketView, bool, error) {
		ts, err := c.Tickets(ctx, r, "")
		for _, t := range ts {
			if t.URI == issue.URI {
				return t, true, err
			}
		}
		return TicketView{}, false, err
	}
	if !do("open an issue assigned to "+c.DID, func() (string, error) {
		var err error
		issue, err = c.CreateIssue(ctx, r, "orange probe "+time.Now().Format("2006-01-02 15:04:05"),
			"Opened by `orange tangled probe` to check what orange can do here. It closes this issue when it's done; safe to ignore.", []string{c.DID})
		return fmt.Sprintf("#%d %s", Number(issue.URI), issue.URI), err
	}, func() (bool, error) {
		t, ok, err := ticket()
		return ok && t.Value.AssignedTo(c.DID), err
	}) {
		return steps
	}

	// From here on, whatever fails, close the issue the probe opened.
	closed := false
	defer func() {
		if closed {
			return
		}
		ref, err := c.SetTicketState(ctx, r, issue.URI, "closed")
		s := ProbeStep{Name: "close the issue (after the failure)", OK: err == nil, Detail: ref.CID}
		if err != nil {
			s.Detail = err.Error()
		}
		steps = append(steps, s)
		step(s)
	}()

	var cm StrongRef
	if !do("comment on it", func() (string, error) {
		var err error
		cm, err = c.Comment(ctx, r, issue, nil, "orange probe: a comment from orange's account.")
		return cm.URI, err
	}, func() (bool, error) {
		cs, err := c.Comments(ctx, issue.URI)
		for _, x := range cs {
			if x.URI == cm.URI && x.Editor == c.DID {
				return true, err
			}
		}
		return false, err
	}) {
		return steps
	}

	if !do("define the label "+ProbeLabel, func() (string, error) {
		ref, err := c.DefineLabel(ctx, r, ProbeLabel, "orange:probe", "#f97316")
		return ref.URI, err
	}, func() (bool, error) {
		ls, err := c.LabelDefinitions(ctx, r)
		for _, l := range ls {
			if l.Key() == ProbeLabel {
				return true, err
			}
		}
		return false, err
	}) {
		return steps
	}

	hasLabel := func(want bool) func() (bool, error) {
		return func() (bool, error) {
			t, ok, err := ticket()
			if !ok || err != nil {
				return false, err
			}
			for _, l := range t.Value.Labels {
				if l.Key == ProbeLabel {
					return want, nil
				}
			}
			return !want, nil
		}
	}
	all := func(string) bool { return true }
	if !do("add the label to the issue", func() (string, error) {
		ref, err := c.SetLabels(ctx, r, issue.URI, all, []string{ProbeLabel})
		return ref.CID, err
	}, hasLabel(true)) {
		return steps
	}
	if !do("remove it again", func() (string, error) {
		ref, err := c.SetLabels(ctx, r, issue.URI, func(k string) bool { return k != ProbeLabel }, nil)
		return ref.CID, err
	}, hasLabel(false)) {
		return steps
	}

	closed = do("close the issue", func() (string, error) {
		ref, err := c.SetTicketState(ctx, r, issue.URI, "closed")
		return ref.CID, err
	}, func() (bool, error) {
		t, ok, err := ticket()
		return ok && t.State == "closed", err
	}) || true // a failed close isn't retried
	return steps
}

// waitFor calls f every second until it reports true, ctx is done, or
// timeout passes; errors from f end the wait.
func waitFor(ctx context.Context, timeout time.Duration, f func() (bool, error)) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		ok, err := f()
		if ok || err != nil {
			return ok, err
		}
		if time.Now().After(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
