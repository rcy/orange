// Package client talks to a running orange service over its API socket.
// It is how every CLI command reaches the service; none of them open the
// store themselves.
package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"orange/internal/api"
	"orange/internal/domain"
	"orange/internal/service"
	"orange/internal/tangled"
)

// ErrNotRunning means no service is listening on the socket.
var ErrNotRunning = errors.New("orange service isn't running; start it with `orange serve`")

// Error is an error the service returned.
type Error struct {
	Status int
	Msg    string
}

func (e *Error) Error() string { return e.Msg }

// Client is a connection to the service whose home is Home.
type Client struct {
	Home string
	http *http.Client
}

// New returns a client for the service with home dir home.
func New(home string) *Client {
	sock := filepath.Join(home, api.SocketName)
	return &Client{Home: home, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}}
}

func (c *Client) do(method, path string, in, out any) error {
	var body bytes.Buffer
	if in != nil {
		if err := json.NewEncoder(&body).Encode(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequest(method, "http://orange"+path, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("%w (no service at %s)", ErrNotRunning, filepath.Join(c.Home, api.SocketName))
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var e api.Error
		if json.NewDecoder(resp.Body).Decode(&e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		return &Error{Status: resp.StatusCode, Msg: e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Repos returns the registered repos.
func (c *Client) Repos() ([]service.Repo, error) {
	var out []service.Repo
	return out, c.do("GET", "/repos", nil, &out)
}

// Repo returns the registered repo named name.
func (c *Client) Repo(name string) (service.Repo, error) {
	repos, err := c.Repos()
	if err != nil {
		return service.Repo{}, err
	}
	for _, r := range repos {
		if r.Name == name {
			return r, nil
		}
	}
	return service.Repo{}, &Error{Status: 404, Msg: "repo " + name + ": not found"}
}

// RegisterRepo has the service clone and register a remote (owner/name or
// a git URL). It returns once the clone is done.
func (c *Client) RegisterRepo(req api.RegisterRepoRequest) (api.RegisterRepoResponse, error) {
	var out api.RegisterRepoResponse
	return out, c.do("POST", "/repos", req, &out)
}

// Items returns the items matching f.
func (c *Client) Items(f service.Filter) ([]service.Item, error) {
	q := url.Values{}
	if f.Repo != "" {
		q.Set("repo", f.Repo)
	}
	if f.State != "" {
		q.Set("state", f.State)
	}
	if f.Waiting {
		q.Set("waiting", "1")
	}
	var out []service.Item
	return out, c.do("GET", "/items?"+q.Encode(), nil, &out)
}

// Item returns item n of repo.
func (c *Client) Item(repo string, n int) (service.Item, error) {
	var out service.Item
	return out, c.do("GET", "/items/"+repo+"/"+strconv.Itoa(n), nil, &out)
}

// CreateItem creates a draft.
func (c *Client) CreateItem(repo, title, body string, by domain.Actor) (service.Item, error) {
	var out service.Item
	return out, c.do("POST", "/items", api.CreateItemRequest{Repo: repo, Title: title, Body: body, Actor: &by}, &out)
}

// Account returns the account orange acts as; a 404 Error if it has none.
func (c *Client) Account() (service.Account, error) {
	var out service.Account
	return out, c.do("GET", "/account", nil, &out)
}

// AddAccount has the service make a key and take on the account.
func (c *Client) AddAccount(req api.AccountRequest) (service.Account, error) {
	var out service.Account
	return out, c.do("POST", "/account", req, &out)
}

// AccountLogin has the service sign in to its account with an app
// password, and keep it.
func (c *Client) AccountLogin(password string) (service.Account, error) {
	var out service.Account
	return out, c.do("POST", "/account/login", api.LoginRequest{Password: password}, &out)
}

// ProbeTangled has the service probe a Tangled repo as its account.
func (c *Client) ProbeTangled(repo string) ([]tangled.ProbeStep, error) {
	var out []tangled.ProbeStep
	return out, c.do("POST", "/tangled/probe", map[string]string{"repo": repo}, &out)
}

// RemoveAccount has the service stop acting as its account and delete its
// key; it returns the account removed.
func (c *Client) RemoveAccount() (service.Account, error) {
	var out service.Account
	return out, c.do("DELETE", "/account", nil, &out)
}

// CheckPush has the service check whether it may push to repo's remote,
// or every repo's if repo is "".
func (c *Client) CheckPush(repo string) ([]service.PushCheck, error) {
	var out []service.PushCheck
	return out, c.do("POST", "/account/check", api.AccountCheckRequest{Repo: repo}, &out)
}

// SetRepoField sets a repo's field (base, test).
func (c *Client) SetRepoField(repo, key, value string) (service.Repo, error) {
	var out service.Repo
	return out, c.do("POST", "/set", api.SetRequest{Repo: repo, Key: key, Value: value}, &out)
}

// SetItemField sets an item's field (title, test, base).
func (c *Client) SetItemField(repo string, n int, key, value string, by domain.Actor) (service.Item, error) {
	var out service.Item
	return out, c.do("POST", "/set", api.SetRequest{Repo: repo, Number: n, Key: key, Value: value, Actor: &by}, &out)
}

// SetPrompt sets a repo's prompt for stage; empty text resets it.
func (c *Client) SetPrompt(repo, stage, text string) (service.Repo, error) {
	var out service.Repo
	return out, c.do("POST", "/prompt", api.PromptRequest{Repo: repo, Stage: stage, Text: text}, &out)
}

// Transcript returns an agent run's transcript; ref is its ID or the start
// of it.
func (c *Client) Transcript(ref string) (service.Transcript, error) {
	var out service.Transcript
	return out, c.do("GET", "/runs/"+url.PathEscape(ref), nil, &out)
}

// Shutdown asks the service to stop once the work in progress is done,
// and returns the runs it waits for.
func (c *Client) Shutdown() (api.ShutdownReply, error) {
	var out api.ShutdownReply
	return out, c.do("POST", "/shutdown", nil, &out)
}

// Fire moves an item.
func (c *Client) Fire(req api.FireRequest) (service.Item, error) {
	var out service.Item
	return out, c.do("POST", "/fire", req, &out)
}

// Record is one event from the log, as Events hands it over: the event's
// own fields are left as JSON for the caller to decode by Type.
type Record struct {
	Seq         int64           `json:"seq"`
	At          time.Time       `json:"at"`
	AggregateID uuid.UUID       `json:"aggregate_id"`
	Type        string          `json:"type"`
	Event       json.RawMessage `json:"event"`
}

// EventsOptions says which events Events reads.
type EventsOptions struct {
	Since  int64 // start after this sequence number
	Follow bool  // keep waiting for new events
	Output bool  // include agents' messages (RunOutput)
}

// Events calls fn with each event in the log after o.Since, in order,
// reading GET /events. With o.Follow it keeps waiting for new events until
// fn returns an error (which Events returns) or the service ends the
// stream; otherwise it returns once it has caught up.
func (c *Client) Events(o EventsOptions, fn func(Record) error) error {
	path := fmt.Sprintf("/events?since=%d", o.Since)
	if !o.Follow {
		path += "&follow=0"
	}
	if o.Output {
		path += "&output=1"
	}
	req, err := http.NewRequest("GET", "http://orange"+path, nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("%w (no service at %s)", ErrNotRunning, filepath.Join(c.Home, api.SocketName))
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var e api.Error
		if json.NewDecoder(resp.Body).Decode(&e) != nil || e.Error == "" {
			e.Error = resp.Status
		}
		return &Error{Status: resp.StatusCode, Msg: e.Error}
	}
	// Server-sent events: "field: value" lines, a blank line ends each
	// event, and lines starting with ":" are comments (heartbeats).
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	var kind, data string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if data != "" {
				if kind == "error" {
					return fmt.Errorf("event stream: %s", data)
				}
				var rec Record
				if err := json.Unmarshal([]byte(data), &rec); err != nil {
					return fmt.Errorf("event stream: %w", err)
				}
				if err := fn(rec); err != nil {
					return err
				}
			}
			kind, data = "", ""
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event: "):
			kind = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data += strings.TrimPrefix(line, "data: ")
		}
	}
	return sc.Err()
}
