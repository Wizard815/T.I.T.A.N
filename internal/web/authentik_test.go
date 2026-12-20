package web

import (
	"context"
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
	c, code := visit("X-Authentik-Gate", gate, "X-Authentik-Username", "blake", "X-Authentik-Groups", "authentik Admins|admin")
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
	// The group must reach the account's role: a lower tier opens nothing.
	for _, tc := range []struct {
		user, groups string
		want         int
	}{
		{"blake", "", 401},                 // no house group at all
		{"blake", "household", 401},        // household never opens the owner
		{"blake", "friends|guests", 401},   // nor do friends
		{"sam", "household", 200},          // family account, household tier
		{"sam", "family", 200},             // family account, family tier
		{"sam", "parent", 200},             // FAITH's old role groups still count
		{"sam", "friends", 401},            // family account, friends tier
		{"alex", "guests", 200},            // friend account, guests tier
		{"sam", "constructor|nobody", 401}, // unknown groups count for nothing
	} {
		if _, code := visit("X-Authentik-Gate", gate, "X-Authentik-Username", tc.user, "X-Authentik-Groups", tc.groups); code != tc.want {
			t.Errorf("%s in %q: want %d, got %d", tc.user, tc.groups, tc.want, code)
		}
	}
	w.app.Authentik = auth.Authentik{}
	if _, code := visit("X-Authentik-Gate", "", "X-Authentik-Username", "blake", "X-Authentik-Groups", "admin"); code != 401 {
		t.Fatalf("off when no secret: %d", code)
	}
}

func TestTitan_AuthentikCreatesAccounts(t *testing.T) {
	w := newWorld(t)
	const gate = "gate-secret-0123456789abcdef"
	visit := func(user, groups string) (*client, int) {
		jar, _ := cookiejar.New(nil)
		c := &client{t: t, w: w, c: &http.Client{Jar: jar}}
		req, _ := http.NewRequest("GET", w.srv.URL+"/", nil)
		req.Header.Set("X-Authentik-Gate", gate)
		req.Header.Set("X-Authentik-Username", user)
		req.Header.Set("X-Authentik-Groups", groups)
		resp, err := c.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		code, _ := c.do("GET", "/api/me", nil)
		return c, code
	}

	// Off by default: nobody is made.
	w.app.Authentik = auth.Authentik{Secret: gate}
	if _, code := visit("newfriend", "friends"); code != 401 {
		t.Fatalf("create off: want 401, got %d", code)
	}
	if _, err := w.app.Auth.DB.GetUser(context.Background(), "newfriend"); err == nil {
		t.Fatal("create off made an account")
	}

	w.app.Authentik = auth.Authentik{Secret: gate, Create: true}
	for _, tc := range []struct{ user, groups, role string }{
		{"newfriend", "friends", "friend"},
		{"newguest", "guests", "friend"},
		{"newcousin", "family", "family"},
		{"newadmin", "admin", "family"}, // never owner
	} {
		c, code := visit(tc.user, tc.groups)
		if code != 200 {
			t.Fatalf("%s: want 200, got %d", tc.user, code)
		}
		if _, me := c.do("GET", "/api/me", nil); me["role"] != tc.role {
			t.Fatalf("%s in %s: want role %s, got %v", tc.user, tc.groups, tc.role, me)
		}
	}
	// No house group, a bad name, or no gate: nothing is made.
	for _, user := range []string{"nogroup", "Bad Name!"} {
		groups := "constructor"
		if user != "nogroup" {
			groups = "friends"
		}
		if _, code := visit(user, groups); code != 401 {
			t.Fatalf("%q: want 401, got %d", user, code)
		}
	}
	if _, err := w.app.Auth.DB.GetUser(context.Background(), "nogroup"); err == nil {
		t.Fatal("an account was made with no house group")
	}
	// The made account has no password anyone knows.
	if _, _, err := w.app.Auth.Login(context.Background(), "newfriend", "changeme"); err == nil {
		t.Fatal("made account opened with changeme")
	}
	// A later, lower group still closes it.
	if _, code := visit("newcousin", "friends"); code != 401 {
		t.Fatalf("family account in friends tier: want 401, got %d", code)
	}
}
