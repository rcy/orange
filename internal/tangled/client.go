// Package tangled is orange's client for Tangled (tangled.org), the
// atproto code forge: it reads repos, tickets (issues and pull requests),
// comments and labels from bobbin, Tangled's index, and writes them as
// orange's account to the repo's knot.
//
// A write is three calls, as Tangled's own clients do it: a short-lived
// service token from the account's PDS (aud: the repo's DID; lxm: the
// method), the write itself on the repo's knot with that token, and an
// attestation on the account's PDS claiming the record the knot wrote.
// Reads need no account.
package tangled

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

// Bobbin is Tangled's index, where reads go.
const Bobbin = "https://api.tangled.org"

const userAgent = "orange"

// Client talks to Tangled: bobbin for reads, and (when signed in) the
// account's PDS and repos' knots for writes.
type Client struct {
	bobbin *atclient.APIClient
	pds    *atclient.APIClient // nil when not signed in
	dir    identity.Directory

	handlesMu sync.Mutex
	handles   map[string]string // DID -> handle, as resolved

	// DID is the signed-in account's DID ("" when not signed in).
	DID string
	// PDS is the signed-in account's PDS.
	PDS string
	// Logf logs each call to a service: writes always, reads if Verbose.
	Logf    func(format string, args ...any)
	Verbose bool
}

// New returns a client for reads only, against bobbin at host (Bobbin, or
// a stand-in in tests).
func New(host string) *Client {
	b := atclient.NewAPIClient(host)
	b.Headers.Set("User-Agent", userAgent)
	return &Client{bobbin: b, dir: identity.DefaultDirectory(), Logf: log.Printf}
}

