package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/config"
)

func TestTitan_ChatHouseReadsAreOwnerOnlyAndReadOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		want := "Bearer k"
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			want = "token k"
		}
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/api/states":
			w.Write([]byte(`[{"entity_id":"sensor.door_battery","state":"8","attributes":{"friendly_name":"Door battery","device_class":"battery","unit_of_measurement":"%"}},
				{"entity_id":"light.hall","state":"unavailable","attributes":{"friendly_name":"Hall light"}}]`))
		case "/api/overview":
			w.Write([]byte(`{"problems":[{"message":"card hot"}],"serving":{"on":true},"callers":["not shown"]}`))
		case "/api/v1/repos/search":
			w.Write([]byte(`{"data":[{"full_name":"w/titan","open_pr_counter":2}]}`))
		case "/api/v1/repos/w/titan/pulls":
			w.Write([]byte(`[{"number":4,"title":"Fix it password=hunter2"}]`))
		case "/api/v1/repos/w/titan/actions/tasks":
			w.Write([]byte(`{"workflow_runs":[{"name":"ci","status":"failure","head_branch":"main"}]}`))
		case "/api/runs":
			w.Write([]byte(`{"runs":[{"id":"r1","caller":"fixer","kind":"job","state":"failed","error":"oom"}]}`))
		case "/elsewhere":
			t.Error("followed a redirect with the key")
		default:
			http.Redirect(w, r, "/elsewhere", 302)
		}
	}))
	defer srv.Close()
	w := newWorld(t)
	t.Setenv("T_HOUSE", "k")
	src := &config.Source{URL: srv.URL, KeyEnv: "T_HOUSE"}
	w.app.Cfg.Homelab = &config.Homelab{HomeAssistant: src, Argos: src, Forgejo: src, Workshop: src}
	ctx := context.Background()
	for _, u := range []agent.User{{Name: "sam", Role: "family"}, {Name: "wizard", Role: "owner", Room: true}, {Name: "gateway:hermes", Role: "owner"}} {
		if s := w.app.Systems(u); len(s) != 0 {
			t.Fatalf("%+v may read %v", u, s)
		}
		if _, err := w.app.Read(ctx, u, "argos", ""); err == nil {
			t.Fatalf("%+v read argos", u)
		}
	}
	owner := agent.User{Name: "wizard", Role: "owner"}
	for _, c := range []struct{ system, query, want, not string }{
		{"home_assistant", "", "Door battery (sensor.door_battery): 8 %", "not shown"},
		{"home_assistant", "hall light", "unavailable", "Door"},
		{"home_assistant", "low on battery", "Door battery", "not shown"},
		{"home_assistant", "batteries", "Low batteries", "not shown"},
		{"argos", "", "card hot", "not shown"},
		{"forgejo", "", "w/titan: 2 open pull requests", "#4"},
		{"forgejo", "w/titan", "ci on main: failure", "hunter2"},
		{"workshop", "", "job r1 by fixer: failed", "not shown"},
	} {
		out, err := w.app.Read(ctx, owner, c.system, c.query)
		if err != nil || !strings.Contains(out, c.want) || strings.Contains(out, c.not) {
			t.Errorf("%s %q: %q %v", c.system, c.query, out, err)
		}
	}
	w.app.Cfg.Homelab.Argos = &config.Source{URL: srv.URL + "/moved", KeyEnv: "T_HOUSE"}
	if _, err := w.app.Read(ctx, owner, "argos", ""); err == nil {
		t.Error("a redirect was followed")
	}
}
