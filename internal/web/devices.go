package web

// Devices: wall tablets and Home Assistant. Each is a fixed account with a
// key instead of a password, set in env:
//
//	TITAN_DEVICE_KEY_KIOSK_2=<at least 24 characters>   account kiosk-2
//	TITAN_DEVICE_ROLE_KIOSK_2=family                    friend, family (default) or owner
//
// The key opens the page (the tablet's link carries it after #device=, so
// it never reaches a log) and the /api/v1 routes as a Bearer token. A
// device is its own account, never a person: it sees what its role sees,
// gets no one's personal services unless it is an owner, and its fixes
// wait for a Yes on that device like anyone's. It can't change accounts
// or passwords, whatever its role. Keys are kept as hashes.

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/auth"
	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/db"
)

// deviceHash is the password hash a device account carries. It is not a
// scrypt hash, so no password ever signs in as a device.
const deviceHash = "device"

// minDeviceKey is the shortest key T.I.T.A.N takes.
const minDeviceKey = 24

// Device is one tablet or app.
type Device struct {
	Name string // account name, e.g. kiosk-2
	Role string
	Env  string // where its key lives, for messages
	hash [32]byte
}

// Devices is every device from env.
type Devices struct{ list []Device }

// DevicesFromEnv reads TITAN_DEVICE_KEY_<NAME> and TITAN_DEVICE_ROLE_<NAME>.
func DevicesFromEnv(environ []string, getenv func(string) string) (*Devices, error) {
	d := &Devices{}
	seen := map[string]bool{}
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		suffix, ok := strings.CutPrefix(k, "TITAN_DEVICE_KEY_")
		if !ok || suffix == "" {
			continue
		}
		name, err := auth.CheckName(strings.ReplaceAll(strings.ToLower(suffix), "_", "-"))
		if err != nil {
			return nil, fmt.Errorf("%s: %s gives a bad account name (%v)", k, suffix, err)
		}
		if seen[name] {
			return nil, fmt.Errorf("%s: two device keys give the account %s", k, name)
		}
		seen[name] = true
		v = strings.TrimSpace(v)
		if len(v) < minDeviceKey {
			return nil, fmt.Errorf("%s: use a key of at least %d characters (openssl rand -hex 24)", k, minDeviceKey)
		}
		role := strings.ToLower(strings.TrimSpace(getenv("TITAN_DEVICE_ROLE_" + suffix)))
		if role == "" {
			role = config.Family
		}
		if !config.ValidRole(role) {
			return nil, fmt.Errorf("TITAN_DEVICE_ROLE_%s: %q isn't friend, family or owner", suffix, role)
		}
		d.list = append(d.list, Device{Name: name, Role: role, Env: k, hash: sha256.Sum256([]byte(v))})
	}
	sort.Slice(d.list, func(i, j int) bool { return d.list[i].Name < d.list[j].Name })
	return d, nil
}

// Find returns the device a key belongs to. Every key is compared, in
// constant time, so the time taken says nothing about which one is close.
func (d *Devices) Find(key string) (Device, bool) {
	if d == nil || key == "" {
		return Device{}, false
	}
	h := sha256.Sum256([]byte(key))
	var got Device
	found := false
	for _, x := range d.list {
		if subtle.ConstantTimeCompare(h[:], x.hash[:]) == 1 {
			got, found = x, true
		}
	}
	return got, found
}

// Is reports whether name is a device account.
func (d *Devices) Is(name string) bool {
	if d == nil {
		return false
	}
	for _, x := range d.list {
		if x.Name == name {
			return true
		}
	}
	return false
}

// Names lists the device accounts.
func (d *Devices) Names() []string {
	out := []string{}
	if d != nil {
		for _, x := range d.list {
			out = append(out, x.Name)
		}
	}
	return out
}

// SyncDevices makes an account for every device, sets its role, and
// removes device accounts whose key is gone (their sign-ins end with them).
// A person's account with a device's name is left alone and is an error.
func (a *App) SyncDevices(ctx context.Context) error {
	want := map[string]Device{}
	if a.Devices != nil {
		for _, d := range a.Devices.list {
			want[d.Name] = d
		}
	}
	us, err := a.DB.Users(ctx)
	if err != nil {
		return err
	}
	have := map[string]db.User{}
	for _, u := range us {
		full, err := a.DB.GetUser(ctx, u.Name)
		if err != nil {
			return err
		}
		have[u.Name] = *full
		if full.Hash == deviceHash {
			if _, ok := want[u.Name]; !ok {
				a.DB.RemoveUser(ctx, u.Name)
				slog.Info("removed a device account whose key is gone", "account", u.Name)
			}
		}
	}
	for _, d := range want {
		u, ok := have[d.Name]
		switch {
		case !ok:
			if err := a.DB.AddUser(ctx, d.Name, d.Role, deviceHash); err != nil {
				return err
			}
			slog.Info("made a device account", "account", d.Name, "role", d.Role)
		case u.Hash != deviceHash:
			return fmt.Errorf("%s: there's already a person's account called %s; pick another name for the device", d.Env, d.Name)
		case u.Role != d.Role:
			if err := a.DB.SetRole(ctx, d.Name, d.Role); err != nil {
				return err
			}
		}
	}
	return nil
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if t, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(t)
	}
	return ""
}