// Login signs in as handle (or DID) with an app password, on the PDS the
// handle resolves to, and returns a client that can also write.
func Login(ctx context.Context, handle, password string) (*Client, error) {
	c := New(Bobbin)
	id, err := syntax.ParseAtIdentifier(strings.TrimPrefix(handle, "@"))
	if err != nil {
		return nil, fmt.Errorf("account %q: %w", handle, err)
	}
	var pds *atclient.APIClient
	err = c.call("pds", "com.atproto.server.createSession", true, func() error {
		var err error
		pds, err = atclient.LoginWithPassword(ctx, c.dir, id, password, "", nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	c.UsePDS(pds)
	return c, nil
}

// UsePDS gives the client a signed-in PDS session (Login does; tests pass
// a stand-in).
func (c *Client) UsePDS(pds *atclient.APIClient) {
	pds.Headers.Set("User-Agent", userAgent)
	c.pds = pds
	if pds.AccountDID != nil {
		c.DID = pds.AccountDID.String()
	}
	c.PDS = pds.Host
}

// ResolveDID turns a handle (or DID) into a DID.
func (c *Client) ResolveDID(ctx context.Context, s string) (string, error) {
	id, err := syntax.ParseAtIdentifier(strings.TrimPrefix(s, "@"))
	if err != nil {
		return "", err
	}
	if id.IsDID() {
		return id.String(), nil
	}
	ident, err := c.dir.Lookup(ctx, id)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", s, err)
	}
	return ident.DID.String(), nil
}

// Repo is a repo on Tangled: its own DID (where its records live) and the
// knot that hosts it.
type Repo struct {
	Name  string // owner/name, as given
	DID   string
	Knot  string // https origin
	Owner string // the owner's DID
}

// Repo looks up "owner/name" (owner a handle or DID).
func (c *Client) Repo(ctx context.Context, name string) (Repo, error) {
	owner, repo, ok := strings.Cut(name, "/")
	if !ok || owner == "" || repo == "" {
		return Repo{}, fmt.Errorf("repo %q: want owner/name", name)
	}
	ownerDID, err := c.ResolveDID(ctx, owner)
	if err != nil {
		return Repo{}, err
	}
	var view struct {
		URI  string `json:"uri"`
		Knot string `json:"knot"`
	}
	if err := c.get(ctx, "org.tangled.temp.repo.getRepoByName", map[string]any{"owner": ownerDID, "name": repo}, &view); err != nil {
		return Repo{}, err
	}
	uri, err := syntax.ParseATURI(view.URI)
	if err != nil {
		return Repo{}, fmt.Errorf("repo %s: uri %q: %w", name, view.URI, err)
	}
	if view.Knot == "" {
		return Repo{}, fmt.Errorf("repo %s: Tangled knows it but not its knot", name)
	}
	knot := view.Knot
	if !strings.Contains(knot, "://") {
		knot = "https://" + knot
	}
	return Repo{Name: name, DID: uri.Authority().String(), Knot: knot, Owner: ownerDID}, nil
}

// Collaborators lists the DIDs of a repo's collaborators (its
// org.tangled.graph.collaborator records, keyed by the collaborator's DID),
// read from its knot.
func (c *Client) Collaborators(ctx context.Context, r Repo) ([]string, error) {
	var out []string
	cursor := ""
	for {
		var page struct {
			Cursor  string `json:"cursor"`
			Records []struct {
				URI string `json:"uri"`
			} `json:"records"`
		}
		params := map[string]any{"repo": r.DID, "collection": "org.tangled.graph.collaborator", "limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		err := c.call("knot", "com.atproto.repo.listRecords (collaborators)", false, func() error {
			return c.knot(r, "").Get(ctx, "com.atproto.repo.listRecords", params, &page)
		})
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Records {
			if did := rec.URI[strings.LastIndex(rec.URI, "/")+1:]; strings.HasPrefix(did, "did:") {
				out = append(out, did)
			}
		}
		if page.Cursor == "" || page.Cursor == cursor || len(page.Records) == 0 {
			return out, nil
		}
		cursor = page.Cursor
	}
}

// Handle returns did's handle (cached), or did itself if it has none that
// verifies.
func (c *Client) Handle(ctx context.Context, did string) string {
	c.handlesMu.Lock()
	h, ok := c.handles[did]
	c.handlesMu.Unlock()
	if ok {
		return h
	}
	h = did
	if d, err := syntax.ParseDID(did); err == nil {
		if ident, err := c.dir.LookupDID(ctx, d); err == nil && !ident.Handle.IsInvalidHandle() {
			h = ident.Handle.String()
		}
	}
	c.handlesMu.Lock()
	if c.handles == nil {
		c.handles = map[string]string{}
	}
	c.handles[did] = h
	c.handlesMu.Unlock()
	return h
}

// KnowHandle tells the client did's handle, so Handle needn't look it up.
func (c *Client) KnowHandle(did, handle string) {
	c.handlesMu.Lock()
	if c.handles == nil {
		c.handles = map[string]string{}
	}
	c.handles[did] = handle
	c.handlesMu.Unlock()
}

// Replied reports whether the signed-in account has replied to comment
// (on subject).
func (c *Client) Replied(ctx context.Context, subject, comment string) (bool, error) {
	cs, err := c.Comments(ctx, subject)
	if err != nil {
		return false, err
	}
	for _, x := range cs {
		if x.Editor == c.DID && x.ReplyTo != nil && x.ReplyTo.URI == comment {
			return true, nil
		}
	}
	return false, nil
}

// Tickets lists a repo's tickets (issues and pull requests), newest first
// as bobbin orders them; state ("open", "closed", or "" for all) filters.
func (c *Client) Tickets(ctx context.Context, r Repo, state string) ([]TicketView, error) {
	params := map[string]any{"subject": r.DID}
	if state != "" {
		params["state"] = state
	}
	return pages[TicketView](ctx, c, "org.tangled.repo.listIssues", params)
}

// Ticket reads one ticket from its repo's knot, which has it the moment
// it's written (bobbin's listings can lag).
func (c *Client) Ticket(ctx context.Context, r Repo, uri string) (TicketView, error) {
	u, err := syntax.ParseATURI(uri)
	if err != nil {
		return TicketView{}, err
	}
	var t Ticket
	ref, found, err := c.getRecord(ctx, r, u.Collection().String(), u.RecordKey().String(), &t)
	if err != nil {
		return TicketView{}, err
	}
	if !found {
		return TicketView{}, fmt.Errorf("%s: no such ticket", uri)
	}
	if ref.URI == "" {
		ref.URI = uri
	}
	return TicketView{URI: ref.URI, CID: ref.CID, State: t.State, Value: t}, nil
}

// Comments lists the comments on subject (a ticket's at-uri), oldest first.
func (c *Client) Comments(ctx context.Context, subject string) ([]CommentView, error) {
	return pages[CommentView](ctx, c, "org.tangled.feed.listComments", map[string]any{"subject": subject, "order": "asc"})
}

// LabelDefinitions lists the labels defined in a repo.
func (c *Client) LabelDefinitions(ctx context.Context, r Repo) ([]LabelDefinitionView, error) {
	return pages[LabelDefinitionView](ctx, c, "org.tangled.label.listDefinitions", map[string]any{"subject": r.DID})
}

// pages reads every page of a bobbin listing.
func pages[T any](ctx context.Context, c *Client, method string, params map[string]any) ([]T, error) {
	var out []T
	cursor := ""
	for {
		var page struct {
			Items  []T    `json:"items"`
			Cursor string `json:"cursor"`
		}
		p := map[string]any{"limit": 100}
		for k, v := range params {
			p[k] = v
		}
		if cursor != "" {
			p["cursor"] = cursor
		}
		if err := c.get(ctx, method, p, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Cursor == "" || page.Cursor == cursor || len(page.Items) == 0 {
			return out, nil
		}
		cursor = page.Cursor
	}
}

// get reads from bobbin.
func (c *Client) get(ctx context.Context, method string, params map[string]any, out any) error {
	return c.call("bobbin", method, false, func() error {
		return c.bobbin.Get(ctx, syntax.NSID(method), params, out)
	})
}

// ErrNotSignedIn means a write was asked of a client with no account.
var ErrNotSignedIn = errors.New("not signed in to Tangled (orange account login)")

// Comment writes a comment on subject (a ticket), optionally in reply to
// another comment, and returns a reference to it. The knot wants the
// subject's current version; if subject names an older one (the ticket
// was edited since it was read, say by a label change), Comment reads the
// current one and tries again.
func (c *Client) Comment(ctx context.Context, r Repo, subject StrongRef, replyTo *StrongRef, text string) (StrongRef, error) {
	ref, err := c.comment(ctx, r, subject, replyTo, text)
	var ae *atclient.APIError
	if err == nil || !errors.As(err, &ae) || !strings.Contains(ae.Message, "now has version") {
		return ref, err
	}
	u, perr := syntax.ParseATURI(subject.URI)
	if perr != nil {
		return ref, err
	}
	var cur map[string]any
	now, found, gerr := c.getRecord(ctx, r, u.Collection().String(), u.RecordKey().String(), &cur)
	if gerr != nil || !found || now.CID == "" {
		return ref, err
	}
	subject.CID = now.CID
	return c.comment(ctx, r, subject, replyTo, text)
}

func (c *Client) comment(ctx context.Context, r Repo, subject StrongRef, replyTo *StrongRef, text string) (StrongRef, error) {
	rec := comment{
		Type:      NSIDComment,
		Subject:   StrongRef{Type: NSIDStrongRef, URI: subject.URI, CID: subject.CID},
		Body:      Markdown{Type: NSIDMarkdown, Text: text},
		CreatedAt: now(),
	}
	if replyTo != nil {
		rec.ReplyTo = &StrongRef{Type: NSIDStrongRef, URI: replyTo.URI, CID: replyTo.CID}
	}
	return c.create(ctx, r, NSIDComment, "", rec)
}

// CreateIssue opens an issue (title and markdown body), assigned to
// assignees (DIDs), and returns a reference to it; its number is
// Number(ref.URI).
func (c *Client) CreateIssue(ctx context.Context, r Repo, title, body string, assignees []string) (StrongRef, error) {
	rec := map[string]any{
		"$type":     NSIDTicket,
		"title":     Markdown{Type: NSIDInline, Text: title},
		"body":      Markdown{Type: NSIDMarkdown, Text: body},
		"state":     "open",
		"createdAt": now(),
	}
	if len(assignees) > 0 {
		rec["assignees"] = assignees
	}
	return c.create(ctx, r, NSIDTicket, "", rec)
}

// CreatePull opens a pull request in r: a ticket targeting the branch
// target. Its changes are added with SubmitPatch.
func (c *Client) CreatePull(ctx context.Context, r Repo, title, body, target string) (StrongRef, error) {
	rec := map[string]any{
		"$type":        NSIDTicket,
		"title":        Markdown{Type: NSIDInline, Text: title},
		"body":         Markdown{Type: NSIDMarkdown, Text: body},
		"state":        "open",
		"targetBranch": target,
		"createdAt":    now(),
	}
	return c.create(ctx, r, NSIDTicket, "", rec)
}

// SubmitPatch adds a round to the pull request pull (its at-uri): the
// commits base..head of branch in r, which the knot fetches.
func (c *Client) SubmitPatch(ctx context.Context, r Repo, pull, base, head, branch string) (StrongRef, error) {
	u, err := syntax.ParseATURI(pull)
	if err != nil {
		return StrongRef{}, err
	}
	return c.write(ctx, r, "org.tangled.review.submitPatch", map[string]any{
		"repo": r.DID,
		"patch": map[string]any{
			"ticket":       u.RecordKey().String(),
			"base":         map[string]any{"$type": "org.tangled.git.oid", "oid": base},
			"head":         map[string]any{"$type": "org.tangled.git.oid", "oid": head},
			"sourceRepo":   r.DID,
			"sourceBranch": branch,
		},
	})
}

// Patch is one round of a pull request.
type Patch struct {
	URI       string
	CreatedAt string
	Ticket    string // the pull request's record key
	Base      string
	Head      string
	Branch    string
}

// Patches lists the rounds of the pull request pull (its at-uri), read
// from the repo's knot, in order (the first round first).
func (c *Client) Patches(ctx context.Context, r Repo, pull string) ([]Patch, error) {
	u, err := syntax.ParseATURI(pull)
	if err != nil {
		return nil, err
	}
	rkey := u.RecordKey().String()
	type oid struct {
		OID string `json:"oid"`
	}
	var out []Patch
	cursor := ""
	for {
		var page struct {
			Cursor  string `json:"cursor"`
			Records []struct {
				URI   string `json:"uri"`
				Value struct {
					CreatedAt string `json:"createdAt"`
					Ticket    string `json:"ticket"`
					Base      oid    `json:"base"`
					Head      oid    `json:"head"`
					Source    struct {
						Branch string `json:"branch"`
					} `json:"source"`
				} `json:"value"`
			} `json:"records"`
		}
		params := map[string]any{"repo": r.DID, "collection": "org.tangled.review.patch", "limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		err := c.call("knot", "com.atproto.repo.listRecords (patches)", false, func() error {
			return c.knot(r, "").Get(ctx, "com.atproto.repo.listRecords", params, &page)
		})
		if err != nil {
			return nil, err
		}
		for _, rec := range page.Records {
			if rec.Value.Ticket == rkey {
				out = append(out, Patch{URI: rec.URI, CreatedAt: rec.Value.CreatedAt, Ticket: rkey, Base: rec.Value.Base.OID, Head: rec.Value.Head.OID, Branch: rec.Value.Source.Branch})
			}
		}
		if page.Cursor == "" || page.Cursor == cursor || len(page.Records) == 0 {
			sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
			return out, nil
		}
		cursor = page.Cursor
	}
}

// Pulls lists a repo's pull requests (state "" for all), oldest first.
func (c *Client) Pulls(ctx context.Context, r Repo, state string) ([]TicketView, error) {
	params := map[string]any{"subject": r.DID}
	if state != "" {
		params["status"] = state
	}
	return pages[TicketView](ctx, c, "org.tangled.repo.listPulls", params)
}

// DefineLabel defines the label key in a repo, named name (e.g. key
// "orange-plan", name "orange:plan"). It is keyed by key: if it's already
// defined as asked, nothing is written; if it's defined differently, it's
// updated. (Knots take putRecord only as an update of a known version, so
// a new label is created, and a changed one swapped on the CID read.)
func (c *Client) DefineLabel(ctx context.Context, r Repo, key, name, color string) (StrongRef, error) {
	var cur LabelDefinition
	ref, found, err := c.getRecord(ctx, r, NSIDLabelDefinition, key, &cur)
	if err != nil {
		return StrongRef{}, err
	}
	// Knots store colors uppercased (#2563EB), so compare without case.
	if found && cur.Name == name && strings.EqualFold(cur.Color, color) {
		return ref, nil
	}
	rec := LabelDefinition{Type: NSIDLabelDefinition, Name: name, Color: color, CreatedAt: now()}
	if !found {
		return c.create(ctx, r, NSIDLabelDefinition, key, rec)
	}
	if cur.CreatedAt != "" {
		rec.CreatedAt = cur.CreatedAt
	}
	return c.put(ctx, r, NSIDLabelDefinition, key, rec, ref.CID)
}

// getRecord reads a record from the repo's knot into out; found is false
// if there is no such record.
func (c *Client) getRecord(ctx context.Context, r Repo, collection, rkey string, out any) (StrongRef, bool, error) {
	var resp struct {
		URI   string          `json:"uri"`
		CID   string          `json:"cid"`
		Value json.RawMessage `json:"value"`
	}
	err := c.call("knot", "com.atproto.repo.getRecord ("+collection+")", false, func() error {
		return c.knot(r, "").Get(ctx, "com.atproto.repo.getRecord", map[string]any{
			"repo": r.DID, "collection": collection, "rkey": rkey,
		}, &resp)
	})
	var ae *atclient.APIError
	if errors.As(err, &ae) && (ae.Name == "RecordNotFound" || ae.StatusCode == http.StatusNotFound) {
		return StrongRef{}, false, nil
	}
	if err != nil {
		return StrongRef{}, false, err
	}
	if len(resp.Value) == 0 || string(resp.Value) == "null" {
		return StrongRef{}, false, nil
	}
	return StrongRef{URI: resp.URI, CID: resp.CID}, true, json.Unmarshal(resp.Value, out)
}

// SetLabels changes a ticket's labels: it keeps those keep says to, and
// adds add (without duplicates). Labels keep doesn't know (people's own)
// should be kept by it; see UpdateTicket for how a concurrent change is
// handled.
func (c *Client) SetLabels(ctx context.Context, r Repo, ticketURI string, keep func(key string) bool, add []string) (StrongRef, error) {
	return c.UpdateTicket(ctx, r, ticketURI, func(t map[string]json.RawMessage) error {
		var labels []LabelToken
		if raw, ok := t["tangledLabels"]; ok {
			if err := json.Unmarshal(raw, &labels); err != nil {
				return fmt.Errorf("ticket labels: %w", err)
			}
		}
		var out []LabelToken
		have := map[string]bool{}
		for _, l := range labels {
			if keep(l.Key) && !have[l.Key] {
				out = append(out, l)
				have[l.Key] = true
			}
		}
		for _, k := range add {
			if !have[k] {
				out = append(out, LabelToken{Type: NSIDLabelToken, Key: k})
				have[k] = true
			}
		}
		if len(out) == 0 {
			delete(t, "tangledLabels")
			return nil
		}
		data, err := json.Marshal(out)
		t["tangledLabels"] = data
		return err
	})
}

// SetTicketState sets a ticket's state (open, closed or completed).
func (c *Client) SetTicketState(ctx context.Context, r Repo, ticketURI, state string) (StrongRef, error) {
	return c.UpdateTicket(ctx, r, ticketURI, func(t map[string]json.RawMessage) error {
		data, err := json.Marshal(state)
		t["state"] = data
		return err
	})
}

// UpdateTicket reads a ticket from the knot, lets change edit its fields
// (every field, including ones orange doesn't know, is written back as
// read), and writes it back only if it is still the version read
// (swapRecord). If someone changed it meanwhile, it reads it again and
// retries, so their change is never overwritten.
func (c *Client) UpdateTicket(ctx context.Context, r Repo, ticketURI string, change func(map[string]json.RawMessage) error) (StrongRef, error) {
	uri, err := syntax.ParseATURI(ticketURI)
	if err != nil {
		return StrongRef{}, err
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		var cur struct {
			CID   string                     `json:"cid"`
			Value map[string]json.RawMessage `json:"value"`
		}
		err := c.call("knot", "com.atproto.repo.getRecord", false, func() error {
			return c.knot(r, "").Get(ctx, "com.atproto.repo.getRecord", map[string]any{
				"repo": r.DID, "collection": uri.Collection().String(), "rkey": uri.RecordKey().String(),
			}, &cur)
		})
		if err != nil {
			return StrongRef{}, err
		}
		if cur.Value == nil {
			return StrongRef{}, fmt.Errorf("%s: no record", ticketURI)
		}
		if err := change(cur.Value); err != nil {
			return StrongRef{}, err
		}
		ref, err := c.put(ctx, r, uri.Collection().String(), uri.RecordKey().String(), cur.Value, cur.CID)
		if err == nil {
			return ref, nil
		}
		var ae *atclient.APIError
		if errors.As(err, &ae) && ae.Name == "InvalidSwap" {
			lastErr = err
			continue // changed since we read it: read it again
		}
		return StrongRef{}, err
	}
	return StrongRef{}, fmt.Errorf("%s kept changing while orange updated it: %w", ticketURI, lastErr)
}

// create writes a new record (rkey "" lets the knot pick it) and attests
// it.
func (c *Client) create(ctx context.Context, r Repo, collection, rkey string, rec any) (StrongRef, error) {
	body := map[string]any{"repo": r.DID, "collection": collection, "record": rec}
	if rkey != "" {
		body["rkey"] = rkey
	}
	return c.write(ctx, r, "com.atproto.repo.createRecord", body)
}

// put writes (creates or replaces) a record and attests it; swapCID, if
// set, makes the write fail unless the record is still at that version.
func (c *Client) put(ctx context.Context, r Repo, collection, rkey string, rec any, swapCID string) (StrongRef, error) {
	body := map[string]any{"repo": r.DID, "collection": collection, "rkey": rkey, "record": rec}
	if swapCID != "" {
		body["swapRecord"] = swapCID
	}
	return c.write(ctx, r, "com.atproto.repo.putRecord", body)
}

// SetDefaultBranch makes branch the repo's default branch (the account
// must be its owner or a collaborator).
func (c *Client) SetDefaultBranch(ctx context.Context, r Repo, branch string) error {
	return c.procedure(ctx, r, "org.tangled.git.setDefaultBranch", map[string]any{"repo": r.DID, "branch": branch}, nil)
}

// serviceToken gets a short-lived token from the account's PDS for
// calling method on the repo's knot.
func (c *Client) serviceToken(ctx context.Context, r Repo, method string) (string, error) {
	if c.pds == nil {
		return "", ErrNotSignedIn
	}
	var tok struct {
		Token string `json:"token"`
	}
	err := c.call("pds", "com.atproto.server.getServiceAuth", true, func() error {
		return c.pds.Get(ctx, "com.atproto.server.getServiceAuth", map[string]any{
			"aud": r.DID, "lxm": method, "exp": time.Now().Add(60 * time.Second).Unix(),
		}, &tok)
	})
	return tok.Token, err
}

// procedure calls a procedure (not a record write) on the repo's knot as
// the account.
func (c *Client) procedure(ctx context.Context, r Repo, method string, body, out any) error {
	tok, err := c.serviceToken(ctx, r, method)
	if err != nil {
		return err
	}
	return c.call("knot", method, true, func() error {
		return c.knot(r, tok).Post(ctx, syntax.NSID(method), body, out)
	})
}

// write calls method on the repo's knot as the account, and attests what
// it wrote.
func (c *Client) write(ctx context.Context, r Repo, method string, body map[string]any) (StrongRef, error) {
	tok, err := c.serviceToken(ctx, r, method)
	if err != nil {
		return StrongRef{}, err
	}
	var written map[string]any
	what := method
	if col, ok := body["collection"]; ok {
		what += " (" + fmt.Sprint(col) + ")"
	}
	err = c.call("knot", what, true, func() error {
		return c.knot(r, tok).Post(ctx, syntax.NSID(method), body, &written)
	})
	if err != nil {
		return StrongRef{}, err
	}
	ref := StrongRef{URI: str(written["uri"]), CID: str(written["cid"])}
	if ref.URI == "" || ref.CID == "" {
		return ref, fmt.Errorf("the knot answered %s without a uri and cid: %v", method, written)
	}
	if err := c.attest(ctx, r, ref, str(written["x-tngl-change"])); err != nil {
		// The record exists; say so rather than fail the write.
		c.logf("tangled: %s was written, but attesting it failed: %v", ref.URI, err)
	}
	return ref, nil
}

// attest claims a record written on a knot, on the account's PDS. Knots
// that don't return the change ID get it looked up in the record's
// versions.
func (c *Client) attest(ctx context.Context, r Repo, ref StrongRef, change string) error {
	if change == "" {
		change = c.lookupChange(ctx, r, ref)
	}
	rec := attestation{Type: NSIDAttestation, Subject: StrongRef{URI: ref.URI, CID: ref.CID}, Change: change, CreatedAt: now()}
	return c.call("pds", "com.atproto.repo.createRecord ("+NSIDAttestation+")", true, func() error {
		return c.pds.Post(ctx, "com.atproto.repo.createRecord", map[string]any{
			"repo": c.DID, "collection": NSIDAttestation, "record": rec,
		}, nil)
	})
}

func (c *Client) lookupChange(ctx context.Context, r Repo, ref StrongRef) string {
	var out struct {
		Versions []struct {
			CID      string `json:"cid"`
			ChangeID string `json:"changeId"`
		} `json:"versions"`
	}
	err := c.call("knot", "org.tangled.repo.listRecordVersions", false, func() error {
		return c.knot(r, "").Get(ctx, "org.tangled.repo.listRecordVersions", map[string]any{"uri": ref.URI, "limit": 500}, &out)
	})
	if err != nil {
		return ""
	}
	change := ""
	for _, v := range out.Versions { // the last match wins
		if v.CID == ref.CID {
			change = v.ChangeID
		}
	}
	return change
}

// knot is a client for the repo's knot, sending token (if any) as a
// bearer token.
func (c *Client) knot(r Repo, token string) *atclient.APIClient {
	k := atclient.NewAPIClient(r.Knot)
	k.Headers.Set("User-Agent", userAgent)
	if token != "" {
		k.Auth = bearer(token)
	}
	return k
}

// bearer is an atclient.AuthMethod that sends a fixed bearer token.
type bearer string

func (b bearer) DoWithAuth(hc *http.Client, req *http.Request, _ syntax.NSID) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+string(b))
	return hc.Do(req)
}

// call runs one call to a service, logging it (writes always; reads when
// Verbose) and naming the service and method in its error.
func (c *Client) call(service, method string, write bool, f func() error) error {
	start := time.Now()
	err := f()
	d := time.Since(start).Round(time.Millisecond)
	if err != nil {
		c.logf("tangled: %s %s: %v (%s)", service, method, err, d)
		return fmt.Errorf("%s %s: %w", service, method, err)
	}
	if write || c.Verbose {
		c.logf("tangled: %s %s: ok (%s)", service, method, d)
	}
	return nil
}

func (c *Client) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
	}
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

func str(v any) string {
	s, _ := v.(string)
	return s
}
