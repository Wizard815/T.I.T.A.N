package web

import (
	"net/http"
	"net/http/cookiejar"
	"testing"

	"github.com/wizard815/titan/internal/auth"
)

func TestTitan_AuthentikHeaderSignIn(t *testing.T) {
	w := newWorld(t)
	const gate = "gate-secret-0123456789abcdef"
	w.app.Authentik = auth.Authentik{Secret: gate, Names: auth.ParseNames("blake=wizard")}

	visit := func(hdr ...string) (*client, int) {
		jar, _ := cookiejar.New(nil)
		c := &client{t: t, w: w, c: &http.Client{Jar: jar}}
		req, _ := http.NewRequest("GET", w.srv.URL+"/", nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := c.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		code, _ := c.do("GET", "/api/me", nil)
		return c, code
	}
	if _, code := visit("X-Authentik-Username", "blake"); code != 401 {
		t.Fatalf("no gate secret: want 401, got %d", code)
	}
	if _, code := visit("X-Authentik-Gate", "nope", "X-Authentik-Username", "blake"); code != 401 {
		t.Fatalf("wrong gate secret: want 401, got %d", code)
	}
	if _, code := visit("X-Authentik-Gate", gate, "X-Authentik-Username", "stranger"); code != 401 {
		t.Fatalf("no T.I.T.A.N account: want 401, got %d", code)
	}
	c, code := visit("X-Authentik-Gate", gate, "X-Authentik-Username", "blake")
	if code != 200 {
		t.Fatalf("mapped owner: want 200, got %d", code)
	}
	if _, me := c.do("GET", "/api/me", nil); me["name"] != "wizard" || me["role"] != "owner" {
		t.Fatalf("blake becomes wizard with his own role: %v", me)
	}
	c, code = visit("X-Authentik-Gate", gate, "X-Authentik-Username", "sam", "X-Authentik-Groups", "admin")
	if _, me := c.do("GET", "/api/me", nil); code != 200 || me["role"] != "family" {
		t.Fatalf("Authentik groups never raise a role: %d %v", code, me)
	}
	w.app.Authentik = auth.Authentik{}
	if _, code := visit("X-Authentik-Gate", "", "X-Authentik-Username", "blake"); code != 401 {
		t.Fatalf("off when no secret: %d", code)
	}
}
