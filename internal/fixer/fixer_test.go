package fixer

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type house struct {
	mu       sync.Mutex
	issues   []issue
	comments []string
	pulls    []map[string]any
	testExit int
	bare     string
}

func (h *house) forge(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	p := strings.TrimPrefix(r.URL.Path, "/api/v1/repos/w/t")
	switch {
	case r.Method == "GET" && p == "/issues":
		_ = json.NewEncoder(w).Encode(h.issues)
	case r.Method == "GET":
		_ = json.NewEncoder(w).Encode(h.issues[0])
	case p == "/issues":
		i := issue{Number: len(h.issues) + 1, Title: in["title"].(string), Body: in["body"].(string)}
		h.issues = append(h.issues, i)
		_ = json.NewEncoder(w).Encode(i)
	case p == "/pulls":
		h.pulls = append(h.pulls, in)
		_ = json.NewEncoder(w).Encode(issue{Number: 9})
	default:
		h.comments = append(h.comments, in["body"].(string))
		_, _ = w.Write([]byte("{}"))
	}
}

func (h *house) workshop(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	switch {
	case strings.HasSuffix(r.URL.Path, "/exec"):
		h.mu.Lock()
		defer h.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"exit_code": h.testExit, "output": "--- FAIL: TestX"})
	case r.URL.Path == "/api/runs":
		_, _ = w.Write([]byte(`{"run":{"id":"r1","state":"ready"}}`))
	default:
		_, _ = w.Write([]byte(`{}`))
	}
}

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@b", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@b")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return string(out)
}

// setup makes a bare repo, fake Forgejo and Workshop, and a fake ithaca that
// runs script in the clone.
func setup(t *testing.T, script string) (*Fixer, *house) {
	t.Helper()
	h := &house{bare: filepath.Join(t.TempDir(), "t.git")}
	seed := t.TempDir()
	sh(t, seed, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "a.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sh(t, seed, "add", "-A")
	sh(t, seed, "commit", "-qm", "seed")
	sh(t, seed, "clone", "-q", "--bare", seed, h.bare)
	forge := httptest.NewServer(http.HandlerFunc(h.forge))
	ws := httptest.NewServer(http.HandlerFunc(h.workshop))
	t.Cleanup(func() { forge.Close(); ws.Close() })
	bin := filepath.Join(t.TempDir(), "ithaca")
	full := "#!/bin/sh\ncat >/dev/null\n" + script + "\n"
	if err := os.WriteFile(bin, []byte(full), 0o700); err != nil {
		t.Fatal(err)
	}
	f := New(Config{Secret: "s3cret", ForgeURL: forge.URL, Repo: "w/t", Token: "tok", CloneURL: h.bare,
		WorkshopURL: ws.URL, WorkshopKey: "k", Ithaca: bin, Dir: t.TempDir(), PerDay: 3, TicketsDay: 2, Timeout: time.Minute})
	return f, h
}

const ok = `echo '{"result":"fixed it","room":{"changed":["a.txt"],"pulled":1}}'`

func alert(t *testing.T, f *Fixer, secret, service string, at time.Time) int {
	t.Helper()
	body, _ := json.Marshal(Alert{EventType: "needs_owner", Service: service, Detail: "down at 192.168.1.5", Why: "token=abcd1234efgh"})
	ts := strconv.FormatInt(at.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + string(body)))
	req := httptest.NewRequest("POST", "/hooks/titan", strings.NewReader(string(body)))
	req.Header.Set("X-Webhook-Timestamp", ts)
	req.Header.Set("X-Webhook-Signature-V2", hex.EncodeToString(m.Sum(nil)))
	w := httptest.NewRecorder()
	f.Handler().ServeHTTP(w, req)
	return w.Code
}

func TestFixer_Hook(t *testing.T) {
	f, h := setup(t, ok)
	if c := alert(t, f, "wrong", "plex", time.Now()); c != 401 {
		t.Fatal("bad signature", c)
	}
	if c := alert(t, f, "s3cret", "plex", time.Now().Add(-time.Hour)); c != 401 {
		t.Fatal("old alert", c)
	}
	alert(t, f, "s3cret", "plex", time.Now())
	alert(t, f, "s3cret", "plex", time.Now())
	if len(h.issues) != 1 || len(h.comments) != 1 {
		t.Fatalf("one ticket per service: %d tickets, %d comments", len(h.issues), len(h.comments))
	}
	if b := h.issues[0].Body; strings.Contains(b, "192.168") || strings.Contains(b, "abcd1234") {
		t.Fatal("private text in the ticket:", b)
	}
	alert(t, f, "s3cret", "b", time.Now())
	if c := alert(t, f, "s3cret", "c", time.Now()); c == 200 || len(h.issues) != 2 {
		t.Fatal("daily ticket limit", c, len(h.issues))
	}
}

func branches(t *testing.T, h *house) string { return sh(t, h.bare, "branch", "--list", "fixer/*") }

func TestFixer_Work(t *testing.T) {
	f, h := setup(t, "echo two >> a.txt\n"+ok)
	h.issues = []issue{{Number: 1, Title: "x"}}
	if err := f.Work(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if len(h.pulls) != 1 || branches(t, h) == "" || h.pulls[0]["base"] != "main" || !strings.Contains(h.pulls[0]["body"].(string), "Tests passed") {
		t.Fatalf("no pull request: %v", h.pulls)
	}
	if strings.Contains(sh(t, h.bare, "show", "main:a.txt"), "two") {
		t.Fatal("main must not move")
	}
	h.testExit = 1
	if err := f.Work(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.pulls[1]["body"].(string), "Tests FAILED") {
		t.Fatal("a failed test must say so")
	}
}

func TestFixer_Refuses(t *testing.T) {
	for name, script := range map[string]string{
		"protected":  "echo x > go.mod\n" + ok,
		"secret":     "echo 'password=hunter2222' >> a.txt\n" + ok,
		"address":    "echo 'host 192.168.20.5' >> a.txt\n" + ok,
		"no room":    "echo two >> a.txt\necho '{\"result\":\"done\"}'",
		"not pulled": `echo '{"result":"x","room":{"changed":["a.txt"],"pulled":0}}'`,
		"failed":     `echo '{"is_error":true,"error":"model down","room":{}}'; exit 1`,
	} {
		f, h := setup(t, script)
		h.issues = []issue{{Number: 1, Title: "x"}}
		if err := f.Work(t.Context(), 1); err == nil {
			t.Error(name, "should fail")
		}
		if len(h.pulls) != 0 || branches(t, h) != "" || len(h.comments) != 1 {
			t.Error(name, "no branch, no pull request, one comment:", h.pulls, h.comments)
		}
	}
}

func TestFixer_DailyRuns(t *testing.T) {
	f, h := setup(t, `echo '{"result":"outside the code","room":{}}'`)
	h.issues = []issue{{Number: 1, Title: "x"}}
	for range 4 {
		if err := f.Work(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.comments) != 4 || !strings.Contains(h.comments[3], "limit of 3") {
		t.Fatal(h.comments)
	}
}
