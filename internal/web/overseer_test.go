package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wizard815/titan/internal/config"
)

// fakeOverseer answers a lookup token: a catch-up, then a search.
type fakeOverseer struct {
	mu    sync.Mutex
	calls []string
	hits  []map[string]any
}

func (f *fakeOverseer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer ovs_lookup" {
		w.WriteHeader(403)
		json.NewEncoder(w).Encode(map[string]string{"error": "This is a read token; this needs lookup."})
		return
	}
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.URL.RawQuery)
	f.mu.Unlock()
	switch r.URL.Path {
	case "/api/embed":
		var b struct {
			WaitSeconds int `json:"wait_seconds"`
		}
		json.NewDecoder(r.Body).Decode(&b)
		if b.WaitSeconds != 15 {
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"embedded": 12, "waiting": 0})
	case "/api/search":
		json.NewEncoder(w).Encode(map[string]any{"mode": "semantic", "data": f.hits})
	}
}

func (f *fakeOverseer) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

func withOverseer(t *testing.T, w *world, audience string) *fakeOverseer {
	f := &fakeOverseer{hits: []map[string]any{
		{"source": "docker-events", "kind": "event", "ts": "2026-12-04T03:10:00Z", "match": "container minecraft died (exit 137, out of memory) token=abc123secret"},
		{"source": "docker-events", "kind": "event", "ts": "2026-12-04T03:12:00Z", "match": "container cloudflared restarted"},
	}}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	w.app.Cfg.Overseer = &config.Overseer{URL: s.URL, Audience: audience, CatchUp: 15}
	w.app.OverseerToken = "ovs_lookup"
	return f
}

// hasTool says whether the helper was offered a tool by that name.
func hasTool(body map[string]any, name string) bool {
	ts, _ := body["tools"].([]any)
	for _, x := range ts {
		if x.(map[string]any)["function"].(map[string]any)["name"] == name {
			return true
		}
	}
	return false
}

func TestTitan_HouseHistoryCatchesUpThenSearches(t *testing.T) {
	w := newWorld(t)
	ov := withOverseer(t, w, "family")
	offered := map[bool]int{}
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		offered[hasTool(body, "house_history")]++
		if out, ok := lastTool(body); ok {
			return 200, text("Found: " + out)
		}
		if !hasTool(body, "house_history") {
			return 200, text("I can't look back.")
		}
		return 200, toolCall("house_history", `{"query":"minecraft crashed","since":"2d"}`)
	}
	_, turn := w.login("wizard").do("POST", "/api/chat", map[string]string{"message": "why did minecraft go down last night?"})
	reply := turn["reply"].(string)
	if !strings.Contains(reply, "out of memory") || !strings.Contains(reply, "cloudflared") {
		t.Fatalf("owner: %q", reply)
	}
	if strings.Contains(reply, "abc123secret") {
		t.Fatal("a secret came through")
	}
	got := ov.got()
	if len(got) != 2 || !strings.HasPrefix(got[0], "POST /api/embed") || !strings.HasPrefix(got[1], "GET /api/search") || !strings.Contains(got[1], "since=48h") {
		t.Fatalf("catch-up first, then search: %v", got)
	}

	// Family: offered, but nothing about a service they can't see.
	_, turn = w.login("kim").do("POST", "/api/chat", map[string]string{"message": "why did minecraft go down?"})
	reply = turn["reply"].(string)
	if !strings.Contains(reply, "out of memory") || strings.Contains(reply, "cloudflared") {
		t.Fatalf("family sees an owner-only service: %q", reply)
	}

	// A friend isn't offered it, and can't call it by name.
	before := offered[true]
	_, turn = w.login("alex").do("POST", "/api/chat", map[string]string{"message": "why did minecraft go down?"})
	if offered[true] != before || turn["reply"] != "I can't look back." {
		t.Fatalf("friend: %v", turn)
	}
	u := userOf(t, w, "alex")
	if _, err := w.app.History(t.Context(), u, "minecraft", ""); err == nil {
		t.Fatal("a friend could look back")
	}
	// Never in the room, even for the owner.
	u = userOf(t, w, "wizard")
	u.Room = true
	if w.app.CanHistory(u) {
		t.Fatal("the room can look back")
	}
	if len(ov.got()) != 4 {
		t.Fatalf("only the owner's and family's turns reach Overseer: %v", ov.got())
	}
}

func TestTitan_HouseHistoryOverseerProblems(t *testing.T) {
	w := newWorld(t)
	ov := withOverseer(t, w, "owner")
	u := userOf(t, w, "wizard")
	// A wrong token says what to do.
	w.app.OverseerToken = "ovs_read"
	if _, err := w.app.History(t.Context(), u, "plex", "7d"); err == nil || !strings.Contains(err.Error(), "token add titan lookup") {
		t.Fatalf("wrong token: %v", err)
	}
	w.app.OverseerToken = "ovs_lookup"
	if _, err := w.app.History(t.Context(), u, "plex", "forever"); err == nil {
		t.Fatal("since=forever accepted")
	}
	// Search only.
	w.app.Cfg.Overseer.CatchUp = -1
	ov.hits = nil
	out, err := w.app.History(t.Context(), u, "plex", "6h")
	if err != nil || !strings.Contains(out, "Nothing in Overseer") {
		t.Fatalf("%q %v", out, err)
	}
	if got := ov.got(); len(got) != 1 || !strings.HasPrefix(got[0], "GET /api/search") {
		t.Fatalf("no catch-up asked: %v", got)
	}
}

func TestConfig_Overseer(t *testing.T) {
	c, err := config.Parse([]byte("overseer: {url: http://overseer:8099}\n"))
	if err != nil || c.Overseer.TokenEnv != "TITAN_OVERSEER_TOKEN" || c.Overseer.Audience != config.Owner || c.Overseer.CatchUp != 15 {
		t.Fatalf("defaults: %+v %v", c.Overseer, err)
	}
	for _, bad := range []string{"overseer: {}", "overseer: {url: x, audience: room}", "overseer: {url: x, catch_up_seconds: 600}"} {
		if _, err := config.Parse([]byte(bad)); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
