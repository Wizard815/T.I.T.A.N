package hands

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A titan-hands on another PC dials home, runs titan's calls through its own
// allowlist and limit, and sends the replies back.
func TestHands_RemoteDialsHomeAndKeepsItsOwnAllowlist(t *testing.T) {
	old := PollWait
	PollWait = 200 * time.Millisecond
	defer func() { PollWait = old }()

	rm, err := NewRemotes(map[string]string{"pc2": "pc2-token-0123456789"})
	if err != nil {
		t.Fatal(err)
	}
	titan := httptest.NewServer(rm.Handler())
	defer titan.Close()
	c := &Client{Remotes: rm}
	ctx := context.Background()

	if _, err := c.DoOn(ctx, "pc2", OpRestart, "llama"); err == nil || !strings.Contains(err.Error(), "isn't connected") {
		t.Fatalf("before it dials in: %v", err)
	}

	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer docker.Close()
	cs, _ := ParseContainers("llama:restart")
	s := &Server{Rules: Rules{Containers: cs, PerHour: 1}, Docker: &http.Client{Transport: rewrite(docker.URL)}}
	dctx, stop := context.WithCancel(ctx)
	defer stop()
	go Dial(dctx, titan.URL, "pc2-token-0123456789", "test", s)

	deadline := time.Now().Add(5 * time.Second)
	for !rm.Status()[0].Online {
		if time.Now().After(deadline) {
			t.Fatal("pc2 never connected")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if st := rm.Status()[0]; st.Name != "pc2" || st.Version != "test" {
		t.Fatalf("status: %+v", st)
	}
	rep, err := c.DoOn(ctx, "pc2", OpRestart, "llama")
	if err != nil || !strings.Contains(rep.Message, "llama restarted") {
		t.Fatalf("restart on pc2: %+v %v", rep, err)
	}
	if _, err := c.DoOn(ctx, "pc2", OpRestart, "llama"); err == nil || !strings.Contains(err.Error(), "too often") {
		t.Fatalf("pc2's own hourly limit: %v", err)
	}
	if _, err := c.DoOn(ctx, "pc2", OpRestart, "postgres"); err == nil || !strings.Contains(err.Error(), "isn't on titan-hands' list") {
		t.Fatalf("pc2's own allowlist: %v", err)
	}
	if _, err := c.DoOn(ctx, "pc3", OpState, "x"); err == nil || !strings.Contains(err.Error(), "no titan-hands called pc3") {
		t.Fatalf("unknown host: %v", err)
	}
}

func TestHands_RemoteRefusesWrongTokens(t *testing.T) {
	rm, _ := NewRemotes(map[string]string{"pc2": "pc2-token-0123456789"})
	srv := httptest.NewServer(rm.Handler())
	defer srv.Close()
	for _, tok := range []string{"", "pc2-token-012345678", "main-hands-token-xyz"} {
		req, _ := http.NewRequest("GET", srv.URL+"/api/hands/poll", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("token %q: %d", tok, resp.StatusCode)
		}
	}
	if rm.Status()[0].Online {
		t.Fatal("a refused poll must not count as connected")
	}
	if _, err := NewRemotes(map[string]string{"pc2": "short"}); err == nil {
		t.Fatal("a short token must be refused")
	}
}
