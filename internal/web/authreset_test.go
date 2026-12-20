package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wizard815/titan/internal/auth"
)

// fakeAuthentik answers the two calls T.I.T.A.N makes and counts links made.
func fakeAuthentik(t *testing.T, token string) (*httptest.Server, *int32) {
	var made int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(403)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/v3/core/users/":
			users := map[string]string{"blake": `{"pk":1,"username":"blake","is_active":true}`, "sam": `{"pk":7,"username":"sam","is_active":true}`, "alex": `{"pk":9,"username":"alex","is_active":false}`}
			if u, ok := users[r.URL.Query().Get("username")]; ok {
				w.Write([]byte(`{"results":[` + u + `]}`))
				return
			}
			w.Write([]byte(`{"results":[]}`))
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/v3/core/users/") && strings.HasSuffix(r.URL.Path, "/recovery/"):
			atomic.AddInt32(&made, 1)
			w.Write([]byte(`{"link":"https://auth.example/if/flow/recovery/?flow_token=` + strings.Split(r.URL.Path, "/")[5] + `"}`))
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return s, &made
}

func TestTitan_AuthentikResetNeedsOwnersYes(t *testing.T) {
	w := newWorld(t)
	ak, made := fakeAuthentik(t, "ak-token")
	withDevices(t, w)

	sam := w.login("sam")
	// Off until set up: no button, no asking.
	if _, r := sam.do("GET", "/api/me/authentik-reset", nil); r["on"] != false {
		t.Fatalf("off when not set up: %v", r)
	}
	if code, _ := sam.do("POST", "/api/me/authentik-reset", nil); code != 403 {
		t.Fatalf("asking when off: want 403, got %d", code)
	}

	w.app.AuthentikAPI = AuthentikAPI{URL: ak.URL, Token: "ak-token"}
	w.app.Authentik = auth.Authentik{Names: auth.ParseNames("blake=wizard")}
	if code, _ := sam.do("POST", "/api/me/authentik-reset", nil); code != 200 {
		t.Fatalf("sam asks: %d", code)
	}
	if _, r := sam.do("GET", "/api/me/authentik-reset", nil); r["state"] != "waiting" || r["link"] != nil {
		t.Fatalf("waiting, no link yet: %v", r)
	}
	if *made != 0 {
		t.Fatal("a link was made before the owner said Yes")
	}

	// Only owners answer; a family member can't approve their own.
	if code, _ := sam.do("POST", "/api/owner/authentik-resets/sam/answer", map[string]bool{"yes": true}); code != 403 {
		t.Fatalf("sam approves himself: want 403, got %d", code)
	}
	// A tablet with the owner role can't ask or answer.
	tab := w.tablet(ownerKey)
	if code, _ := tab.do("POST", "/api/me/authentik-reset", nil); code != 403 {
		t.Fatalf("tablet asks: want 403, got %d", code)
	}
	if code, _ := tab.do("POST", "/api/owner/authentik-resets/sam/answer", map[string]bool{"yes": true}); code != 403 {
		t.Fatalf("tablet answers: want 403, got %d", code)
	}

	wiz := w.login("wizard")
	_, list := wiz.do("GET", "/api/owner/authentik-resets", nil)
	asks, _ := list["asks"].([]any)
	if len(asks) != 1 || asks[0].(map[string]any)["account"] != "sam" {
		t.Fatalf("owner sees sam waiting: %v", list)
	}
	if code, _ := wiz.do("POST", "/api/owner/authentik-resets/sam/answer", map[string]bool{"yes": true}); code != 200 {
		t.Fatalf("owner says yes: %d", code)
	}
	if *made != 1 {
		t.Fatalf("one link after Yes, got %d", *made)
	}
	// Only sam gets it, and only once.
	if _, r := wiz.do("GET", "/api/me/authentik-reset", nil); r["link"] != nil {
		t.Fatalf("the owner never sees someone else's link: %v", r)
	}
	_, r := sam.do("GET", "/api/me/authentik-reset", nil)
	if r["state"] != "ready" || !strings.Contains(r["link"].(string), "flow_token=7") {
		t.Fatalf("sam gets his own link: %v", r)
	}
	if _, r := sam.do("GET", "/api/me/authentik-reset", nil); r["link"] != nil || r["state"] != "" {
		t.Fatalf("the link shows only once: %v", r)
	}

	// wizard maps to Authentik blake; a turned-off Authentik account gets no link.
	wiz.do("POST", "/api/me/authentik-reset", nil)
	wiz.do("POST", "/api/owner/authentik-resets/wizard/answer", map[string]bool{"yes": true})
	if _, r := wiz.do("GET", "/api/me/authentik-reset", nil); !strings.Contains(r["link"].(string), "flow_token=1") {
		t.Fatalf("wizard's link is blake's account: %v", r)
	}
	alex := w.login("alex")
	alex.do("POST", "/api/me/authentik-reset", nil)
	if code, _ := wiz.do("POST", "/api/owner/authentik-resets/alex/answer", map[string]bool{"yes": true}); code != 502 {
		t.Fatalf("inactive Authentik account: want 502, got %d", code)
	}
	// Declined: no link is made.
	before := *made
	kim := w.login("kim")
	kim.do("POST", "/api/me/authentik-reset", nil)
	wiz.do("POST", "/api/owner/authentik-resets/kim/answer", map[string]bool{"yes": false})
	if _, r := kim.do("GET", "/api/me/authentik-reset", nil); r["state"] != "declined" || r["link"] != nil || *made != before {
		t.Fatalf("declined: %v", r)
	}
	// A wrong token never leaks a link.
	w.app.AuthentikAPI.Token = "wrong"
	sam.do("POST", "/api/me/authentik-reset", nil)
	if code, body := wiz.do("POST", "/api/owner/authentik-resets/sam/answer", map[string]bool{"yes": true}); code != 502 || !strings.Contains(body["error"].(string), "refused") {
		t.Fatalf("wrong token: %d %v", code, body)
	}
}
