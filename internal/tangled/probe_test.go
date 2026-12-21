package tangled

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// world makes the fake a tiny Tangled that remembers what's written to it
// and lists it back, as bobbin would.
func world(f *fake, knot string) {
	f.on["com.atproto.server.getServiceAuth"] = func(c call) (int, any) { return 200, map[string]any{"token": "t"} }
	tickets := map[string]map[string]any{} // uri -> record
	var order []string
	var comments []map[string]any
	labels := map[string]bool{}
	cids := map[string]int{}
	cid := func(uri string) string { return "cid-" + strconv.Itoa(cids[uri]) }
	f.on["org.tangled.temp.repo.getRepoByName"] = func(c call) (int, any) {
		return 200, map[string]any{"uri": "at://" + repoDID + "/sh.tangled.repo/self", "knot": knot}
	}
	f.on["com.atproto.repo.createRecord"] = func(c call) (int, any) {
		coll := c.Body["collection"].(string)
		rec := c.Body["record"].(map[string]any)
		switch coll {
		case NSIDTicket:
			uri := "at://" + repoDID + "/" + NSIDTicket + "/" + strconv.Itoa(len(order)+1)
			tickets[uri] = rec
			order = append(order, uri)
			cids[uri]++
			return 200, map[string]any{"uri": uri, "cid": cid(uri)}
		case NSIDLabelDefinition:
			rkey := c.Body["rkey"].(string)
			if labels[rkey] {
				return 400, map[string]any{"error": "InvalidRequest", "message": "record exists"}
			}
			labels[rkey] = true
			return 200, map[string]any{"uri": "at://" + repoDID + "/" + coll + "/" + rkey, "cid": "cl"}
		case NSIDComment:
			uri := "at://" + repoDID + "/" + NSIDComment + "/c" + strconv.Itoa(len(comments))
			comments = append(comments, map[string]any{"uri": uri, "cid": "cc", "subject": rec["subject"], "body": rec["body"], "editor": botDID})
			return 200, map[string]any{"uri": uri, "cid": "cc"}
		}
		return 200, map[string]any{"uri": "at://" + botDID + "/att/1", "cid": "ca"}
	}
	f.on["com.atproto.repo.putRecord"] = func(c call) (int, any) {
		coll, rkey := c.Body["collection"].(string), c.Body["rkey"].(string)
		if _, ok := c.Body["swapRecord"].(string); !ok { // as the real knot answers
			return 400, map[string]any{"error": "InvalidRequest", "message": "swapRecord must be the dag-cbor CID of a record version"}
		}
		uri := "at://" + repoDID + "/" + coll + "/" + rkey
		if c.Body["swapRecord"] != cid(uri) {
			return 400, map[string]any{"error": "InvalidSwap"}
		}
		data, _ := json.Marshal(c.Body["record"])
		var rec map[string]any
		json.Unmarshal(data, &rec)
		tickets[uri] = rec
		cids[uri]++
		return 200, map[string]any{"uri": uri, "cid": cid(uri)}
	}
	f.on["com.atproto.repo.getRecord"] = func(c call) (int, any) {
		uri := "at://" + repoDID + "/" + c.Query["collection"] + "/" + c.Query["rkey"]
		if c.Query["collection"] == NSIDLabelDefinition {
			if !labels[c.Query["rkey"]] {
				return 400, map[string]any{"error": "RecordNotFound", "message": "no such record"}
			}
			return 200, map[string]any{"uri": uri, "cid": "cl", "value": map[string]any{"name": "orange:probe", "color": "#f97316"}}
		}
		return 200, map[string]any{"uri": uri, "cid": cid(uri), "value": tickets[uri]}
	}
	f.on["org.tangled.repo.listIssues"] = func(c call) (int, any) {
		var items []any
		for _, uri := range order {
			items = append(items, map[string]any{"uri": uri, "cid": cid(uri), "state": tickets[uri]["state"], "value": tickets[uri]})
		}
		return 200, map[string]any{"items": items}
	}
	f.on["org.tangled.feed.listComments"] = func(c call) (int, any) {
		var items []any
		for _, cm := range comments {
			if cm["subject"].(map[string]any)["uri"] == c.Query["subject"] {
				items = append(items, cm)
			}
		}
		return 200, map[string]any{"items": items}
	}
	f.on["org.tangled.label.listDefinitions"] = func(c call) (int, any) {
		var items []any
		for k := range labels {
			items = append(items, map[string]any{"uri": "at://" + repoDID + "/" + NSIDLabelDefinition + "/" + k, "value": map[string]any{"name": k}})
		}
		return 200, map[string]any{"items": items}
	}
}

func TestProbe(t *testing.T) {
	f, srv := newFake(t)
	world(f, srv.URL)
	c, _ := client(t, srv)
	var seen []string
	steps := Probe(context.Background(), c, "did:plc:owner/test", func(s ProbeStep) { seen = append(seen, s.Name) })
	if len(steps) != 8 || len(seen) != 8 {
		t.Fatalf("%d steps (%v)", len(steps), seen)
	}
	for _, s := range steps {
		if !s.OK {
			t.Errorf("%s: %s", s.Name, s.Detail)
		}
	}
	// It left the issue closed, with no probe label.
	ts, _ := c.Tickets(context.Background(), Repo{DID: repoDID}, "")
	if len(ts) != 1 || ts[0].State != "closed" || len(ts[0].Value.Labels) != 0 || !ts[0].Value.AssignedTo(botDID) {
		t.Errorf("issue after the probe = %+v", ts)
	}
}

// TestProbeStops: the probe stops at the first refused write, and says
// why.
func TestProbeStops(t *testing.T) {
	f, srv := newFake(t)
	world(f, srv.URL)
	f.on["com.atproto.server.getServiceAuth"] = func(c call) (int, any) {
		return 403, map[string]any{"error": "Forbidden", "message": "not allowed"}
	}
	c, _ := client(t, srv)
	steps := Probe(context.Background(), c, "did:plc:owner/test", func(ProbeStep) {})
	last := steps[len(steps)-1]
	if len(steps) != 3 || last.OK || !strings.Contains(last.Detail, "not allowed") {
		t.Errorf("steps = %+v", steps)
	}
}

// TestProbeCleansUp: a failure after the issue is open still closes it.
func TestProbeCleansUp(t *testing.T) {
	f, srv := newFake(t)
	world(f, srv.URL)
	list := f.on["org.tangled.label.listDefinitions"]
	f.on["org.tangled.label.listDefinitions"] = func(c call) (int, any) {
		if len(f.callsTo("org.tangled.label.listDefinitions")) > 1 {
			return 500, map[string]any{"error": "InternalServerError", "message": "index down"}
		}
		return list(c)
	}
	c, _ := client(t, srv)
	steps := Probe(context.Background(), c, "did:plc:owner/test", func(ProbeStep) {})
	last := steps[len(steps)-1]
	if last.Name != "close the issue (after the failure)" || !last.OK {
		t.Errorf("steps = %+v", steps)
	}
	ts, _ := c.Tickets(context.Background(), Repo{DID: repoDID}, "")
	if len(ts) != 1 || ts[0].State != "closed" {
		t.Errorf("issue left %+v", ts)
	}
}
