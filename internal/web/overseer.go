package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/redact"
)

// sinceOK is how far back the helper may ask: 30m, 24h, 7d.
var sinceOK = regexp.MustCompile(`^\d{1,3}[mhd]$`)

// CanHistory says whether the helper gets house_history for this person.
// Never in the room: everyone there reads the answer.
func (a *App) CanHistory(u agent.User) bool {
	o := a.Cfg.Overseer
	return o != nil && a.OverseerToken != "" && !u.Room && config.AtLeast(u.Role, o.Audience)
}

// History asks Overseer what happened lately. Overseer embeds what came in
// since its nightly run first (catch-up), so today's data is found by
// meaning too, then searches its house sources. Hits about a service the
// person can't see are left out, and secrets are taken out of the rest.
func (a *App) History(ctx context.Context, u agent.User, query, since string) (string, error) {
	if !a.CanHistory(u) {
		return "", errors.New("looking back through Overseer isn't open to this person")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return "", errors.New("say what to look for")
	}
	if len(query) > 200 {
		query = query[:200]
	}
	since = strings.ToLower(strings.TrimSpace(since))
	if since == "" {
		since = "7d"
	}
	if !sinceOK.MatchString(since) {
		return "", errors.New("since is like 6h, 24h or 7d")
	}
	if d, ok := strings.CutSuffix(since, "d"); ok { // Overseer takes Go durations
		var n int
		fmt.Sscan(d, &n)
		since = fmt.Sprintf("%dh", n*24)
	}
	o := a.Cfg.Overseer
	base := strings.TrimRight(o.URL, "/")
	hc := &http.Client{Timeout: time.Duration(max(o.CatchUp, 0))*time.Second + 30*time.Second}
	if a.HTTP != nil {
		hc.Transport = a.HTTP.Transport
	}
	call := func(method, path string, body any, out any) error {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequestWithContext(ctx, method, base+path, rd)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+a.OverseerToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("Overseer isn't answering: %w", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != 200 {
			var e struct{ Error string }
			json.Unmarshal(b, &e)
			return &overseerErr{code: resp.StatusCode, msg: e.Error}
		}
		return json.Unmarshal(b, out)
	}

	var notes []string
	if o.CatchUp > 0 {
		var cu struct {
			Embedded int `json:"embedded"`
			Waiting  int `json:"waiting"`
		}
		if err := call("POST", "/api/embed", map[string]int{"wait_seconds": o.CatchUp}, &cu); err != nil {
			// Search still works by keywords; say why it may miss things.
			notes = append(notes, "Overseer couldn't bring its index up to date ("+err.Error()+"), so the newest things are found by keyword only.")
		} else if cu.Waiting > 0 {
			notes = append(notes, fmt.Sprintf("Overseer is still indexing %d newer records; the newest are done.", cu.Waiting))
		}
	}
	var res struct {
		Mode string `json:"mode"`
		Data []struct {
			Source string    `json:"source"`
			Kind   string    `json:"kind"`
			TS     time.Time `json:"ts"`
			Text   string    `json:"text"`
			Match  string    `json:"match"`
		} `json:"data"`
	}
	q := url.Values{"q": {query}, "since": {since}, "limit": {"8"}}
	if err := call("GET", "/api/search?"+q.Encode(), nil, &res); err != nil {
		return "", err
	}
	hidden := a.hiddenNames(u)
	var lines []string
	for _, h := range res.Data {
		text := h.Match
		if text == "" {
			text = h.Text
		}
		low := strings.ToLower(text)
		if slicesAny(hidden, func(n string) bool { return strings.Contains(low, n) }) {
			continue
		}
		text = strings.Join(strings.Fields(redact.Line(text)), " ")
		if r := []rune(text); len(r) > 300 {
			text = string(r[:300]) + "…"
		}
		lines = append(lines, fmt.Sprintf("- %s %s/%s: %s", h.TS.Local().Format("Mon Jan 2 15:04"), h.Source, h.Kind, text))
	}
	shown := strings.TrimSpace(since)
	out := "Nothing in Overseer matches that in the last " + shown + "."
	if len(lines) > 0 {
		out = fmt.Sprintf("From Overseer (last %s, by %s):\n%s", shown, res.Mode, strings.Join(lines, "\n"))
	}
	if len(notes) > 0 {
		out += "\n" + strings.Join(notes, " ")
	}
	return out, nil
}

type overseerErr struct {
	code int
	msg  string
}

func (e *overseerErr) Error() string {
	switch e.code {
	case 401, 403:
		return "Overseer refused T.I.T.A.N's token (" + e.msg + "). It needs a lookup token: docker exec overseer /overseer token add titan lookup"
	}
	if e.msg == "" {
		return fmt.Sprintf("Overseer answered %d", e.code)
	}
	return e.msg
}

// hiddenNames are the lower-case ids, names and containers of services
// this person can't see, so history about them isn't passed on. The owner
// sees everything.
func (a *App) hiddenNames(u agent.User) []string {
	if u.Role == config.Owner && !u.Room {
		return nil
	}
	var out []string
	for _, s := range a.Runner.Services() {
		if a.sees(s, u) {
			continue
		}
		for _, n := range []string{s.ID, s.Name, s.Container} {
			if n = strings.ToLower(strings.TrimSpace(n)); len(n) >= 3 {
				out = append(out, n)
			}
		}
	}
	return out
}

func slicesAny(xs []string, f func(string) bool) bool {
	for _, x := range xs {
		if f(x) {
			return true
		}
	}
	return false
}
