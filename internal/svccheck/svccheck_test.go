package svccheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fake answers fixed JSON by path (no query) and checks a header.
func fake(t *testing.T, header, want string, routes map[string]any) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if code, isCode := v.(int); isCode {
			w.WriteHeader(code)
			return
		}
		if header != "" && r.Header.Get(header) != want && r.URL.Path != "/health" && r.URL.Path != "/identity" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(s.Close)
	return s
}

func st(id, state string, attrs ...any) map[string]any {
	a := map[string]any{}
	for i := 0; i+1 < len(attrs); i += 2 {
		a[attrs[i].(string)] = attrs[i+1]
	}
	return map[string]any{"entity_id": id, "state": state, "attributes": a}
}

var haStates = []any{
	st("light.kitchen", "on"), st("light.porch", "off"), st("light.downstairs", "on", "entity_id", []string{"light.kitchen"}),
	st("camera.garage", "unavailable", "friendly_name", "Garage"), st("camera.door", "idle"),
	st("sensor.shed_temp", "unavailable"), st("switch.shed", "unavailable"), st("button.restart", "unknown"),
	st("update.home_assistant_core_update", "on", "friendly_name", "Home Assistant Core"),
	st("sensor.office_co2", "1250", "device_class", "carbon_dioxide"), st("sensor.lounge_co2", "600", "device_class", "carbon_dioxide"),
	st("sensor.office_pm25", "4", "device_class", "pm25"),
	st("binary_sensor.hall_motion", "off", "device_class", "motion", "friendly_name", "Hall Motion"),
}

func TestTitan_CheckHomeAssistant(t *testing.T) {
	s := fake(t, "Authorization", "Bearer tok", map[string]any{
		"/api/config": map[string]any{"version": "2026.11.3", "state": "RUNNING"},
		"/api/states": haStates,
	})
	ctx := context.Background()
	r := HomeAssistant{URL: s.URL, Token: "tok"}.Check(ctx, s.Client())
	if r.State != Warn || !strings.Contains(r.Summary, "1 of 2 cameras down") || !strings.Contains(r.Summary, "2 unavailable") {
		t.Fatalf("camera down should warn: %s", r.Line())
	}
	if !strings.Contains(strings.Join(r.Lines, "\n"), "Cameras down: Garage") || !strings.Contains(strings.Join(r.Lines, "\n"), "1 update waiting: Home Assistant Core") {
		t.Fatalf("lines: %q", r.Lines)
	}
	// Cameras off, the shed ignored, and two unavailable is CRIT.
	r = HomeAssistant{URL: s.URL, Token: "tok", Cameras: &Limit{}, Unavailable: &Limit{Warn: 1, Crit: 2}}.Check(ctx, s.Client())
	if r.State != Crit {
		t.Fatalf("2 unavailable should be CRIT: %s", r.Line())
	}
	r = HomeAssistant{URL: s.URL, Token: "tok", Cameras: &Limit{}, Unavailable: &Limit{Warn: 1}, Ignore: []string{"switch", "sensor.shed_temp"}}.Check(ctx, s.Client())
	if r.State != OK {
		t.Fatalf("ignored entities still counted: %s", r.Line())
	}
	// A bad token says what to do.
	r = HomeAssistant{URL: s.URL, Token: "nope"}.Check(ctx, s.Client())
	if r.State != Crit || !strings.Contains(r.Summary, "long-lived token") {
		t.Fatalf("bad token: %s", r.Line())
	}
	// Starting up is CRIT.
	s2 := fake(t, "", "", map[string]any{"/api/config": map[string]any{"version": "x", "state": "NOT_RUNNING"}, "/api/states": []any{}})
	if r := (HomeAssistant{URL: s2.URL, Token: "t"}).Check(ctx, s2.Client()); r.State != Crit || !strings.Contains(r.Summary, "not running") {
		t.Fatalf("not running: %s", r.Line())
	}
}

