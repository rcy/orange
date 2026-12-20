package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
	"github.com/bluesky-social/indigo/atproto/syntax"
)

const (
	bobbinHost = "https://api.tangled.org"
	userAgent  = "orange-tangledbot-spike"
)

// Client talks to the three services a Tangled bot needs: the bot's own PDS
// (session, service tokens, attestations), bobbin (Tangled's index, for
// reads) and the repo's knot (where tickets and comments are written).
type Client struct {
	pds    *atclient.APIClient
	bobbin *atclient.APIClient
	dir    identity.Directory

	BotDID  string
	RepoDID string
	Knot    string // https origin of the repo's knot
}

// Login opens a password session for the bot on its PDS.
func Login(ctx context.Context, handle, password string) (*Client, error) {
	dir := identity.DefaultDirectory()
	id, err := syntax.ParseAtIdentifier(handle)
	if err != nil {
		return nil, fmt.Errorf("bot handle %q: %w", handle, err)
	}
	var pds *atclient.APIClient
	err = logCall("pds", "com.atproto.server.createSession", func() error {
		var err error
		pds, err = atclient.LoginWithPassword(ctx, dir, id, password, "", nil)
		return err
	})
	if err != nil {
		return nil, err
	}
	pds.Headers.Set("User-Agent", userAgent)
	bobbin := atclient.NewAPIClient(bobbinHost)
	bobbin.Headers.Set("User-Agent", userAgent)
	return &Client{pds: pds, bobbin: bobbin, dir: dir, BotDID: pds.AccountDID.String()}, nil
}

// ResolveDID turns a handle or DID into a DID.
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

// UseRepo resolves "owner/name" (owner a handle or DID) to the repo's own
// DID and knot, via bobbin.
func (c *Client) UseRepo(ctx context.Context, repo string) error {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return fmt.Errorf("repo %q: want owner/name", repo)
	}
	ownerDID, err := c.ResolveDID(ctx, owner)
	if err != nil {
		return err
	}
	var view struct {
		URI  string `json:"uri"`
		Knot string `json:"knot"`
	}
	err = logCall("bobbin", "org.tangled.temp.repo.getRepoByName", func() error {
		return c.bobbin.Get(ctx, "org.tangled.temp.repo.getRepoByName",
			map[string]any{"owner": ownerDID, "name": name}, &view)
	})
	if err != nil {
		return err
	}
	uri, err := syntax.ParseATURI(view.URI)
	if err != nil {
		return fmt.Errorf("repo manifest uri %q: %w", view.URI, err)
	}
	if view.Knot == "" {
		return fmt.Errorf("bobbin knows %s but no knot for it", view.URI)
	}
	c.RepoDID = uri.Authority().String()
	c.Knot = view.Knot
	if !strings.Contains(c.Knot, "://") {
		c.Knot = "https://" + c.Knot
	}
	return nil
}

// AssignedTickets lists the repo's open tickets assigned to the bot.
func (c *Client) AssignedTickets(ctx context.Context) ([]IssueView, error) {
	var out []IssueView
	cursor := ""
	for {
		var page struct {
			Items  []IssueView `json:"items"`
			Cursor string      `json:"cursor"`
		}
		params := map[string]any{"subject": c.RepoDID, "state": "open", "limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		err := logCall("bobbin", "org.tangled.repo.listIssues", func() error {
			return c.bobbin.Get(ctx, "org.tangled.repo.listIssues", params, &page)
		})
		if err != nil {
			return nil, err
		}
		for _, it := range page.Items {
			if it.Value.assignedTo(c.BotDID) {
				out = append(out, it)
			}
		}
		if page.Cursor == "" || page.Cursor == cursor || len(page.Items) == 0 {
			return out, nil
		}
		cursor = page.Cursor
	}
}

// Comments lists a ticket's comments, oldest first.
func (c *Client) Comments(ctx context.Context, ticketURI string) ([]CommentView, error) {
	var out []CommentView
	cursor := ""
	for {
		var page struct {
			Items  []CommentView `json:"items"`
			Cursor string        `json:"cursor"`
		}
		params := map[string]any{"subject": ticketURI, "order": "asc", "limit": 100}
		if cursor != "" {
			params["cursor"] = cursor
		}
		err := logCall("bobbin", "org.tangled.feed.listComments", func() error {
			return c.bobbin.Get(ctx, "org.tangled.feed.listComments", params, &page)
		})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if page.Cursor == "" || page.Cursor == cursor || len(page.Items) == 0 {
			return out, nil
		}
		cursor = page.Cursor
	}
}

