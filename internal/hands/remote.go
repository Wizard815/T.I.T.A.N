package hands

// Remote hands: a titan-hands on another PC that dials home.
//
// It runs the same Server, with its own allowlist, on its own Docker socket.
// It opens no port: it asks titan for work with a long poll
// (GET /api/hands/poll), runs each named operation through Server.Do (so its
// own allowlist and hourly limit still decide), and posts the reply back
// (POST /api/hands/result/{id}). Each remote has its own token, named in
// titan's config (hands.remotes) and held in an env var on both sides.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// PollWait is how long a poll waits for work before it answers 204.
var PollWait = 25 * time.Second

// RemoteOffline is how long a remote may go without polling before titan
// says it isn't connected.
const RemoteOffline = 45 * time.Second

// Call is one operation titan asks a remote to run.
type Call struct {
	ID string `json:"id"`
	Request
}

type pending struct {
	call Call
	done chan Reply
}

type remote struct {
	name     string
	token    [32]byte // sha256 of the token
	calls    chan *pending
	waiting  map[string]*pending
	lastSeen time.Time
	version  string
}

// Remotes is titan's side: the remote hands it knows, by name.
type Remotes struct {
	mu  sync.Mutex
	by  map[string]*remote
	Now func() time.Time
}

// NewRemotes takes name -> token. A token shorter than 16 characters is an
// error, like the main hands token.
func NewRemotes(tokens map[string]string) (*Remotes, error) {
	r := &Remotes{by: map[string]*remote{}}
	for name, tok := range tokens {
		if len(tok) < 16 {
			return nil, fmt.Errorf("remote hands %s: its token must be a long random string (openssl rand -hex 32)", name)
		}
		r.by[name] = &remote{name: name, token: sha256.Sum256([]byte(tok)), calls: make(chan *pending, 16), waiting: map[string]*pending{}}
	}
	return r, nil
}

func (r *Remotes) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// RemoteStatus is one remote as the owner's page shows it.
type RemoteStatus struct {
	Name     string    `json:"name"`
	Online   bool      `json:"online"`
	LastSeen time.Time `json:"last_seen,omitempty"`
	Version  string    `json:"version,omitempty"`
}

// Status lists every remote, by name.
func (r *Remotes) Status() []RemoteStatus {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]RemoteStatus, 0, len(r.by))
	for _, rm := range r.by {
		out = append(out, RemoteStatus{Name: rm.name, Online: !rm.lastSeen.IsZero() && r.now().Sub(rm.lastSeen) < RemoteOffline,
			LastSeen: rm.lastSeen, Version: rm.version})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Has reports whether a remote of that name is configured.
func (r *Remotes) Has(name string) bool {
	if r == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.by[name]
	return ok
}

// Do sends one operation to a remote and waits for its reply.
func (r *Remotes) Do(ctx context.Context, name string, req Request) (Reply, error) {
	if r == nil {
		return Reply{}, fmt.Errorf("there's no titan-hands called %s (add it under hands.remotes)", name)
	}
	r.mu.Lock()
	rm, ok := r.by[name]
	var seen time.Time
	if ok {
		seen = rm.lastSeen
	}
	r.mu.Unlock()
	if !ok {
		return Reply{}, fmt.Errorf("there's no titan-hands called %s (add it under hands.remotes)", name)
	}
	if seen.IsZero() || r.now().Sub(seen) > RemoteOffline {
		return Reply{}, fmt.Errorf("the titan-hands on %s isn't connected. Check that its container is running on that PC", name)
	}
	p := &pending{call: Call{ID: newID(), Request: req}, done: make(chan Reply, 1)}
	r.mu.Lock()
	rm.waiting[p.call.ID] = p
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(rm.waiting, p.call.ID)
		r.mu.Unlock()
	}()
	select {
	case rm.calls <- p:
	default:
		return Reply{}, fmt.Errorf("the titan-hands on %s has too much waiting. Try again in a minute", name)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	select {
	case rep := <-p.done:
		if !rep.OK {
			return rep, errors.New(rep.Message)
		}
		return rep, nil
	case <-ctx.Done():
		return Reply{}, fmt.Errorf("the titan-hands on %s didn't answer in time", name)
	}
}

func newID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// who finds the remote a bearer token belongs to.
func (r *Remotes) who(req *http.Request) *remote {
	got := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	if got == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(got))
	r.mu.Lock()
	defer r.mu.Unlock()
	var found *remote
	for _, rm := range r.by {
		if subtle.ConstantTimeCompare(sum[:], rm.token[:]) == 1 {
			found = rm
		}
	}
	return found
}

