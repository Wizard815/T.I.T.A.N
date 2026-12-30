package web

// Notices from backend apps (Upstream Manager's "an upstream has new
// commits"). They go to the owner's inbox only: never the room, the board or
// family. TITAN_NOTICE_TOKEN can do this one thing.

import (
	"context"
	"crypto/subtle"
	"net/http"
	"slices"
	"strings"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/db"
)

// notice takes {title, message, url}, the shape Upstream Manager's webhook
// sends; other fields are ignored.
func (a *App) notice(w http.ResponseWriter, r *http.Request) {
	if a.NoticeToken == "" {
		fail(w, 503, "Notices are off. Set TITAN_NOTICE_TOKEN to turn them on.")
		return
	}
	got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(got), []byte(a.NoticeToken)) != 1 {
		fail(w, 401, "This needs TITAN_NOTICE_TOKEN as a Bearer token.")
		return
	}
	var b struct{ Title, Message, URL string }
	if err := readJSON(r, &b); err != nil {
		fail(w, 400, "Send JSON with title and message.")
		return
	}
	title := clip(strings.Join(strings.Fields(b.Title), " "), 200)
	if title == "" {
		fail(w, 400, "A notice needs a title.")
		return
	}
	text := clip(strings.TrimSpace(b.Message), 2000)
	if u := strings.TrimSpace(b.URL); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
		text = strings.TrimSpace(text + "\n" + clip(u, 300))
	}
	open, err := a.DB.Notes(r.Context())
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	for _, n := range open {
		if n.Kind == "notice" && n.Name == title && n.Text == text {
			writeJSON(w, 200, map[string]bool{"ok": true}) // already waiting
			return
		}
	}
	if err := a.note(r.Context(), "notice", title, text); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// notesFor is the owner's inbox as u may read it. Backend notices are for
// people who run the house, not wall tablets, even one with the owner role.
func (a *App) notesFor(ctx context.Context, u agent.User) ([]db.Note, error) {
	n, err := a.DB.Notes(ctx)
	if a.Devices.Is(u.Name) {
		n = slices.DeleteFunc(n, func(x db.Note) bool { return x.Kind == "notice" })
	}
	return n, err
}

// clip cuts s to at most n bytes without breaking a letter.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
