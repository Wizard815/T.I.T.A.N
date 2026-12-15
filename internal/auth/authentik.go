package auth

// Authentik header sign-in. The reverse proxy (NPM) asks Authentik about every
// request to a gated host and passes who is signed in as X-authentik-* headers,
// plus a shared secret, X-Authentik-Gate, that only the proxy knows. Headers
// without the right secret are ignored, so another container can't pose as the
// proxy. The account's T.I.T.A.N role is used as it is: Authentik never raises it.

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"
)

// Authentik checks the proxy's headers. Zero value: header sign-in is off.
type Authentik struct {
	Secret string            // TITAN_AUTHENTIK_GATE_SECRET; "" turns it off
	Names  map[string]string // Authentik username -> T.I.T.A.N account (TITAN_AUTHENTIK_USERS); unlisted = same name
}

// ParseNames reads "blake=wizard, madi=madi".
func ParseNames(v string) map[string]string {
	m := map[string]string{}
	for _, p := range strings.Split(v, ",") {
		k, val, ok := strings.Cut(strings.TrimSpace(p), "=")
		if ok && strings.TrimSpace(k) != "" && strings.TrimSpace(val) != "" {
			m[strings.ToLower(strings.TrimSpace(k))] = strings.ToLower(strings.TrimSpace(val))
		}
	}
	return m
}

// Account returns the T.I.T.A.N account name the proxy vouches for, or "".
func (a Authentik) Account(r *http.Request) string {
	if a.Secret == "" {
		return ""
	}
	got := r.Header.Get("X-Authentik-Gate")
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(a.Secret)) != 1 {
		return ""
	}
	u := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Authentik-Username")))
	if u == "" {
		return ""
	}
	if n, ok := a.Names[u]; ok {
		return n
	}
	return u
}

// SessionFor starts a session for an existing account with no password.
// Only for an account the proxy vouched for (Authentik.Account). Locked
// accounts stay locked.
func (a *Auth) SessionFor(ctx context.Context, name string) (string, error) {
	u, err := a.DB.GetUser(ctx, name)
	if err != nil {
		return "", err
	}
	if u.LockedUntil > time.Now().Unix() {
		return "", ErrLocked
	}
	tok := NewToken()
	if err := a.DB.AddSession(ctx, HashToken(tok), u.Name, time.Now().Add(SessionFor)); err != nil {
		return "", err
	}
	return tok, nil
}
