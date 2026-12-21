package tangled

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Hand-written shapes for the Tangled records and views orange uses, from
// the lexicons in tangled.org/core (lexicons/org/tangled/...) and records
// read from live repos. tangled.org/core has generated Go types, but
// importing them pulls in its whole server and a forked indigo.

// NSIDs of the records orange reads and writes.
const (
	NSIDTicket          = "org.tangled.track.ticket" // an issue, or a pull request if targetBranch is set
	NSIDComment         = "org.tangled.feed.comment"
	NSIDLabelDefinition = "org.tangled.label.definition"
	NSIDLabelToken      = "org.tangled.label.defs#labelToken"
	NSIDAttestation     = "org.tangled.graph.attestation"
	NSIDMarkdown        = "org.tangled.markup.markdown"
	NSIDInline          = "org.tangled.markup.markdown#inline"
	NSIDStrongRef       = "com.atproto.repo.strongRef"
)

// StrongRef points at one version of a record.
type StrongRef struct {
	Type string `json:"$type,omitempty"`
	URI  string `json:"uri"`
	CID  string `json:"cid"`
}

// Markdown is org.tangled.markup.markdown (or its #inline variant, for
// titles); mentions and the like are ignored.
type Markdown struct {
	Type string `json:"$type,omitempty"`
	Text string `json:"text"`
}

// Text returns the text of a markdown field, tolerating a bare string.
func Text(raw json.RawMessage) string {
	var m Markdown
	if json.Unmarshal(raw, &m) == nil && m.Text != "" {
		return m.Text
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// LabelToken is a label applied to a ticket.
type LabelToken struct {
	Type string `json:"$type,omitempty"`
	Key  string `json:"key"`
}

// Ticket is an org.tangled.track.ticket record as orange reads it.
type Ticket struct {
	Title        json.RawMessage `json:"title"`
	Body         json.RawMessage `json:"body,omitempty"`
	State        string          `json:"state"`
	Assignees    []string        `json:"assignees,omitempty"`
	Labels       []LabelToken    `json:"tangledLabels,omitempty"`
	TargetBranch string          `json:"targetBranch,omitempty"` // set on pull requests
	CreatedAt    string          `json:"createdAt"`
}

// AssignedTo reports whether did is among the ticket's assignees.
func (t Ticket) AssignedTo(did string) bool {
	for _, a := range t.Assignees {
		if a == did {
			return true
		}
	}
	return false
}

// IsPull reports whether the ticket is a pull request.
func (t Ticket) IsPull() bool { return t.TargetBranch != "" }

// TicketView is one ticket as bobbin lists it.
type TicketView struct {
	URI          string `json:"uri"`
	CID          string `json:"cid"`
	Author       string `json:"author"` // the DID that opened it
	State        string `json:"state"`  // open, closed or completed (derived)
	CommentCount int    `json:"commentCount"`
	Value        Ticket `json:"value"`
}

// Number is the ticket's number in its repo (its record key).
func (v TicketView) Number() int { return Number(v.URI) }

// Ref is a strong reference to this version of the ticket.
func (v TicketView) Ref() StrongRef { return StrongRef{URI: v.URI, CID: v.CID} }

// Number is the number at the end of a ticket's at-uri, or 0.
func Number(uri string) int {
	n, err := strconv.Atoi(uri[strings.LastIndex(uri, "/")+1:])
	if err != nil {
		return 0
	}
	return n
}

// CommentView is a comment as bobbin lists it. Editor is the DID that
// wrote it: a knot-hosted comment's URI names the repo, not the writer.
type CommentView struct {
	URI       string     `json:"uri"`
	CID       string     `json:"cid"`
	Subject   StrongRef  `json:"subject"`
	ReplyTo   *StrongRef `json:"replyTo,omitempty"`
	Body      Markdown   `json:"body"`
	Editor    string     `json:"editor"`
	CreatedAt string     `json:"createdAt"`
}

// LabelDefinition is an org.tangled.label.definition record (keyed by the
// label's key).
type LabelDefinition struct {
	Type      string `json:"$type,omitempty"`
	Name      string `json:"name"`
	Color     string `json:"color,omitempty"`
	CreatedAt string `json:"createdAt,omitempty"`
}

// LabelDefinitionView is a label definition as bobbin lists it.
type LabelDefinitionView struct {
	URI   string          `json:"uri"`
	CID   string          `json:"cid"`
	Value LabelDefinition `json:"value"`
}

// Key is the label's key (its record key).
func (v LabelDefinitionView) Key() string { return v.URI[strings.LastIndex(v.URI, "/")+1:] }

// comment is an org.tangled.feed.comment record, as written.
type comment struct {
	Type      string     `json:"$type"`
	Subject   StrongRef  `json:"subject"`
	ReplyTo   *StrongRef `json:"replyTo,omitempty"`
	Body      Markdown   `json:"body"`
	CreatedAt string     `json:"createdAt"`
}

// attestation is the org.tangled.graph.attestation record a writer puts on
// its own PDS to claim a record written on a knot.
type attestation struct {
	Type      string    `json:"$type"`
	Subject   StrongRef `json:"subject"`
	Change    string    `json:"change,omitempty"`
	CreatedAt string    `json:"createdAt"`
}