// deviceLogin turns a device key into a page session: the tablet's page
// sends the key from its link (#device=...).
func (a *App) deviceLogin(lim *limiter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Titan") != "1" {
			fail(w, 403, "This request didn't come from the T.I.T.A.N page. Reload it and try again.")
			return
		}
		var b struct{ Key string }
		if readJSON(r, &b) != nil {
			fail(w, 400, "Send the device key.")
			return
		}
		d, ok := a.Devices.Find(strings.TrimSpace(b.Key))
		if !ok {
			if !lim.allow(clientIP(r)) {
				fail(w, 429, "Too many wrong keys from here. Wait 10 minutes.")
				return
			}
			fail(w, 401, "That device key isn't right. Check the link on this tablet against TITAN_DEVICE_KEY_<NAME>.")
			return
		}
		tok, err := a.Auth.SessionFor(r.Context(), d.Name)
		if err != nil {
			fail(w, 503, "This device has no account yet. Restart T.I.T.A.N so it makes one.")
			return
		}
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", HttpOnly: true, Secure: a.Secure, SameSite: http.SameSiteLaxMode, MaxAge: int((14 * 24 * time.Hour).Seconds())})
		writeJSON(w, 200, map[string]string{"name": d.Name, "role": d.Role})
	}
}

// deviceAuth is the /api/v1 door: a device key as a Bearer token. No
// cookie, so no X-Titan header is needed.
func (a *App) deviceAuth(lim *limiter, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d, ok := a.Devices.Find(bearer(r))
		if !ok {
			if !lim.allow(clientIP(r)) {
				fail(w, 429, "Too many wrong keys from here. Wait 10 minutes.")
				return
			}
			fail(w, 401, "This needs a device key (TITAN_DEVICE_KEY_<NAME>) as a Bearer token.")
			return
		}
		u, err := a.DB.GetUser(r.Context(), d.Name)
		if err != nil || u.Hash != deviceHash {
			fail(w, 503, "This device has no account yet. Restart T.I.T.A.N so it makes one.")
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, agent.User{Name: d.Name, Role: u.Role})))
	})
}

// deviceRefused is what a device may never do, whatever its role:
// change accounts or passwords.
func (a *App) deviceRefused(name, path string) bool {
	if !a.Devices.Is(name) {
		return false
	}
	return strings.HasPrefix(path, "/api/owner/users") || path == "/api/password" || path == "/api/first"
}

var convID = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)

func newConvID() string {
	return "c" + strconv.FormatInt(time.Now().UnixNano(), 36) + auth.NewToken()[:6]
}

// v1Ask is POST /api/v1/ask {message, conversation_id?, plain?}: the same
// guard, helper and allowlist as the page's chat. Without a
// conversation_id it starts a new one.
func (a *App) v1Ask(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Message        string `json:"message"`
		ConversationID string `json:"conversation_id"`
		Plain          bool   `json:"plain"`
	}
	if readJSON(r, &b) != nil || strings.TrimSpace(b.Message) == "" {
		fail(w, 400, `Send {"message": "is plex down?"}.`)
		return
	}
	if len(b.Message) > 2000 {
		fail(w, 400, "That's a long one. Keep it under 2000 characters.")
		return
	}
	conv := strings.TrimSpace(b.ConversationID)
	if conv == "" {
		conv = newConvID()
	} else if !convID.MatchString(conv) {
		fail(w, 400, "conversation_id is 1-64 letters, digits, _ . : or -.")
		return
	}
	u := userFrom(r)
	u.Thread, u.Plain = conv, b.Plain
	t := a.ChatVia(r.Context(), u, strings.TrimSpace(b.Message), "api")
	if b.Plain {
		t.Reply = agent.PlainText(t.Reply)
	}
	if t.Proposals == nil {
		t.Proposals = []agent.Proposal{}
	}
	writeJSON(w, 200, map[string]any{"reply": t.Reply, "conversation_id": conv, "verdict": t.Verdict.Verdict, "proposals": t.Proposals})
}

func (a *App) v1Conversations(w http.ResponseWriter, r *http.Request) {
	cs, err := a.DB.Conversations(r.Context(), userFrom(r).Name, 50)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"conversations": cs})
}

func (a *App) v1Conversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "page" {
		id = ""
	}
	turns, err := a.DB.Chats(r.Context(), userFrom(r).Name, &id, 100)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if len(turns) == 0 {
		fail(w, 404, "There's no conversation like that for this device.")
		return
	}
	writeJSON(w, 200, map[string]any{"conversation_id": r.PathValue("id"), "turns": turns})
}

func (a *App) v1Decide(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Yes bool `json:"yes"`
	}
	if readJSON(r, &b) != nil {
		fail(w, 400, `Send {"yes": true} or {"yes": false}.`)
		return
	}
	msg, err := a.Decide(r.Context(), userFrom(r), r.PathValue("id"), b.Yes, "api")
	if err != nil {
		fail(w, 409, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"result": msg})
}

