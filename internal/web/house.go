package web

// What the owner's chat may read besides the board and A.U.T.O (config
// homelab:): Home Assistant, Argos, Forgejo and Workshop. GETs only, for a
// signed-in owner only, secrets taken out, cut to what a model can read.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/config"
)

// maxRows is how many entities, repos or runs one answer lists.
const maxRows = 40

func (a *App) houseSource(system string) *config.Source {
	h := a.Cfg.Homelab
	if h == nil {
		return nil
	}
	return map[string]*config.Source{"home_assistant": h.HomeAssistant, "argos": h.Argos, "forgejo": h.Forgejo, "workshop": h.Workshop}[system]
}

// Systems names what u may read.
func (a *App) Systems(u agent.User) []string {
	if !a.signedInOwner(u) {
		return nil
	}
	var out []string
	for _, s := range []string{"home_assistant", "argos", "forgejo", "workshop"} {
		if a.houseSource(s) != nil {
			out = append(out, s)
		}
	}
	return out
}

// Read answers about one system.
func (a *App) Read(ctx context.Context, u agent.User, system, query string) (string, error) {
	if !slices.Contains(a.Systems(u), system) {
		return "", errors.New("reading that isn't open to this person")
	}
	src := a.houseSource(system)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	get := func(path string, v any) error {
		return a.houseGet(ctx, src, system, path, v)
	}
	var out string
	var err error
	switch system {
	case "home_assistant":
		out, err = readHA(get, query)
	case "argos":
		out, err = readArgos(get)
	case "forgejo":
		out, err = readForgejo(get, query)
	case "workshop":
		out, err = readWorkshop(get)
	}
	if err != nil {
		return "", err
	}
	return report(out), nil
}

func (a *App) houseGet(ctx context.Context, src *config.Source, system, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(src.URL, "/")+path, nil)
	if err != nil {
		return err
	}
	if k := os.Getenv(src.KeyEnv); src.KeyEnv != "" && k != "" {
		scheme := "Bearer "
		if system == "forgejo" {
			scheme = "token "
		}
		req.Header.Set("Authorization", scheme+k)
	}
	// A redirect could carry the key to another host.
	hc := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if a.HTTP != nil {
		hc.Transport = a.HTTP.Transport
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s isn't answering", system)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s answered %d (check its url and key)", system, resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

type getter func(path string, v any) error

// rows joins up to maxRows lines and says how many were left out.
func rows(head string, l []string) string {
	if len(l) == 0 {
		return head + ": none"
	}
	more := ""
	if len(l) > maxRows {
		more = fmt.Sprintf("\n(and %d more)", len(l)-maxRows)
		l = l[:maxRows]
	}
	return head + ":\n" + strings.Join(l, "\n") + more
}

type haState struct {
	ID    string `json:"entity_id"`
	State string `json:"state"`
	Attr  struct {
		Name  string `json:"friendly_name"`
		Unit  string `json:"unit_of_measurement"`
		Class string `json:"device_class"`
	} `json:"attributes"`
}

var haSummary = regexp.MustCompile(`(?i)\b(low|unavailable|offline|dead|updates?)\b`)

// matches says whether every word is in the entity's id or name.
func matches(s haState, words []string) bool {
	hay := strings.ToLower(s.ID + " " + s.Attr.Name)
	return !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(hay, w) })
}

func readHA(get getter, query string) (string, error) {
	var states []haState
	if err := get("/api/states", &states); err != nil {
		return "", err
	}
	// Models ask in their own words ("low on battery"), not just device
	// names: those get the summary, as does a name that matches nothing.
	var words []string
	if !haSummary.MatchString(query) {
		words = strings.Fields(strings.ToLower(query))
	}
	var found, gone, low, updates []string
	if len(words) > 0 && !slices.ContainsFunc(states, func(s haState) bool { return matches(s, words) }) {
		words = nil
	}
	for _, s := range states {
		line := strings.TrimSpace(fmt.Sprintf("%s (%s): %s %s", s.Attr.Name, s.ID, s.State, s.Attr.Unit))
		if len(words) > 0 {
			if matches(s, words) {
				found = append(found, line)
			}
			continue
		}
		switch {
		case s.State == "unavailable":
			gone = append(gone, line)
		case strings.HasPrefix(s.ID, "update.") && s.State == "on":
			updates = append(updates, line)
		case s.Attr.Class == "battery":
			if n, err := strconv.ParseFloat(s.State, 64); err == nil && n < 20 {
				low = append(low, line)
			}
		}
	}
	if len(words) > 0 {
		return rows("Matching "+query, found), nil
	}
	return rows("Low batteries", low) + "\n" + rows("Updates waiting", updates) + "\n" + rows("Unavailable", gone), nil
}

func readArgos(get getter) (string, error) {
	var v map[string]json.RawMessage
	if err := get("/api/overview", &v); err != nil {
		return "", err
	}
	var b strings.Builder
	// Problems first, so a cut never loses them.
	for _, k := range []string{"problems", "serving", "engine", "pcs", "last_hour"} {
		if v[k] != nil {
			fmt.Fprintf(&b, "%s: %s\n", k, v[k])
		}
	}
	return b.String(), nil
}

var repoName = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)

func readForgejo(get getter, query string) (string, error) {
	query = strings.TrimSpace(query)
	if !repoName.MatchString(query) || strings.Contains(query, "..") {
		var v struct {
			Data []struct {
				Name   string `json:"full_name"`
				PRs    int    `json:"open_pr_counter"`
				Issues int    `json:"open_issues_count"`
			} `json:"data"`
		}
		if err := get("/api/v1/repos/search?limit=50&sort=updated&order=desc&q="+url.QueryEscape(query), &v); err != nil {
			return "", err
		}
		var l []string
		for _, r := range v.Data {
			l = append(l, fmt.Sprintf("%s: %d open pull requests, %d issues", r.Name, r.PRs, r.Issues))
		}
		return rows("Repos, newest change first", l), nil
	}
	var pulls []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
	}
	if err := get("/api/v1/repos/"+query+"/pulls?state=open&limit=30", &pulls); err != nil {
		return "", err
	}
	var l []string
	for _, p := range pulls {
		l = append(l, fmt.Sprintf("#%d %s", p.Number, p.Title))
	}
	out := rows("Open pull requests in "+query, l)
	var tasks struct {
		Runs []struct {
			Name   string `json:"name"`
			Status string `json:"status"`
			Branch string `json:"head_branch"`
		} `json:"workflow_runs"`
	}
	if err := get("/api/v1/repos/"+query+"/actions/tasks?limit=8", &tasks); err != nil {
		return out + "\nBuilds: couldn't read them", nil
	}
	l = nil
	for _, t := range tasks.Runs {
		l = append(l, fmt.Sprintf("%s on %s: %s", t.Name, t.Branch, t.Status))
	}
	return out + "\n" + rows("Latest builds", l), nil
}

func readWorkshop(get getter) (string, error) {
	var v struct {
		Runs []struct {
			ID     string `json:"id"`
			Caller string `json:"caller"`
			Kind   string `json:"kind"`
			State  string `json:"state"`
			Note   string `json:"note"`
			Error  string `json:"error"`
		} `json:"runs"`
	}
	if err := get("/api/runs?limit=20", &v); err != nil {
		return "", err
	}
	var l []string
	for _, r := range v.Runs {
		l = append(l, strings.TrimSpace(fmt.Sprintf("%s %s by %s: %s %s %s", r.Kind, r.ID, r.Caller, r.State, r.Note, r.Error)))
	}
	return rows("Latest Workshop runs", l), nil
}
