// Command tangledbot is a throwaway spike: a bot account that echoes the
// owner's comments on Tangled tickets assigned to it. It runs locally and
// acts as the bot through the bot's own PDS session; nothing on Tangled's
// side is self-hosted. See README.md.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"
)

var verbose bool

func main() {
	repo := flag.String("repo", "", "repo as owner/name, owner a handle or DID (required)")
	owner := flag.String("owner", "", "handle or DID whose comments get echoed (default: the repo owner)")
	probe := flag.Bool("probe", false, "post one test comment on an assigned ticket, read it back, and exit")
	interval := flag.Duration("interval", 5*time.Second, "poll interval")
	statePath := flag.String("state", ".tangledbot-state.json", "file recording which comments were seen")
	flag.BoolVar(&verbose, "v", false, "log every bobbin read, not only writes and errors")
	flag.Parse()

	handle, password := os.Getenv("TANGLED_BOT_HANDLE"), os.Getenv("TANGLED_BOT_APP_PASSWORD")
	var missing []string
	if *repo == "" {
		missing = append(missing, "-repo flag")
	}
	if handle == "" {
		missing = append(missing, "TANGLED_BOT_HANDLE env var")
	}
	if password == "" {
		missing = append(missing, "TANGLED_BOT_APP_PASSWORD env var")
	}
	if len(missing) > 0 {
		fmt.Fprintf(os.Stderr, "missing: %s\n\n", strings.Join(missing, ", "))
		fmt.Fprintln(os.Stderr, "usage: TANGLED_BOT_HANDLE=… TANGLED_BOT_APP_PASSWORD=… tangledbot -repo owner/name [-owner you] [-probe]")
		flag.PrintDefaults()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	c, err := Login(ctx, handle, password)
	if err != nil {
		log.Fatal(err)
	}
	if err := c.UseRepo(ctx, *repo); err != nil {
		log.Fatal(err)
	}
	if *owner == "" {
		*owner, _, _ = strings.Cut(*repo, "/")
	}
	ownerDID, err := c.ResolveDID(ctx, *owner)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("bot %s on repo %s (%s, knot %s); echoing comments by %s", c.BotDID, *repo, c.RepoDID, c.Knot, ownerDID)

	if *probe {
		if err := runProbe(ctx, c); err != nil {
			log.Fatal(err)
		}
		return
	}

	st := loadState(*statePath)
	for {
		tick(ctx, c, ownerDID, st)
		select {
		case <-ctx.Done():
			return
		case <-time.After(*interval):
		}
	}
}

// tick echoes every new owner comment on every open ticket assigned to the
// bot. Errors are logged and retried on the next tick.
func tick(ctx context.Context, c *Client, ownerDID string, st *state) {
	tickets, err := c.AssignedTickets(ctx)
	if err != nil {
		return
	}
	for _, t := range tickets {
		comments, err := c.Comments(ctx, t.URI)
		if err != nil {
			continue
		}
		seen, known := st.Tickets[t.URI]
		if !known {
			// First sight: everything already there counts as seen, so a
			// new assignment or a lost state file never replays history.
			seen = map[string]bool{}
			for _, cm := range comments {
				seen[cm.URI] = true
			}
			st.Tickets[t.URI] = seen
			st.save()
			log.Printf("watching #%s %q (%d existing comments skipped)", rkey(t.URI), t.Value.title(), len(comments))
			continue
		}
		for _, cm := range comments {
			if seen[cm.URI] {
				continue
			}
			if cm.Editor != ownerDID {
				// The bot's own echoes land here too, which stops loops.
				seen[cm.URI] = true
				st.save()
				continue
			}
			log.Printf("#%s: new comment %s: %q", rkey(t.URI), cm.URI, cm.Body.Text)
			ref, err := c.PostComment(ctx, StrongRef{URI: t.URI, CID: t.CID},
				&StrongRef{URI: cm.URI, CID: cm.CID}, "echo: "+cm.Body.Text)
			if err != nil {
				continue // retried next tick
			}
			log.Printf("#%s: echoed as %s", rkey(t.URI), ref.URI)
			seen[cm.URI] = true
			st.save()
		}
	}
}

// runProbe is the go/no-go check: one authenticated write, then read it back
// through bobbin.
func runProbe(ctx context.Context, c *Client) error {
	tickets, err := c.AssignedTickets(ctx)
	if err != nil {
		return err
	}
	if len(tickets) == 0 {
		return errors.New("no open ticket in the repo is assigned to the bot (bobbin may lag a few seconds)")
	}
	t := tickets[0]
	log.Printf("probing on #%s %q", rkey(t.URI), t.Value.title())
	ref, err := c.PostComment(ctx, StrongRef{URI: t.URI, CID: t.CID}, nil,
		"tangledbot probe at "+time.Now().Format(time.RFC3339))
	if err != nil {
		return fmt.Errorf("write failed: %w", err)
	}
	log.Printf("knot accepted %s (cid %s); waiting for bobbin to index it", ref.URI, ref.CID)
	for i := 0; i < 15; i++ {
		comments, err := c.Comments(ctx, t.URI)
		if err == nil {
			for _, cm := range comments {
				if cm.URI == ref.URI {
					log.Printf("PROBE OK: read back with editor %s (bot is %s)", cm.Editor, c.BotDID)
					return nil
				}
			}
		}
		time.Sleep(2 * time.Second)
	}
	return fmt.Errorf("wrote %s but bobbin didn't list it within 30s", ref.URI)
}

// state records, per ticket URI, which comment URIs were handled.
type state struct {
	path    string
	Tickets map[string]map[string]bool `json:"tickets"`
}

func loadState(path string) *state {
	st := &state{path: path, Tickets: map[string]map[string]bool{}}
	data, err := os.ReadFile(path)
	if err == nil {
		if err := json.Unmarshal(data, st); err != nil {
			log.Fatalf("state %s: %v", path, err)
		}
	}
	if st.Tickets == nil {
		st.Tickets = map[string]map[string]bool{}
	}
	return st
}

func (st *state) save() {
	data, _ := json.MarshalIndent(st, "", "  ")
	tmp := st.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		log.Printf("WARN save state: %v", err)
		return
	}
	if err := os.Rename(tmp, st.path); err != nil {
		log.Printf("WARN save state: %v", err)
	}
}
