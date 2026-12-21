// Package api serves the orange service over HTTP with JSON bodies, on a
// unix socket in the service's home. Every client (the orange CLI, and
// later forge adapters and UIs) goes through it.
//
//	GET  /repos                  the registered repos
//	POST /repos                  clone and register one: {"remote", "base"?, "test"?};
//	                             replies {"repo", "clone"}
//	GET  /items?repo=&state=&waiting=1
//	                             items, by repo and number
//	GET  /items/{repo}/{n}       one item (repo may contain slashes)
//	POST /items                  create a draft: {"repo", "title", "body"?, "actor"?};
//	                             on a Tangled repo, it opens an issue for it as orange
//	POST /fire                   move an item by firing a signal: {"repo", "number", "signal",
//	                             "expect_state"?, "note"?, "actor"?}
//	POST /set                    set a field: {"repo", "number"?, "key", "value"}; an
//	                             item's (title, test, base) with a number, else
//	                             the repo's (base, test)
//	POST /prompt                 set a repo's prompt: {"repo", "stage", "text"} (empty
//	                             text: back to the default)
//	GET  /account                the account orange acts as (404 if none)
//	POST /account                give orange its account, with a new SSH key:
//	                             {"handle", "forge"?}; replies with its public key
//	POST /account/login          sign in to it with an app password: {"password"};
//	                             kept for orange to sign in with (0600, never logged)
//	DELETE /account              stop acting as it, and delete its key and password
//	POST /tangled/probe          check orange's reads and writes on a Tangled repo,
//	                             as its account: {"repo"}; writes an issue, a comment
//	                             and a label there (it closes the issue)
//	POST /account/check          can orange push? {"repo"?}: a dry-run push from
//	                             each repo (or repo)
//	GET  /runs/{id}              an agent run's transcript (id, or its first 8+
//	                             characters): service.Transcript
//	GET  /events?since=N&follow=0&output=1
//	                             the event log as server-sent events, after
//	                             sequence number N (or the Last-Event-ID
//	                             header; default: from the start), then
//	                             each new event as it is recorded, unless
//	                             follow=0. Agents' messages (RunOutput) are
//	                             left out unless output=1. Each is "id: <seq>",
//	                             "event: <type>" and "data: <service.Record JSON>".
//
// Errors are {"error": "..."} with a status from the domain error: 404 not
// found, 409 already exists or not in the expected state, 400 invalid, 422
// a signal not valid in the item's state, 403 an actor firing a signal
// that isn't theirs.
//
// The socket is only reachable by the user running the service, and the
// actor a request names is trusted; authentication comes with a network
// listener.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"orange/internal/domain"
	"orange/internal/remote"
	"orange/internal/service"
)

// SocketName is the API socket's name in the service's home.
const SocketName = "orange.sock"

// RegisterRepoRequest is the body of POST /repos. An empty Base is the
// remote's default branch. The service clones the repo before registering
// it, so the request takes as long as the clone.
type RegisterRepoRequest struct {
	Remote string `json:"remote"`
	Base   string `json:"base,omitempty"`
	Test   string `json:"test,omitempty"`
}

// RegisterRepoResponse is the reply to POST /repos: the repo, and the
// clone the service made of it.
type RegisterRepoResponse struct {
	Repo  service.Repo  `json:"repo"`
	Clone service.Clone `json:"clone"`
}

// CreateItemRequest is the body of POST /items.
type CreateItemRequest struct {
	Repo  string        `json:"repo"`
	Title string        `json:"title"`
	Body  string        `json:"body,omitempty"`
	Actor *domain.Actor `json:"actor,omitempty"`
}

// FireRequest is the body of POST /fire.
type FireRequest struct {
	Repo        string          `json:"repo"`
	Number      int             `json:"number"`
	Signal      string          `json:"signal"`
	ExpectState string          `json:"expect_state,omitempty"`
	Note        *domain.Section `json:"note,omitempty"`
	Actor       *domain.Actor   `json:"actor,omitempty"`
}

// SetRequest is the body of POST /set.
type SetRequest struct {
	Repo   string        `json:"repo"`
	Number int           `json:"number,omitempty"`
	Key    string        `json:"key"`
	Value  string        `json:"value"`
	Actor  *domain.Actor `json:"actor,omitempty"`
}

// PromptRequest is the body of POST /prompt.
type PromptRequest struct {
	Repo  string `json:"repo"`
	Stage string `json:"stage"`
	Text  string `json:"text"`
}

// AccountRequest is the body of POST /account.
type AccountRequest struct {
	Handle string `json:"handle"`
	Forge  string `json:"forge,omitempty"`
}

