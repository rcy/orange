package main

import (
	"encoding/json"
	"strings"
)

// Hand-written shapes for the few Tangled records and views the bot uses,
// taken from the lexicons in tangled.org/core (lexicons/org/tangled/...).
// tangled.org/core has generated Go types, but importing it pulls in the
// whole server and a forked indigo.

const (
	nsidComment     = "org.tangled.feed.comment"
	nsidAttestation = "org.tangled.graph.attestation"
	nsidMarkdown    = "org.tangled.markup.markdown"
	nsidStrongRef   = "com.atproto.repo.strongRef"
)

// StrongRef points at one version of a record.
type StrongRef struct {
	Type string `json:"$type,omitempty"`
	URI  string `json:"uri"`
	CID  string `json:"cid"`
}

// Markdown is org.tangled.markup.markdown (mentions etc. are ignored).
type Markdown struct {
	Type string `json:"$type,omitempty"`
	Text string `json:"text"`
}

// Comment is an org.tangled.feed.comment record, as written.
type Comment struct {
	Type      string     `json:"$type"`
	Subject   StrongRef  `json:"subject"`
	ReplyTo   *StrongRef `json:"replyTo,omitempty"`
	Body      Markdown   `json:"body"`
	CreatedAt string     `json:"createdAt"`
}

// Attestation is the org.tangled.graph.attestation record the author
// writes on their own PDS to claim a knot-side record.
type Attestation struct {
	Type      string    `json:"$type"`
	Subject   StrongRef `json:"subject"`
	Change    string    `json:"change,omitempty"`
	CreatedAt string    `json:"createdAt"`
}

// Ticket is the part of an org.tangled.track.ticket record the bot reads.
type Ticket struct {
	Title     json.RawMessage `json:"title"`
	State     string          `json:"state"`
	Assignees []string        `json:"assignees"`
}

// IssueView is one item of bobbin's org.tangled.repo.listIssues.
type IssueView struct {
	URI   string `json:"uri"`
	CID   string `json:"cid"`
	State string `json:"state"`
	Value Ticket `json:"value"`
}

// CommentView is org.tangled.feed.defs#commentView. Editor is the DID that
// wrote this version: a knot-hosted comment's URI names the repo, not the
// writer.
type CommentView struct {
	URI       string     `json:"uri"`
	CID       string     `json:"cid"`
	Subject   StrongRef  `json:"subject"`
	Body      Markdown   `json:"body"`
	Editor    string     `json:"editor"`
	CreatedAt string     `json:"createdAt"`
	ReplyTo   *StrongRef `json:"replyTo"`
}

// assignedTo reports whether did is among the ticket's assignees.
func (t Ticket) assignedTo(did string) bool {
	for _, a := range t.Assignees {
		if a == did {
			return true
		}
	}
	return false
}

// title returns the ticket title's text; it's a markdown#inline union, but
// tolerate a bare string too.
func (t Ticket) title() string {
	var m Markdown
	if json.Unmarshal(t.Title, &m) == nil && m.Text != "" {
		return m.Text
	}
	var s string
	if json.Unmarshal(t.Title, &s) == nil {
		return s
	}
	return ""
}

// rkey returns the last path segment of an at-uri (a ticket's number).
func rkey(uri string) string {
	return uri[strings.LastIndex(uri, "/")+1:]
}
