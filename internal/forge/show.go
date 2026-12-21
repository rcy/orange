package forge

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"orange/internal/domain"
	"orange/internal/service"
	"orange/internal/tangled"
	"orange/internal/workflow"
)

// show makes an item's issue show where the item is: the issue carries
// the orange:<state> label for its state (and no other orange label),
// orange's posts (its plan, questions, work, and the merge) are comments
// on it, each posted once, and once the item is finished the issue is
// too: completed when the work landed, closed when it was abandoned in
// orange (an item abandoned from Tangled leaves its issue as people left
// it).
// It's a reconciliation, done on every poll, so anything that failed is
// tried again the next time.
func (p *Poller) show(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item, t tangled.TicketView) {
	cur, err := p.svc.Item(r.Name, it.Number) // after anything this poll did
	if err != nil {
		return
	}
	if err := p.defineLabels(ctx, c, tr); err != nil {
		p.Log.Printf("%s: defining orange's labels: %v", r.Name, err)
		return
	}
	if cur, err = p.review(ctx, c, r, tr, cur); err != nil {
		p.Log.Printf("%s#%d: %v", r.Name, cur.Number, err)
	}
	if ref, err := p.label(ctx, c, tr, cur, t); err != nil {
		p.Log.Printf("%s#%d: labelling the issue: %v", r.Name, cur.Number, err)
	} else if ref.CID != "" {
		t.CID = ref.CID // the label changed the issue: post against its new version
	}
	if err := p.post(ctx, c, r, tr, cur, t); err != nil {
		p.Log.Printf("%s#%d: posting to the issue: %v", r.Name, cur.Number, err)
		return // finish the issue only once everything is posted
	}
	if err := p.finishPull(ctx, c, r, tr, cur); err != nil {
		p.Log.Printf("%s#%d: %v", r.Name, cur.Number, err)
	}
	if t.State == "open" {
		state := ""
		switch cur.State {
		case workflow.Final:
			state = "completed"
		case workflow.Abandoned:
			// Only if it was given up on in orange: if it was given up on
			// on Tangled (closed, or orange unassigned), that's for people
			// there to settle.
			if !hasSignalFrom(cur, "abandon", "tangled") {
				state = "closed"
			}
		}
		if state != "" {
			if _, err := c.SetTicketState(ctx, tr, t.URI, state); err != nil {
				p.Log.Printf("%s#%d: marking the issue %s: %v", r.Name, cur.Number, state, err)
			} else {
				p.Log.Printf("%s#%d: marked the issue %s", r.Name, cur.Number, state)
			}
		}
	}
}

// labelKey is the label orange shows for state.
func labelKey(state string) string { return "orange-" + state }

func isOrangeLabel(key string) bool { return strings.HasPrefix(key, "orange-") }

// defineLabels defines an orange:<state> label for every state in the
// repo, once per run of orange (defining is idempotent, so a restart
// just checks them again). Colors say who acts next: red you, blue
// orange, green done, gray abandoned.
func (p *Poller) defineLabels(ctx context.Context, c *tangled.Client, tr tangled.Repo) error {
	if p.defined[tr.DID] {
		return nil
	}
	for _, s := range p.svc.Workflow().States {
		color := "#2563EB"
		switch {
		case s.Name == workflow.Final:
			color = "#16A34A"
		case s.Name == workflow.Abandoned:
			color = "#6B7280"
		case s.Owner == workflow.Human:
			color = "#DC2626"
		}
		if _, err := c.DefineLabel(ctx, tr, labelKey(s.Name), "orange:"+s.Name, color); err != nil {
			return err
		}
	}
	p.defined[tr.DID] = true
	return nil
}

// label gives the issue exactly one orange label, its item's state's,
// leaving everyone else's labels alone. If it changed the issue, it
// returns the issue's new version.
func (p *Poller) label(ctx context.Context, c *tangled.Client, tr tangled.Repo, it service.Item, t tangled.TicketView) (tangled.StrongRef, error) {
	want := labelKey(it.State)
	var have []string
	for _, l := range t.Value.Labels {
		if isOrangeLabel(l.Key) {
			have = append(have, l.Key)
		}
	}
	if len(have) == 1 && have[0] == want {
		return tangled.StrongRef{}, nil
	}
	return c.SetLabels(ctx, tr, t.URI, func(k string) bool { return !isOrangeLabel(k) }, []string{want})
}

// A post is something orange says on an item's issue, once: Key names it
// for good (a section's place, or a move's sequence number), and Seq is
// when it happened, so posts go out in the order things did.
type post struct {
	Key  string
	Text string
	Seq  int64
}