// Handler serves the remotes' two calls. Mount it at /api/hands/.
func (r *Remotes) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /api/hands/poll", r.poll)
	m.HandleFunc("POST /api/hands/result/{id}", r.result)
	return m
}

func (r *Remotes) poll(w http.ResponseWriter, req *http.Request) {
	rm := r.who(req)
	if rm == nil {
		write(w, 401, Reply{Message: "Wrong token for a remote titan-hands: it must match the env var named in hands.remotes."})
		return
	}
	r.mu.Lock()
	first := rm.lastSeen.IsZero() || r.now().Sub(rm.lastSeen) > RemoteOffline
	rm.lastSeen = r.now()
	rm.version = req.Header.Get("X-Titan-Hands-Version")
	r.mu.Unlock()
	if first {
		slog.Info("remote titan-hands connected", "name", rm.name)
	}
	t := time.NewTimer(PollWait)
	defer t.Stop()
	for {
		select {
		case p := <-rm.calls:
			r.mu.Lock()
			_, live := rm.waiting[p.call.ID]
			r.mu.Unlock()
			if !live {
				continue // titan gave up on it already
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(p.call)
			return
		case <-t.C:
			r.touch(rm)
			w.WriteHeader(http.StatusNoContent)
			return
		case <-req.Context().Done():
			return
		}
	}
}

func (r *Remotes) touch(rm *remote) {
	r.mu.Lock()
	rm.lastSeen = r.now()
	r.mu.Unlock()
}

func (r *Remotes) result(w http.ResponseWriter, req *http.Request) {
	rm := r.who(req)
	if rm == nil {
		write(w, 401, Reply{Message: "Wrong token for a remote titan-hands."})
		return
	}
	var rep Reply
	if err := json.NewDecoder(io.LimitReader(req.Body, 1<<20)).Decode(&rep); err != nil {
		write(w, 400, Reply{Message: "That reply didn't make sense."})
		return
	}
	r.mu.Lock()
	p, ok := rm.waiting[req.PathValue("id")]
	rm.lastSeen = r.now()
	r.mu.Unlock()
	if !ok {
		write(w, 404, Reply{Message: "Nobody is waiting for that call any more."})
		return
	}
	p.done <- rep
	write(w, 200, Reply{OK: true, Message: "thanks"})
}

// ---- the remote's side ----

// Dial is a remote titan-hands' loop: ask titan for work, run it through
// s.Do (its own allowlist), send the reply. It returns when ctx ends.
func Dial(ctx context.Context, home, token, version string, s *Server) {
	home = strings.TrimRight(home, "/")
	hc := &http.Client{Timeout: PollWait + 15*time.Second}
	last := "start"
	for ctx.Err() == nil {
		err := dialOnce(ctx, hc, home, token, version, s)
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != last {
			if err != nil {
				slog.Warn("can't reach titan", "home", home, "err", err)
			} else {
				slog.Info("connected to titan", "home", home)
			}
			last = msg
		}
		if err != nil {
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}
}

func dialOnce(ctx context.Context, hc *http.Client, home, token, version string, s *Server) error {
	req, _ := http.NewRequestWithContext(ctx, "GET", home+"/api/hands/poll", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Titan-Hands-Version", version)
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNoContent:
		return nil
	case http.StatusOK:
	default:
		var rep Reply
		json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&rep)
		return fmt.Errorf("titan answered %d: %s", resp.StatusCode, rep.Message)
	}
	var c Call
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&c); err != nil {
		return fmt.Errorf("titan sent something unexpected: %v", err)
	}
	rep, code := s.Do(ctx, c.Request)
	slog.Info("ran", "op", c.Op, "target", c.Target, "code", code)
	b, _ := json.Marshal(rep)
	out, _ := http.NewRequestWithContext(ctx, "POST", home+"/api/hands/result/"+c.ID, bytes.NewReader(b))
	out.Header.Set("Authorization", "Bearer "+token)
	out.Header.Set("Content-Type", "application/json")
	r2, err := hc.Do(out)
	if err != nil {
		return err
	}
	r2.Body.Close()
	return nil
}

// DoOn runs an operation on the titan-hands of a host: "" is the main one,
// any other name a remote.
func (c *Client) DoOn(ctx context.Context, host, op, target string) (Reply, error) {
	if host == "" {
		return c.Do(ctx, op, target)
	}
	if c == nil {
		return Reply{}, ErrNoHands
	}
	return c.Remotes.Do(ctx, host, Request{Op: op, Target: target})
}