// LoginRequest is the body of POST /account/login.
type LoginRequest struct {
	Password string `json:"password"`
}

// AccountCheckRequest is the body of POST /account/check.
type AccountCheckRequest struct {
	Repo string `json:"repo,omitempty"`
}

// Error is the body of every error response.
type Error struct {
	Error string `json:"error"`
}

// Handler serves svc's API. Event streams end when stop is closed, so a
// server can shut down while clients are following the log.
func Handler(svc *service.Service, stop <-chan struct{}) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		streamEvents(w, r, svc, stop)
	})
	mux.HandleFunc("GET /account", func(w http.ResponseWriter, r *http.Request) {
		a, ok := svc.Account()
		if !ok {
			fail(w, fmt.Errorf("orange has no account (orange account add <handle>): %w", domain.ErrNotFound))
			return
		}
		reply(w, http.StatusOK, a)
	})
	mux.HandleFunc("POST /account", func(w http.ResponseWriter, r *http.Request) {
		var req AccountRequest
		if !decode(w, r, &req) {
			return
		}
		a, err := svc.AddAccount(req.Handle, req.Forge)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusCreated, a)
	})
	mux.HandleFunc("POST /account/login", func(w http.ResponseWriter, r *http.Request) {
		var req LoginRequest
		if !decode(w, r, &req) {
			return
		}
		a, err := svc.AccountLogin(r.Context(), req.Password)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, a)
	})
	mux.HandleFunc("POST /tangled/probe", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Repo string `json:"repo"`
		}
		if !decode(w, r, &req) {
			return
		}
		steps, err := svc.ProbeTangled(r.Context(), req.Repo)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, steps)
	})
	mux.HandleFunc("DELETE /account", func(w http.ResponseWriter, r *http.Request) {
		a, err := svc.RemoveAccount()
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, a)
	})
	mux.HandleFunc("POST /account/check", func(w http.ResponseWriter, r *http.Request) {
		var req AccountCheckRequest
		if !decode(w, r, &req) {
			return
		}
		checks, err := svc.CheckPush(req.Repo)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, checks)
	})
	mux.HandleFunc("POST /set", func(w http.ResponseWriter, r *http.Request) {
		var req SetRequest
		if !decode(w, r, &req) {
			return
		}
		if req.Number == 0 {
			repo, err := svc.SetRepoField(req.Repo, req.Key, req.Value)
			if err != nil {
				fail(w, err)
				return
			}
			reply(w, http.StatusOK, repo)
			return
		}
		it, err := svc.SetItemField(req.Repo, req.Number, req.Key, req.Value, actor(req.Actor))
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, it)
	})
	mux.HandleFunc("POST /prompt", func(w http.ResponseWriter, r *http.Request) {
		var req PromptRequest
		if !decode(w, r, &req) {
			return
		}
		repo, err := svc.SetRepoPrompt(req.Repo, req.Stage, req.Text)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, repo)
	})
	mux.HandleFunc("GET /runs/{ref}", func(w http.ResponseWriter, r *http.Request) {
		run, err := svc.FindRun(r.PathValue("ref"))
		if err != nil {
			fail(w, err)
			return
		}
		t, err := svc.Transcript(run.ID)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, t)
	})
	mux.HandleFunc("GET /repos", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, svc.Repos())
	})
	mux.HandleFunc("POST /repos", func(w http.ResponseWriter, r *http.Request) {
		var req RegisterRepoRequest
		if !decode(w, r, &req) {
			return
		}
		rem, err := remote.Parse(req.Remote)
		if err != nil {
			fail(w, domain.Mark(err, domain.ErrInvalid))
			return
		}
		repo, clone, err := svc.AddRepo(rem, req.Base, req.Test)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusCreated, RegisterRepoResponse{Repo: repo, Clone: clone})
	})
	mux.HandleFunc("GET /items", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		reply(w, http.StatusOK, svc.Items(service.Filter{
			Repo: q.Get("repo"), State: q.Get("state"), Waiting: q.Get("waiting") != "",
		}))
	})
	mux.HandleFunc("GET /items/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		repo, n, err := ParseRef(r.PathValue("ref"))
		if err != nil {
			fail(w, err)
			return
		}
		it, err := svc.Item(repo, n)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, it)
	})
	mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
		var req CreateItemRequest
		if !decode(w, r, &req) {
			return
		}
		it, err := svc.NewItem(r.Context(), req.Repo, req.Title, req.Body, actor(req.Actor))
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusCreated, it)
	})
	mux.HandleFunc("POST /shutdown", func(w http.ResponseWriter, r *http.Request) {
		svc.Shutdown()
		reply(w, http.StatusAccepted, ShutdownReply{Running: svc.Running()})
	})
	mux.HandleFunc("POST /fire", func(w http.ResponseWriter, r *http.Request) {
		var req FireRequest
		if !decode(w, r, &req) {
			return
		}
		it, err := svc.Fire(req.Repo, req.Number, req.Signal, actor(req.Actor), req.ExpectState, req.Note)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusOK, it)
	})
	return mux
}

