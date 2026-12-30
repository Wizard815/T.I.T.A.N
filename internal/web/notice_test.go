package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/wizard815/titan/internal/db"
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

func TestTitan_NoticesStayOffOwnerTablets(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.app.DB.AddNote(ctx, "notice", "Upstream", "news"); err != nil {
		t.Fatal(err)
	}
	count := func(c *client) (n int) {
		// The activity panel shows the inbox too.
		_, act := c.do("GET", "/api/activity", nil)
		items, _ := act["items"].([]any)
		feed := 0
		for _, i := range items {
			if strings.HasPrefix(i.(map[string]any)["text"].(string), "notice: ") {
				feed++
			}
		}
		req, _ := http.NewRequest("GET", w.srv.URL+"/api/owner/inbox", nil)
		resp, err := c.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var notes []db.Note
		if err := json.NewDecoder(resp.Body).Decode(&notes); err != nil {
			t.Fatal(err)
		}
		for _, x := range notes {
			if x.Kind == "notice" {
				n++
			}
		}
		if n != feed {
			t.Fatalf("inbox has %d notices, activity has %d", n, feed)
		}
		return n
	}
	wiz := w.login("wizard")
	if count(wiz) != 1 {
		t.Fatal("the owner should see it")
	}
	w.app.Devices = &Devices{list: []Device{{Name: "wizard", Role: "owner"}}}
	if count(wiz) != 0 {
		t.Fatal("a device account saw a notice")
	}
}