func TestTitan_CheckHouse(t *testing.T) {
	now := time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC)
	s := fake(t, "Authorization", "Bearer tok", map[string]any{
		"/api/states": haStates,
		"/api/history/period/2026-12-04T19:00:00Z": [][]map[string]any{{
			{"entity_id": "binary_sensor.hall_motion", "state": "off"}, {"state": "on"}, {"state": "off"}, {"state": "on"},
		}},
	})
	r := House{URL: s.URL, Token: "tok", Now: func() time.Time { return now }}.Check(context.Background(), s.Client())
	if r.State != Warn || !strings.Contains(r.Summary, "2 of 3 lights on") && !strings.Contains(r.Summary, "1 of 2 lights on") {
		t.Fatalf("house: %s", r.Line())
	}
	if !strings.Contains(r.Summary, "CO2 1250 ppm (high)") {
		t.Fatalf("air: %s", r.Summary)
	}
	if got := strings.Join(r.Lines, "\n"); !strings.Contains(got, "2 motion events in the last 60 min, most in Hall (2)") {
		t.Fatalf("motion: %q", r.Lines)
	}
}

func TestTitan_CheckPlex(t *testing.T) {
	s := fake(t, "X-Plex-Token", "pt", map[string]any{
		"/identity": map[string]any{"MediaContainer": map[string]any{"version": "1.41.2"}},
		"/status/sessions": map[string]any{"MediaContainer": map[string]any{"Metadata": []any{
			map[string]any{"User": map[string]any{"title": "kid"}, "TranscodeSession": map[string]any{"videoDecision": "transcode"}},
			map[string]any{"User": map[string]any{"title": "parent"}},
		}}},
		"/library/sections":       map[string]any{"MediaContainer": map[string]any{"Directory": []any{map[string]any{"key": "1", "title": "Movies"}, map[string]any{"key": "2", "title": "TV Shows"}}}},
		"/library/sections/1/all": map[string]any{"MediaContainer": map[string]any{"size": 0, "totalSize": 812}},
		"/library/sections/2/all": 500,
	})
	ctx := context.Background()
	r := Plex{URL: s.URL, Token: "pt", Transcodes: &Limit{Warn: 1}}.Check(ctx, s.Client())
	if r.State != Warn || r.Summary != "Plex 1.41.2: 2 streams playing, 1 converting" {
		t.Fatalf("plex: %s", r.Line())
	}
	if strings.Contains(r.Line(), "kid") || strings.Contains(r.Line(), "parent") {
		t.Fatalf("names of who is watching leaked: %s", r.Line())
	}
	if got := strings.Join(r.Lines, "\n"); !strings.Contains(got, "Libraries: Movies 812") || !strings.Contains(got, "Couldn't count: TV Shows") {
		t.Fatalf("libraries: %q", r.Lines)
	}
	if !strings.Contains(r.Line(), "library_movies=812") {
		t.Fatalf("metrics: %s", r.Line())
	}
	r = Plex{URL: s.URL, Token: "bad"}.Check(ctx, s.Client())
	if r.State != Crit || !strings.Contains(r.Summary, "turned the token down") {
		t.Fatalf("bad token: %s", r.Line())
	}
	r = Plex{URL: "http://127.0.0.1:1", Token: "x"}.Check(ctx, nil)
	if r.State != Crit || !strings.HasPrefix(r.Summary, "Plex isn't answering") {
		t.Fatalf("down: %s", r.Line())
	}
}