// ParseRef splits "owner/name/12" (or "owner/name#12") into a repo and an
// item number.
func ParseRef(ref string) (string, int, error) {
	i := strings.LastIndexAny(ref, "/#")
	if i <= 0 {
		return "", 0, fmt.Errorf("%q is not repo/number: %w", ref, domain.ErrInvalid)
	}
	n, err := strconv.Atoi(ref[i+1:])
	if err != nil || n < 1 {
		return "", 0, fmt.Errorf("%q is not repo/number: %w", ref, domain.ErrInvalid)
	}
	return ref[:i], n, nil
}

// actor is the request's actor, or an unnamed human using the API.
func actor(a *domain.Actor) domain.Actor {
	if a == nil {
		return domain.Actor{Kind: domain.KindHuman, Source: "api"}
	}
	if a.Source == "" {
		a.Source = "api"
	}
	return *a
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		fail(w, fmt.Errorf("bad request body: %v: %w", err, domain.ErrInvalid))
		return false
	}
	return true
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	reply(w, Status(err), Error{Error: err.Error()})
}

// Status is the HTTP status for a service error.
func Status(err error) int {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, domain.ErrExists), errors.Is(err, domain.ErrConflict):
		return http.StatusConflict
	case errors.Is(err, domain.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, domain.ErrBadSignal):
		return http.StatusUnprocessableEntity
	case errors.Is(err, domain.ErrNotAllowed):
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}

// Serve serves svc's API on the socket in its home until ctx is done. The
// caller holds the home (service.Open), so a socket left by a crashed
// service is stale and removed.
func Serve(ctx context.Context, svc *service.Service) error {
	sock := svc.Home() + "/" + SocketName
	os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer os.Remove(sock)
	if err := os.Chmod(sock, 0o600); err != nil {
		ln.Close()
		return err
	}
	stop := make(chan struct{})
	srv := &http.Server{Handler: Handler(svc, stop), ReadHeaderTimeout: 10 * time.Second}
	srv.RegisterOnShutdown(func() { close(stop) })
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

// heartbeat is how often an idle event stream sends a comment, so clients
// and proxies can tell it's alive.
var heartbeat = 15 * time.Second

// streamEvents serves GET /events. It subscribes before replaying, so no
// event recorded meanwhile is missed, and skips live events the replay
// already sent.
func streamEvents(w http.ResponseWriter, r *http.Request, svc *service.Service, stop <-chan struct{}) {
	since := int64(0)
	arg := r.URL.Query().Get("since")
	if arg == "" {
		arg = r.Header.Get("Last-Event-ID")
	}
	if arg != "" {
		n, err := strconv.ParseInt(arg, 10, 64)
		if err != nil || n < 0 {
			fail(w, fmt.Errorf("since %q is not a sequence number: %w", arg, domain.ErrInvalid))
			return
		}
		since = n
	}
	follow := r.URL.Query().Get("follow") != "0"
	output := r.URL.Query().Get("output") == "1"
	flusher, ok := w.(http.Flusher)
	if !ok {
		fail(w, errors.New("streaming unsupported"))
		return
	}

	live, unsubscribe := svc.Subscribe()
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	last := since
	send := func(rec service.Record) error {
		if rec.Type == "RunOutput" && !output {
			last = rec.Seq
			return nil
		}
		data, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", rec.Seq, rec.Type, data); err != nil {
			return err
		}
		last = rec.Seq
		return nil
	}
	if err := svc.Replay(since, send); err != nil {
		fmt.Fprintf(w, "event: error\ndata: %q\n\n", err.Error())
		return
	}
	flusher.Flush()
	if !follow {
		return
	}
	tick := time.NewTicker(heartbeat)
	defer tick.Stop()
	for {
		select {
		case rec, ok := <-live:
			if !ok {
				return // fell too far behind; the client reconnects with since
			}
			if rec.Seq <= last {
				continue // already sent by the replay
			}
			if send(rec) != nil {
				return
			}
			flusher.Flush()
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		case <-stop:
			return
		}
	}
}

// ShutdownReply is what POST /shutdown answers: the agent runs the
// service waits for before it stops.
type ShutdownReply struct {
	Running []service.InProgress `json:"running"`
}
