package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/auth"
	"github.com/wizard815/titan/internal/checks"
	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/db"
)

// A deep check's WARN keeps the card up with "needs a look", tells the
// owner once, and never starts triage or a fix.
func TestTitan_DeepCheckWarnNeedsALookButFixesNothing(t *testing.T) {
	var mu sync.Mutex
	failing := false
	hermes := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/health" && r.Header.Get("Authorization") != "Bearer hk" {
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/health":
			json.NewEncoder(w).Encode(map[string]any{"status": "ok", "version": "0.9"})
		case "/health/detailed":
			json.NewEncoder(w).Encode(map[string]any{"gateway_state": "running", "platforms": map[string]any{"mattermost": map[string]any{"state": "connected"}},
				"updated_at": time.Now().UTC().Format(time.RFC3339)})
		case "/api/jobs":
			status := "ok"
			if failing {
				status = "error"
			}
			json.NewEncoder(w).Encode(map[string]any{"jobs": []any{map[string]any{"name": "nightly notes", "enabled": true, "last_status": status}}})
		}
	}))
	t.Cleanup(hermes.Close)
	models := 0
	argos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mu.Lock(); models++; mu.Unlock(); w.WriteHeader(500) }))
	t.Cleanup(argos.Close)
	t.Setenv("TEST_HERMES_KEY", "hk")

	cfg, err := config.Parse([]byte(`
argos: {url: ` + argos.URL + `}
models: {guard: g, agent: a, fallback: f}
hands: {url: http://127.0.0.1:1}
check_every: 1h
services:
  - id: hermes
    name: Hermes box
    audience: family
    check: {hermes: {url: ` + hermes.URL + `, key_env: TEST_HERMES_KEY}}
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	a := &auth.Auth{DB: d}
	a.AddUser(ctx, "wizard", "owner", "password-wizard")
	a.AddUser(ctx, "sam", "family", "password-sam")
	runner := &checks.Runner{Cfg: cfg, DB: d, HTTP: http.DefaultClient}
	app := &App{Cfg: cfg, DB: d, Auth: a, Runner: runner, HTTP: http.DefaultClient, Salt: "s", OwnerName: "Wizard", recheck: time.Millisecond, ModelCalls: &agent.Switch{}}
	runner.OnChange, runner.OnWarn = app.OnChange, app.OnWarn
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(func() { srv.Close(); app.Wait() })
	w := &world{t: t, app: app, srv: srv}
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, w: w, c: &http.Client{Jar: jar}}
	if code, _ := c.do("POST", "/api/login", map[string]string{"name": "sam", "password": "password-sam"}); code != 200 {
		t.Fatal("login")
	}

	runner.Round(ctx)
	card := c.board()["hermes"]
	if card["status"] != "up" || card["warn"] != nil || !strings.Contains(str(card["detail"]), "gateway running, 1 of 1 platforms connected, 1 scheduled job fine") {
		t.Fatalf("healthy: %v", card)
	}

	mu.Lock()
	failing = true
	mu.Unlock()
	runner.Round(ctx)
	runner.Round(ctx)
	card = c.board()["hermes"]
	if card["status"] != "up" || card["warn"] != true || !strings.Contains(strings.Join(strs(card["info"]), "|"), "1 of 1 scheduled jobs failing: nightly notes") {
		t.Fatalf("warn card: %v", card)
	}
	bw := card["beat_warn"].([]any)
	if len(bw) != 3 || bw[0] != false || bw[2] != true {
		t.Fatalf("beat_warn: %v", bw)
	}
	app.Wait()
	notes, _ := d.Notes(ctx)
	var warns []string
	for _, n := range notes {
		if n.Kind == "warn" {
			warns = append(warns, n.Text)
		}
		if n.Kind == "down" {
			t.Fatalf("a WARN isn't down: %v", n)
		}
	}
	if len(warns) != 1 || !strings.HasPrefix(warns[0], "Hermes box needs a look") {
		t.Fatalf("one note for the owner: %v", warns)
	}
	mu.Lock()
	n := models
	mu.Unlock()
	if n != 0 {
		t.Fatalf("a WARN must not start triage (%d model calls)", n)
	}
	ups, _ := d.Updates(ctx, "hermes", 10)
	if len(ups) != 1 || !strings.HasPrefix(ups[0].Text, "Needs a look:") {
		t.Fatalf("updates: %v", ups)
	}

	// Without the key it is still up, and says what it can't see.
	t.Setenv("TEST_HERMES_KEY", "")
	runner.Round(ctx)
	card = c.board()["hermes"]
	if card["status"] != "up" || card["warn"] != nil || card["detail"] != "Hermes 0.9 is answering" {
		t.Fatalf("no key: %v", card)
	}
}

func strs(v any) []string {
	var out []string
	l, _ := v.([]any)
	for _, x := range l {
		out = append(out, str(x))
	}
	return out
}
