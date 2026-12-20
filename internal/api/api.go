// Package api serves the orange service over HTTP with JSON bodies, on a
// unix socket in the service's home. Every client (the orange CLI, and
// later forge adapters and UIs) goes through it.
//
//	GET  /repos                  the registered repos
//	POST /repos                  register one: {"remote", "base"?, "test"?}
//	GET  /items?repo=&state=&waiting=1
//	                             items, by repo and number
//	GET  /items/{repo}/{n}       one item (repo may contain slashes)
//	POST /items                  create a draft: {"repo", "title", "body"?, "actor"?}
//	POST /events                 move an item: {"repo", "number", "event",
//	                             "expect_state"?, "note"?, "actor"?}
//
// Errors are {"error": "..."} with a status from the domain error: 404 not
// found, 409 already exists or not in the expected state, 400 invalid, 422
// an event not valid in the item's state, 403 an actor firing an event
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
	"orange/internal/gitutil"
	"orange/internal/remote"
	"orange/internal/service"
)

// SocketName is the API socket's name in the service's home.
const SocketName = "orange.sock"

// RegisterRepoRequest is the body of POST /repos. An empty Base is read
// from the remote's HEAD, which also checks the remote is reachable.
type RegisterRepoRequest struct {
	Remote string `json:"remote"`
	Base   string `json:"base,omitempty"`
	Test   string `json:"test,omitempty"`
}

// CreateItemRequest is the body of POST /items.
type CreateItemRequest struct {
	Repo  string        `json:"repo"`
	Title string        `json:"title"`
	Body  string        `json:"body,omitempty"`
	Actor *domain.Actor `json:"actor,omitempty"`
}

// FireRequest is the body of POST /events.
type FireRequest struct {
	Repo        string          `json:"repo"`
	Number      int             `json:"number"`
	Event       string          `json:"event"`
	ExpectState string          `json:"expect_state,omitempty"`
	Note        *domain.Section `json:"note,omitempty"`
	Actor       *domain.Actor   `json:"actor,omitempty"`
}

// Error is the body of every error response.
type Error struct {
	Error string `json:"error"`
}

// remoteHead finds a remote's default branch; tests replace it.
var remoteHead = gitutil.RemoteHead

// Handler serves svc's API.
func Handler(svc *service.Service) http.Handler {
	mux := http.NewServeMux()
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
			fail(w, fmt.Errorf("%v: %w", err, domain.ErrInvalid))
			return
		}
		if _, err := svc.Repo(rem.Name); err == nil {
			fail(w, fmt.Errorf("repo %s: %w", rem.Name, domain.ErrExists))
			return
		}
		base := req.Base
		if base == "" {
			if base, err = remoteHead(rem.URL); err != nil {
				fail(w, fmt.Errorf("%v: %w", err, domain.ErrInvalid))
				return
			}
		}
		repo, err := svc.RegisterRepo(rem, base, req.Test)
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusCreated, repo)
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
		it, err := svc.CreateItem(req.Repo, req.Title, req.Body, actor(req.Actor))
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, http.StatusCreated, it)
	})
	mux.HandleFunc("POST /events", func(w http.ResponseWriter, r *http.Request) {
		var req FireRequest
		if !decode(w, r, &req) {
			return
		}
		it, err := svc.Fire(req.Repo, req.Number, req.Event, actor(req.Actor), req.ExpectState, req.Note)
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
	case errors.Is(err, domain.ErrBadEvent):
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
	srv := &http.Server{Handler: Handler(svc), ReadHeaderTimeout: 10 * time.Second}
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