// PostComment writes a comment on ticket (optionally replying to another
// comment) the way sdk-ts does: a service token from the bot's PDS for the
// repo DID, createRecord on the knot, then an attestation on the PDS.
func (c *Client) PostComment(ctx context.Context, ticket StrongRef, replyTo *StrongRef, text string) (StrongRef, error) {
	rec := Comment{
		Type:      nsidComment,
		Subject:   StrongRef{Type: nsidStrongRef, URI: ticket.URI, CID: ticket.CID},
		Body:      Markdown{Type: nsidMarkdown, Text: text},
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	if replyTo != nil {
		rec.ReplyTo = &StrongRef{Type: nsidStrongRef, URI: replyTo.URI, CID: replyTo.CID}
	}
	var written map[string]any
	err := c.knotPost(ctx, "com.atproto.repo.createRecord", map[string]any{
		"repo":       c.RepoDID,
		"collection": nsidComment,
		"record":     rec,
	}, &written)
	if err != nil {
		return StrongRef{}, err
	}
	ref := StrongRef{URI: str(written["uri"]), CID: str(written["cid"])}
	if ref.URI == "" || ref.CID == "" {
		return ref, fmt.Errorf("knot answered the write without a uri and cid: %v", written)
	}
	if err := c.attest(ctx, ref, str(written["x-tngl-change"])); err != nil {
		// The comment exists; say so rather than fail it.
		log.Printf("WARN %s landed on the knot but the attestation failed: %v", ref.URI, err)
	}
	return ref, nil
}

// attest claims a knot-side record on the bot's PDS. Older knots don't
// return the change id; look it up in the record's versions then.
func (c *Client) attest(ctx context.Context, ref StrongRef, change string) error {
	if change == "" {
		change = c.lookupChange(ctx, ref)
	}
	rec := Attestation{
		Type:      nsidAttestation,
		Subject:   StrongRef{URI: ref.URI, CID: ref.CID},
		Change:    change,
		CreatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	return logCall("pds", "com.atproto.repo.createRecord ("+nsidAttestation+")", func() error {
		return c.pds.Post(ctx, "com.atproto.repo.createRecord", map[string]any{
			"repo":       c.BotDID,
			"collection": nsidAttestation,
			"record":     rec,
		}, nil)
	})
}

func (c *Client) lookupChange(ctx context.Context, ref StrongRef) string {
	var out struct {
		Versions []struct {
			CID      string `json:"cid"`
			ChangeID string `json:"changeId"`
		} `json:"versions"`
	}
	knot := c.knotClient("")
	err := logCall("knot", "org.tangled.repo.listRecordVersions", func() error {
		return knot.Get(ctx, "org.tangled.repo.listRecordVersions",
			map[string]any{"uri": ref.URI, "limit": 500}, &out)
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

// knotPost calls a procedure on the repo's knot with a fresh, 60-second
// service token minted by the bot's PDS (aud = repo DID, lxm = the method).
func (c *Client) knotPost(ctx context.Context, lxm string, body, out any) error {
	var tok struct {
		Token string `json:"token"`
	}
	err := logCall("pds", "com.atproto.server.getServiceAuth (aud="+c.RepoDID+" lxm="+lxm+")", func() error {
		return c.pds.Get(ctx, "com.atproto.server.getServiceAuth", map[string]any{
			"aud": c.RepoDID,
			"lxm": lxm,
			"exp": time.Now().Add(60 * time.Second).Unix(),
		}, &tok)
	})
	if err != nil {
		return err
	}
	knot := c.knotClient(tok.Token)
	return logCall("knot", lxm, func() error {
		return knot.Post(ctx, syntax.NSID(lxm), body, out)
	})
}

func (c *Client) knotClient(token string) *atclient.APIClient {
	k := atclient.NewAPIClient(c.Knot)
	k.Headers.Set("User-Agent", userAgent)
	if token != "" {
		k.Auth = bearer(token)
	}
	return k
}

// bearer is an atclient.AuthMethod that sends a fixed bearer token.
type bearer string

func (b bearer) DoWithAuth(c *http.Client, req *http.Request, _ syntax.NSID) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer "+string(b))
	return c.Do(req)
}

// logCall runs one XRPC call and logs its service, method, outcome and
// duration: the log is the spike's main finding.
func logCall(service, method string, f func() error) error {
	start := time.Now()
	err := f()
	d := time.Since(start).Round(time.Millisecond)
	if err != nil {
		log.Printf("xrpc %-6s %s: ERROR %v (%s)", service, method, err, d)
		return fmt.Errorf("%s %s: %w", service, method, err)
	}
	if verbose || service != "bobbin" {
		log.Printf("xrpc %-6s %s: ok (%s)", service, method, d)
	}
	return nil
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
