package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestTitan_NoticesGoToTheOwnerInboxOnly(t *testing.T) {
	w := newWorld(t)
	post := func(token, body string) int {
		req, _ := http.NewRequest("POST", w.srv.URL+"/api/hooks/notice", strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	const body = `{"event":"upstream","title":"Upstream: 1 fork has new commits","message":"studio: 3 behind","url":"http://um.local/inventory"}`
	if code := post("notice-token", body); code != 503 {
		t.Fatalf("off without a token: %d", code)
	}
	w.app.NoticeToken, w.app.HookToken = "notice-token", "hook-token"
	for _, bad := range []string{"", "hook-token", "wrong"} {
		if code := post(bad, body); code != 401 {
			t.Fatalf("token %q: %d", bad, code)
		}
	}
	if post("notice-token", body) != 200 || post("notice-token", body) != 200 {
		t.Fatal("notice refused")
	}
	notes, _ := w.app.DB.Notes(context.Background())
	n := 0
	for _, x := range notes {
		if x.Kind == "notice" {
			n++
			if !strings.Contains(x.Text, "studio: 3 behind\nhttp://um.local/inventory") {
				t.Fatalf("text: %q", x.Text)
			}
		}
	}
	if n != 1 {
		t.Fatalf("want one notice, got %d", n)
	}
	// The notice token does nothing else, and family can't read the inbox.
	req, _ := http.NewRequest("GET", w.srv.URL+"/api/hooks/status", nil)
	req.Header.Set("Authorization", "Bearer notice-token")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatalf("notice token read status: %d", resp.StatusCode)
	}
	if code, _ := w.login("sam").do("GET", "/api/owner/inbox", nil); code != 403 {
		t.Fatalf("family read the inbox: %d", code)
	}
}
