package main

import (
	"context"
	"os"
	"testing"

	"github.com/bluesky-social/indigo/atproto/atclient"
	"github.com/bluesky-social/indigo/atproto/identity"
)

// TestLiveReads exercises the credential-free half of the bot (repo
// resolution, ticket and comment listing) against Tangled's own core repo.
// It hits the network, so it only runs with TANGLEDBOT_LIVE=1.
func TestLiveReads(t *testing.T) {
	if os.Getenv("TANGLEDBOT_LIVE") == "" {
		t.Skip("set TANGLEDBOT_LIVE=1 to run against tangled.org")
	}
	ctx := context.Background()
	c := &Client{bobbin: atclient.NewAPIClient(bobbinHost), dir: identity.DefaultDirectory()}
	if err := c.UseRepo(ctx, "tangled.org/core"); err != nil {
		t.Fatal(err)
	}
	t.Logf("repo %s on %s", c.RepoDID, c.Knot)
	if c.RepoDID == "" || c.Knot == "" {
		t.Fatal("repo did or knot missing")
	}

	// AssignedTickets needs a bot DID with assignments; read one raw page
	// instead to check that IssueView parses.
	var page struct {
		Items []IssueView `json:"items"`
	}
	if err := c.bobbin.Get(ctx, "org.tangled.repo.listIssues",
		map[string]any{"subject": c.RepoDID, "state": "open", "limit": 20}, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) == 0 {
		t.Fatal("no open tickets on tangled.org/core")
	}
	for _, it := range page.Items {
		comments, err := c.Comments(ctx, it.URI)
		if err != nil {
			t.Fatal(err)
		}
		if len(comments) == 0 {
			continue
		}
		cm := comments[0]
		t.Logf("#%s %q: %d comments; first by %s: %.60q", rkey(it.URI), it.Value.title(), len(comments), cm.Editor, cm.Body.Text)
		if cm.Editor == "" || cm.Subject.URI != it.URI || cm.CID == "" {
			t.Fatalf("comment view incomplete: %+v", cm)
		}
		return
	}
	t.Fatal("no open ticket with comments in the first page")
}