// posts are what orange says on the issue about an item: its plan,
// blocked notes, the implemented summary and the merge, and short notices
// when it starts planning. Nothing that came from Tangled is
// said back.
//
// links gives the URLs of the issues and pull requests orange knows, by
// number: orange's own notes link the ones they name.
func posts(it service.Item, links map[int]string) []post {
	var out []post
	for i, s := range it.Sections {
		if s.Actor.Source == "tangled" {
			continue
		}
		key := fmt.Sprintf("section-%d", i)
		switch s.Kind {
		case "plan":
			out = append(out, post{key, "### Plan\n\n" + s.Body + "\n\n`/approve` to have orange code it, or `/revise <feedback>` for another plan.", s.Seq})
		case "blocked":
			next := "`/retry` when it's sorted out."
			if it.State == "code-blocked" || strings.Contains(s.Body, "Questions:") {
				next = "Answer with `/retry <answers>`."
			}
			out = append(out, post{key, "### " + s.Heading + "\n\n" + s.Body + "\n\n" + next, s.Seq})
		case "implemented":
			out = append(out, post{key, "### Implemented\n\n" + s.Body, s.Seq})
		case "merged":
			out = append(out, post{key, "### Merged\n\n" + s.Body, s.Seq})
		case "split":
			out = append(out, post{key, "### Split\n\n" + s.Body + "\n\n`/approve` to have orange do it in these steps, one at a time (each its own issue), or `/revise <feedback>` for another plan.", s.Seq})
		case "conflict", "resolved":
			out = append(out, post{key, "### " + s.Heading + "\n\n" + s.Body, s.Seq})
		case "steps":
			out = append(out, post{key, linkNumbers(s.Body, links), s.Seq})
		}
	}
	if it.Pull != nil {
		out = append(out, post{"pull", fmt.Sprintf("Pull request [#%d]("+it.Pull.URL+") is up for review. Merge it to finish; for changes, comment (on its lines too), then `/revise` (here or on the pull request).", tangled.Number(it.Pull.Ref)), it.Pull.Seq})
	}
	for _, h := range it.History {
		if h.Actor.Kind != domain.KindEngine {
			continue
		}
		if h.To == "planning" {
			out = append(out, post{fmt.Sprintf("move-%d", h.Seq), "orange is planning this.", h.Seq})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

var number = regexp.MustCompile(`(^|[\s(,])#(\d+)\b`)

// linkNumbers makes each #N in text that links has a URL for a link to it
// (Tangled links only mentions it records itself, not a bare #N).
func linkNumbers(text string, links map[int]string) string {
	return number.ReplaceAllStringFunc(text, func(m string) string {
		sub := number.FindStringSubmatch(m)
		n, _ := strconv.Atoi(sub[2])
		if u := links[n]; u != "" {
			return sub[1] + "[#" + sub[2] + "](" + u + ")"
		}
		return m
	})
}

// links are the URLs of the repo's issues and pull requests orange knows,
// by number.
func (p *Poller) links(repo string) map[int]string {
	out := map[int]string{}
	for _, it := range p.svc.Items(service.Filter{Repo: repo}) {
		if it.Link != nil && it.Link.URL != "" {
			out[it.Number] = it.Link.URL
		}
		if it.Pull != nil && it.Pull.URL != "" {
			out[tangled.Number(it.Pull.Ref)] = it.Pull.URL
		}
	}
	return out
}

// marker is hidden in each post, so orange can tell a post it made from
// one it didn't (if it stopped after posting, before recording it).
func marker(key string) string { return "<!-- orange:" + key + " -->" }

// post says on the issue whatever about the item hasn't been said: each
// post is recorded on the item when said (as a handled ref), and before
// posting orange looks for its own earlier post of it.
func (p *Poller) post(ctx context.Context, c *tangled.Client, r service.Repo, tr tangled.Repo, it service.Item, t tangled.TicketView) error {
	var pending []post
	for _, ps := range posts(it, p.links(r.Name)) {
		if !p.svc.HasRef(it.ID, "post:"+ps.Key) {
			pending = append(pending, ps)
		}
	}
	if len(pending) == 0 {
		return nil
	}
	existing, err := c.Comments(ctx, t.URI)
	if err != nil {
		return err
	}
	said := func(key string) bool {
		for _, cm := range existing {
			if cm.Editor == c.DID && strings.Contains(cm.Body.Text, marker(key)) {
				return true
			}
		}
		return false
	}
	me := domain.Actor{Kind: domain.KindEngine, ID: "orange", Source: "tangled"}
	for _, ps := range pending {
		if !said(ps.Key) {
			if _, err := c.Comment(ctx, tr, t.Ref(), nil, ps.Text+"\n\n"+marker(ps.Key)); err != nil {
				return err
			}
		}
		if _, err := p.svc.MarkHandled(r.Name, it.Number, "post:"+ps.Key, me); err != nil && !errors.Is(err, domain.ErrExists) {
			return err
		}
	}
	return nil
}

// hasSignalFrom reports whether signal was last fired on the item from
// source.
func hasSignalFrom(it service.Item, signal, source string) bool {
	for i := len(it.History) - 1; i >= 0; i-- {
		if it.History[i].Signal == signal {
			return it.History[i].Actor.Source == source
		}
	}
	return false
}
