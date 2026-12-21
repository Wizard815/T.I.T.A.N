package web

// Authentik password resets from T.I.T.A.N. A signed-in person asks for a
// reset of their own Authentik account; the request waits on the owner's
// list; when an owner says Yes, T.I.T.A.N asks Authentik to email a one-time
// recovery link to that person's own Authentik address. T.I.T.A.N never sees
// the link.
//
// - Off until TITAN_AUTHENTIK_API_URL, TITAN_AUTHENTIK_API_TOKEN and
//   TITAN_AUTHENTIK_EMAIL_STAGE are set.
//   The token is an Authentik service account with "view user" and, only on
//   the named people's own accounts (never an admin), "reset user password"
//   and "add user" (Authentik 2026.11 checks both for recovery).
// - Only for the person's own account (their T.I.T.A.N name, mapped back
//   through TITAN_AUTHENTIK_USERS). Never a tablet or other device account,
//   never the room, never a gateway caller.
// - Only owners (people, not devices) answer. Asks live in memory only.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/titan/internal/config"
)

// AuthentikShownFor is how long the person sees "sent" or "declined".
const AuthentikShownFor = 30 * time.Minute

// AuthentikAPI makes recovery links. Zero value: off.
type AuthentikAPI struct {
	URL   string // https://auth.example.com
	Token string // service account token, env only
	Stage string // email stage id that sends the link (TITAN_AUTHENTIK_EMAIL_STAGE); Authentik needs it
}

func (c AuthentikAPI) on() bool { return c.URL != "" && c.Token != "" && c.Stage != "" }

// RecoveryEmail asks Authentik to email username a one-time recovery link.
func (c AuthentikAPI) RecoveryEmail(ctx context.Context, hc *http.Client, username string) error {
	base := strings.TrimRight(c.URL, "/") + "/api/v3/core/users/"
	var list struct {
		Results []struct {
			PK       int    `json:"pk"`
			Username string `json:"username"`
			IsActive bool   `json:"is_active"`
		} `json:"results"`
	}
	if err := c.call(ctx, hc, "GET", base+"?username="+url.QueryEscape(username), &list); err != nil {
		return err
	}
	for _, u := range list.Results {
		if strings.EqualFold(u.Username, username) {
			if !u.IsActive {
				return errors.New("that Authentik account is turned off")
			}
			body, _ := json.Marshal(map[string]string{"email_stage": c.Stage})
			return c.callBody(ctx, hc, "POST", fmt.Sprintf("%s%d/recovery_email/", base, u.PK), body, nil)
		}
	}
	return errors.New("no Authentik account by that name")
}

func (c AuthentikAPI) call(ctx context.Context, hc *http.Client, method, u string, out any) error {
	return c.callBody(ctx, hc, method, u, nil, out)
}

func (c AuthentikAPI) callBody(ctx context.Context, hc *http.Client, method, u string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/json")
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return errors.New("Authentik isn't answering")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return errors.New("Authentik refused T.I.T.A.N's token (check its role: view user, reset user password)")
	case resp.StatusCode >= 300:
		return fmt.Errorf("Authentik answered %d", resp.StatusCode)
	}
	if out == nil || len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, out)
}

type resetAsk struct {
	Account string `json:"account"`
	At      int64  `json:"at"`    // unix seconds
	State   string `json:"state"` // waiting, sent, declined, failed
	until   time.Time
}

type resets struct {
	mu sync.Mutex
	m  map[string]*resetAsk
}

func (s *resets) get(name string) *resetAsk {
	if s.m == nil {
		s.m = map[string]*resetAsk{}
	}
	r := s.m[name]
	if r != nil && r.State != "waiting" && time.Now().After(r.until) {
		delete(s.m, name)
		return nil
	}
	return r
}

// authentikName is the Authentik username for a T.I.T.A.N account.
func (a *App) authentikName(account string) string {
	for k, v := range a.Authentik.Names {
		if v == account {
			return k
		}
	}
	return account
}

// resetAllowed says why this caller can't ask, or "".
func (a *App) resetRefused(name string) string {
	switch {
	case !a.AuthentikAPI.on():
		return "Authentik resets aren't set up in T.I.T.A.N."
	case a.Devices.Is(name):
		return "A tablet can't ask for password resets. Sign in as yourself on your own phone or computer."
	case strings.HasPrefix(name, "gateway:"):
		return "Only a person can ask for their own reset."
	}
	return ""
}