func (a *App) v1Board(w http.ResponseWriter, r *http.Request) {
	cards, err := a.Board(r.Context(), userFrom(r))
	if err != nil {
		fail(w, 500, "The board didn't load: "+err.Error())
		return
	}
	if cards == nil {
		cards = []Card{}
	}
	writeJSON(w, 200, map[string]any{"services": cards})
}

// AuditItem is one thing an account did: an ask and its verdict, or a fix
// it was offered and what became of it.
type AuditItem struct {
	At      int64  `json:"at"`
	Kind    string `json:"kind"` // ask | fix
	Via     string `json:"via,omitempty"`
	Text    string `json:"text"`
	Reply   string `json:"reply,omitempty"`
	Verdict string `json:"verdict,omitempty"` // allow | ask_owner | refuse
	Reason  string `json:"reason,omitempty"`
	Service string `json:"service,omitempty"`
	Action  string `json:"action,omitempty"`
	State   string `json:"state,omitempty"` // pending | running | done | failed | declined | expired
	Result  string `json:"result,omitempty"`
}

// Audit is what name asked and which fixes it was offered, newest first.
func (a *App) Audit(ctx context.Context, name string, limit int) ([]AuditItem, error) {
	chats, err := a.DB.Chats(ctx, name, nil, limit)
	if err != nil {
		return nil, err
	}
	props, err := a.DB.ProposalsBy(ctx, name, limit)
	if err != nil {
		return nil, err
	}
	out := []AuditItem{}
	// Fixes first: a fix and the ask that offered it share a second, and
	// the fix came after.
	for _, p := range props {
		at := p.CreatedAt
		if p.DecidedAt > at {
			at = p.DecidedAt
		}
		label := p.Action
		if s, ok := a.find(p.Service); ok {
			label = proposalLabel(p.Action, s.Name)
		}
		state := p.State
		if state == "pending" && time.Since(time.Unix(p.CreatedAt, 0)) > a.Cfg.Limits.Confirm.D() {
			state = "expired" // nobody pressed Yes in time
		}
		out = append(out, AuditItem{At: at, Kind: "fix", Text: label, Service: p.Service, Action: p.Action, State: state, Result: p.Result})
	}
	for i := len(chats) - 1; i >= 0; i-- { // newest first, so equal times keep that order
		c := chats[i]
		out = append(out, AuditItem{At: c.At, Kind: "ask", Via: c.Via, Text: c.Text, Reply: c.Reply, Verdict: c.Verdict, Reason: c.Reason})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At > out[j].At })
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (a *App) v1Audit(w http.ResponseWriter, r *http.Request) {
	items, err := a.Audit(r.Context(), userFrom(r).Name, 50)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"account": userFrom(r).Name, "role": userFrom(r).Role, "items": items})
}

// chatKeep is ChatKeep, 3 days when unset.
func (a *App) chatKeep() time.Duration {
	if a.ChatKeep > 0 {
		return a.ChatKeep
	}
	return 72 * time.Hour
}

// SweepChats drops T.I.T.A.N chats older than chatKeep, saved and in the
// helper's memory. Runs after every round of checks.
func (a *App) SweepChats(ctx context.Context) {
	if n, err := a.DB.PruneChats(ctx, time.Now().Add(-a.chatKeep())); err != nil {
		slog.Warn("chat sweep", "err", err)
	} else if n > 0 {
		slog.Info("dropped old chats", "turns", n)
	}
	if a.Agent != nil {
		a.Agent.ForgetIdle(a.chatKeep())
	}
}

// pageChats is GET /api/chats: the signed-in account's own chat on the
// page, so a reload (or a tablet) shows what was said.
func (a *App) pageChats(w http.ResponseWriter, r *http.Request) {
	page := ""
	turns, err := a.DB.Chats(r.Context(), userFrom(r).Name, &page, 30)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"turns": turns})
}

var errNotDevice = errors.New("That isn't a device account.")

// pageAudit is GET /api/audit[?account=kiosk-2]: your own, or (owners)
// a device's. Owners never read a person's chats here.
func (a *App) pageAudit(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	name := r.URL.Query().Get("account")
	if name == "" || name == u.Name {
		name = u.Name
	} else if u.Role != config.Owner {
		fail(w, 403, "Only "+a.OwnerName+" can do that.")
		return
	} else if !a.Devices.Is(name) {
		fail(w, 404, errNotDevice.Error())
		return
	}
	items, err := a.Audit(r.Context(), name, 50)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"account": name, "items": items})
}

// ParseOrigins reads TITAN_FRAME_ANCESTORS: space or comma separated
// origins like https://ha.example.com or http://192.168.1.5:8123.
func ParseOrigins(v string) ([]string, error) {
	var out []string
	for _, o := range strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' }) {
		if !origin.MatchString(o) {
			return nil, fmt.Errorf("TITAN_FRAME_ANCESTORS: %q isn't an origin like https://ha.example.com", o)
		}
		out = append(out, o)
	}
	return out, nil
}

var origin = regexp.MustCompile(`^https?://[A-Za-z0-9.-]+(:[0-9]{1,5})?$`)