func TestTitan_CheckHermes(t *testing.T) {
	now := time.Date(2026, 12, 4, 20, 0, 0, 0, time.UTC)
	detail := map[string]any{
		"status": "degraded", "gateway_state": "running", "active_agents": 1,
		"readiness": map[string]any{"checks": map[string]any{
			"state_db": map[string]any{"status": "ok"},
			"disk":     map[string]any{"status": "degraded", "used_percent": 93.5},
		}},
		"platforms": map[string]any{
			"api_server": map[string]any{"state": "connected"},
			"mattermost": map[string]any{"state": "disconnected"},
		},
		"metrics_today": map[string]any{"requests": 12, "tokens": 3400, "latency_p95_ms": 900},
		"updated_at":    "2026-12-04T19:59:30Z",
	}
	jobs := map[string]any{"jobs": []any{
		map[string]any{"name": "morning digest", "enabled": true, "last_status": "ok"},
		map[string]any{"name": "backup notes", "enabled": true, "last_status": "error", "failure_streak": 2},
	}}
	s := fake(t, "Authorization", "Bearer k", map[string]any{
		"/health": map[string]any{"status": "ok", "version": "0.9.1"}, "/health/detailed": detail, "/api/jobs": jobs,
	})
	ctx := context.Background()
	clock := func() time.Time { return now }

	r := Hermes{URL: s.URL}.Check(ctx, s.Client())
	if r.State != OK || r.Summary != "Hermes 0.9.1 is answering" {
		t.Fatalf("no key: %s", r.Line())
	}
	r = Hermes{URL: s.URL, Key: "k", Now: clock}.Check(ctx, s.Client())
	got := strings.Join(r.Lines, "\n")
	if r.State != Warn || !strings.Contains(r.Summary, "gateway running, 1 of 2 platforms connected") ||
		!strings.Contains(got, "Not connected: mattermost") || !strings.Contains(got, "disk degraded (93.5% used)") ||
		!strings.Contains(got, "1 of 2 scheduled jobs failing: backup notes") {
		t.Fatalf("hermes: %s\n%s", r.Line(), got)
	}
	// Frozen status file.
	r = Hermes{URL: s.URL, Key: "k", Now: func() time.Time { return now.Add(time.Hour) }}.Check(ctx, s.Client())
	if !strings.Contains(strings.Join(r.Lines, "\n"), "may be stuck") {
		t.Fatalf("stale: %q", r.Lines)
	}
	// Gateway stopped is CRIT.
	detail["gateway_state"] = "stopped"
	if r := (Hermes{URL: s.URL, Key: "k", Now: clock}).Check(ctx, s.Client()); r.State != Crit {
		t.Fatalf("stopped gateway: %s", r.Line())
	}
	// Wrong key.
	if r := (Hermes{URL: s.URL, Key: "x", Now: clock}).Check(ctx, s.Client()); r.State != Warn || !strings.Contains(r.Summary, "turned the API key down") {
		t.Fatalf("bad key: %s", r.Line())
	}
}

func TestTitan_CheckLimitAndWorse(t *testing.T) {
	l := Limit{Warn: 2, Crit: 4}
	if l.Of(1) != OK || l.Of(2) != Warn || l.Of(4) != Crit || (Limit{}).Of(99) != OK {
		t.Fatal("limit")
	}
	if Worse(Warn, Unknown) != Unknown || Worse(Unknown, Crit) != Crit || Worse(OK, Warn) != Warn {
		t.Fatal("worse")
	}
	b, _ := json.Marshal(Result{State: Warn})
	if !strings.Contains(string(b), `"state":"WARN"`) {
		t.Fatal(string(b))
	}
}

func TestTitan_CheckHomeAssistantCamerasUpReadsFine(t *testing.T) {
	s := fake(t, "Authorization", "Bearer tok", map[string]any{
		"/api/config": map[string]any{"version": "2026.11.3", "state": "RUNNING"},
		"/api/states": []any{st("camera.garage", "idle"), st("camera.door", "streaming")},
	})
	r := HomeAssistant{URL: s.URL, Token: "tok"}.Check(context.Background(), s.Client())
	if !strings.Contains(r.Summary, "all 2 cameras up") || strings.Contains(r.Summary, "down") {
		t.Fatalf("no camera down should not read like a problem: %s", r.Summary)
	}
}