// GET /api/me/authentik-reset: the state of my own request.
func (a *App) myResetGet(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if why := a.resetRefused(u.Name); why != "" {
		writeJSON(w, 200, map[string]any{"on": false, "why": why})
		return
	}
	a.resetList.mu.Lock()
	defer a.resetList.mu.Unlock()
	ask := a.resetList.get(u.Name)
	if ask == nil {
		writeJSON(w, 200, map[string]any{"on": true, "state": ""})
		return
	}
	out := map[string]any{"on": true, "state": ask.State, "at": ask.At}
	writeJSON(w, 200, out)
}

// POST /api/me/authentik-reset: ask the owner for a reset of my own account.
func (a *App) myResetAsk(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if why := a.resetRefused(u.Name); why != "" {
		fail(w, 403, why)
		return
	}
	a.resetList.mu.Lock()
	if old := a.resetList.get(u.Name); old != nil && old.State == "waiting" {
		a.resetList.mu.Unlock()
		writeJSON(w, 200, map[string]string{"result": "You already asked. " + a.OwnerName + " will see it."})
		return
	}
	a.resetList.m[u.Name] = &resetAsk{Account: u.Name, At: time.Now().Unix(), State: "waiting"}
	a.resetList.mu.Unlock()
	_ = a.note(r.Context(), "reset_ask", u.Name, "asks for an Authentik password reset (Owner page, Authentik resets)")
	writeJSON(w, 200, map[string]string{"result": "Asked. When " + a.OwnerName + " says Yes, Authentik emails you a reset link."})
}

// GET /api/owner/authentik-resets: waiting requests.
func (a *App) ownerResets(w http.ResponseWriter, r *http.Request) {
	if a.Devices.Is(userFrom(r).Name) {
		fail(w, 403, "Only a person who is an owner answers resets.")
		return
	}
	a.resetList.mu.Lock()
	out := []resetAsk{}
	for name := range a.resetList.m {
		if ask := a.resetList.get(name); ask != nil && ask.State == "waiting" {
			out = append(out, *ask)
		}
	}
	a.resetList.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].At < out[j].At })
	writeJSON(w, 200, map[string]any{"on": a.AuthentikAPI.on(), "asks": out})
}

// POST /api/owner/authentik-resets/{account}/answer {yes}
func (a *App) ownerResetAnswer(w http.ResponseWriter, r *http.Request) {
	owner := userFrom(r)
	if a.Devices.Is(owner.Name) || owner.Role != config.Owner {
		fail(w, 403, "Only a person who is an owner answers resets.")
		return
	}
	var b struct{ Yes bool }
	if readJSON(r, &b) != nil {
		fail(w, 400, "Send yes: true or false.")
		return
	}
	name := r.PathValue("account")
	a.resetList.mu.Lock()
	ask := a.resetList.get(name)
	if ask == nil || ask.State != "waiting" {
		a.resetList.mu.Unlock()
		fail(w, 404, "No waiting reset for "+name+".")
		return
	}
	a.resetList.mu.Unlock()
	if !b.Yes {
		a.setReset(name, "declined")
		writeJSON(w, 200, map[string]string{"result": "Declined. " + name + " will see that."})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	if err := a.AuthentikAPI.RecoveryEmail(ctx, a.HTTP, a.authentikName(name)); err != nil {
		slog.Info("authentik reset failed", "account", name, "err", err)
		a.setReset(name, "failed")
		fail(w, 502, "Authentik didn't send the link: "+err.Error()+".")
		return
	}
	a.setReset(name, "sent")
	slog.Info("authentik reset approved", "account", name, "by", owner.Name)
	writeJSON(w, 200, map[string]string{"result": "Done. Authentik emailed " + name + " a reset link (good for 30 minutes)."})
}

func (a *App) setReset(name, state string) {
	a.resetList.mu.Lock()
	defer a.resetList.mu.Unlock()
	if ask := a.resetList.get(name); ask != nil {
		ask.State, ask.until = state, time.Now().Add(AuthentikShownFor)
	}
}
