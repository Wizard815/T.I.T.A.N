package checks

// Why a film or show someone asked for isn't on Plex. It walks the same
// path the request does: is it in Radarr/Sonarr, is it out, is it watched
// for, and what does an interactive search find. Read only: a search grabs
// nothing.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/config"
)

const (
	searchTimeout = 90 * time.Second // indexers are slow
	searchKeep    = 10 * time.Minute // don't hammer them when asked twice
)

type searched struct {
	at   time.Time
	says string
}

// splitTitle turns "Werwulf (2026)" into "werwulf" and 2026. A title that is
// only a year ("1917") stays a title.
func splitTitle(s string) (string, int) {
	f := strings.Fields(notWord.ReplaceAllString(strings.ToLower(s), " "))
	year := 0
	if n := len(f); n > 1 {
		if y, err := strconv.Atoi(f[n-1]); err == nil && y >= 1900 && y < 2100 {
			year, f = y, f[:n-1]
		}
	}
	return strings.Join(f, " "), year
}

var notWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// titleScore says how well a name fits what was asked: 0 not at all.
func titleScore(want string, wantYear int, name string, year int) int {
	got, _ := splitTitle(name)
	s := 0
	switch {
	case got == "" || want == "":
		return 0
	case got == want:
		s = 4
	case len(want) >= 4 && strings.Contains(" "+got+" ", " "+want+" "):
		s = 2
	default:
		return 0
	}
	if wantYear != 0 && year != 0 {
		if year != wantYear {
			return s - 1
		}
		s++
	}
	return s
}

type arrItem struct {
	ID              int    `json:"id"`
	Title           string `json:"title"`
	Year            int    `json:"year"`
	Monitored       bool   `json:"monitored"`
	HasFile         bool   `json:"hasFile"`
	IsAvailable     bool   `json:"isAvailable"`
	InCinemas       string `json:"inCinemas"`
	DigitalRelease  string `json:"digitalRelease"`
	PhysicalRelease string `json:"physicalRelease"`
}

type arrEpisode struct {
	ID        int    `json:"id"`
	Season    int    `json:"seasonNumber"`
	Number    int    `json:"episodeNumber"`
	Monitored bool   `json:"monitored"`
	HasFile   bool   `json:"hasFile"`
	AirDate   string `json:"airDateUtc"`
}

// why answers for one title. It always returns a sentence.
func (r *Runner) why(ctx context.Context, p *config.Pipeline, title string) string {
	want, year := splitTitle(title)
	var best arrItem
	var bestSrc *config.Source
	score := 0
	var failed []string
	for _, a := range []struct {
		src        *config.Source
		name, path string
	}{{p.Radarr, "Radarr", "/api/v3/movie"}, {p.Sonarr, "Sonarr", "/api/v3/series"}} {
		if a.src == nil {
			continue
		}
		var items []arrItem
		if err := r.arrGet(ctx, a.src, a.path, &items); err != nil {
			failed = append(failed, a.name)
			continue
		}
		for _, it := range items {
			if s := titleScore(want, year, it.Title, it.Year); s > score || (s == score && s > 0 && it.Year > best.Year) {
				best, bestSrc, score = it, a.src, s
			}
		}
	}
	// A near miss (another year, a longer name) loses to an exact match in Seerr.
	if score < 4 {
		if says, exact := r.seerrWhy(ctx, p.Seerr, want, year); exact || (score == 0 && says != "") {
			return says
		}
	}
	if score == 0 {
		if len(failed) > 0 {
			return "I couldn't check: " + strings.Join(failed, " and ") + " isn't answering."
		}
		return "I can't find it among the requests, films or shows, so it may never have been asked for. Check the spelling, or ask for it on the Requests page."
	}
	name := best.Title
	if best.Year > 0 {
		name = fmt.Sprintf("%s (%d)", best.Title, best.Year)
	}
	if bestSrc == p.Radarr {
		return r.movieWhy(ctx, bestSrc, best, name)
	}
	return r.showWhy(ctx, bestSrc, best, name)
}

func (r *Runner) movieWhy(ctx context.Context, src *config.Source, m arrItem, name string) string {
	switch {
	case m.HasFile:
		return name + " has already been downloaded. If Plex doesn't show it, Plex may still need to scan it; that's the owner's to check."
	case !m.Monitored:
		return name + " is in Radarr but not being watched for, so nothing will download until the owner turns that on."
	case !m.IsAvailable:
		s := name + " isn't out to download yet."
		for _, d := range []struct{ what, at string }{{"Digital release", m.DigitalRelease}, {"Disc release", m.PhysicalRelease}, {"In cinemas", m.InCinemas}} {
			if t, err := time.Parse(time.RFC3339, d.at); err == nil {
				return s + " " + d.what + ": " + t.Format("2 January 2006") + "."
			}
		}
		return s + " It has no home release date."
	}
	return r.search(ctx, src, "movieId="+strconv.Itoa(m.ID), name)
}

func (r *Runner) showWhy(ctx context.Context, src *config.Source, s arrItem, name string) string {
	var eps []arrEpisode
	if err := r.arrGet(ctx, src, "/api/v3/episode?seriesId="+strconv.Itoa(s.ID), &eps); err != nil {
		return "I couldn't check " + name + ": Sonarr isn't answering."
	}
	var missing []arrEpisode
	have, ignored := 0, 0
	next := time.Time{}
	for _, e := range eps {
		if e.Season == 0 { // specials
			continue
		}
		at, err := time.Parse(time.RFC3339, e.AirDate)
		switch {
		case e.HasFile:
			have++
		case err != nil || at.After(time.Now()):
			if err == nil && (next.IsZero() || at.Before(next)) {
				next = at
			}
		case !e.Monitored || !s.Monitored:
			ignored++
		default:
			missing = append(missing, e)
		}
	}
	if len(missing) == 0 {
		switch {
		case ignored > 0:
			return fmt.Sprintf("%s has %d aired episodes that aren't being watched for, so they won't download until the owner turns that on.", name, ignored)
		case !next.IsZero():
			return fmt.Sprintf("%s has every episode that's out (%d). The next one airs %s.", name, have, next.Format("2 January 2006"))
		case have > 0:
			return name + " has already been downloaded. If Plex doesn't show it, Plex may still need to scan it; that's the owner's to check."
		}
		return name + " has no episodes out yet."
	}
	sort.Slice(missing, func(i, j int) bool {
		a, b := missing[i], missing[j]
		return a.Season > b.Season || (a.Season == b.Season && a.Number > b.Number)
	})
	e := missing[0] // the newest is what people wait for
	ep := fmt.Sprintf("%s S%dE%d", name, e.Season, e.Number)
	says := r.search(ctx, src, "episodeId="+strconv.Itoa(e.ID), ep)
	if len(missing) > 1 {
		says += fmt.Sprintf(" (%d aired episodes are missing; I searched for the newest.)", len(missing))
	}
	return says
}

type release struct {
	Title      string            `json:"title"`
	Rejected   bool              `json:"rejected"`
	Rejections []json.RawMessage `json:"rejections"`
	Quality    struct {
		Quality struct{ Name, Source string } `json:"quality"`
	} `json:"quality"`
}

func (rel release) reasons() []string {
	var out []string
	for _, raw := range rel.Rejections {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			var o struct{ Reason string }
			json.Unmarshal(raw, &o)
			s = o.Reason
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

var (
	camQualities = []string{"cam", "telesync", "telecine", "workprint", "dvdscr", "regional"}
	camName      = regexp.MustCompile(`(?i)\b(cam|camrip|hdcam|hdts|telesync|tsrip|hdtc|telecine|dvdscr|screener|workprint)\b`)
	otherFilm    = regexp.MustCompile(`(?i)unknown (movie|series)|wrong (movie|series|season|episode)|unable to (identify|parse)`)
)

// cam is a copy filmed or lifted before a proper release.
func (rel release) cam() bool {
	q := rel.Quality.Quality
	if slices.Contains(camQualities, strings.ToLower(q.Name)) || slices.Contains(camQualities, strings.ToLower(q.Source)) {
		return true
	}
	return (q.Name == "" || strings.EqualFold(q.Name, "Unknown")) && camName.MatchString(rel.Title)
}

// search runs an interactive search and says what came of it.
func (r *Runner) search(ctx context.Context, src *config.Source, query, name string) string {
	k := src.URL + "?" + query
	r.searchMu.Lock()
	defer r.searchMu.Unlock() // one search at a time
	if v, ok := r.searches[k]; ok && time.Since(v.at) < searchKeep {
		return v.says
	}
	var found []release
	if err := r.arrGet(ctx, src, "/api/v3/release?"+query, &found); err != nil {
		return name + " is wanted but not downloaded, and the search for copies didn't answer. Try again in a few minutes."
	}
	says := verdict(name, found)
	if r.searches == nil {
		r.searches = map[string]searched{}
	}
	r.searches[k] = searched{time.Now(), says}
	return says
}

func verdict(name string, found []release) string {
	var cams, good int
	reasons := map[string]int{}
	var real []release
	for _, rel := range found {
		if slices.ContainsFunc(rel.reasons(), otherFilm.MatchString) {
			continue // a search hit for something else
		}
		real = append(real, rel)
		switch {
		case rel.cam():
			cams++
		case !rel.Rejected:
			good++
		default:
			for _, why := range rel.reasons() {
				reasons[why]++
			}
		}
	}
	switch {
	case len(real) == 0:
		return "No copies of " + name + " can be found anywhere yet. It will download by itself once one turns up."
	case cams == len(real):
		return fmt.Sprintf("The only copies of %s out there are cam quality (%d found: filmed in a cinema or similar), so none is downloaded. It will come by itself once a proper copy is released.", name, cams)
	case good > 0:
		return fmt.Sprintf("There are %d good copies of %s available that haven't been picked up yet. The owner can grab one in Radarr/Sonarr.", good, name)
	}
	top := make([]string, 0, len(reasons))
	for why := range reasons {
		top = append(top, why)
	}
	sort.Slice(top, func(i, j int) bool {
		return reasons[top[i]] > reasons[top[j]] || (reasons[top[i]] == reasons[top[j]] && top[i] < top[j])
	})
	s := fmt.Sprintf("%d copies of %s were found but none passes the download rules", len(real), name)
	if cams > 0 {
		s += fmt.Sprintf(" (%d are cam quality)", cams)
	}
	if len(top) > 2 {
		top = top[:2]
	}
	if len(top) > 0 {
		s += ". Main reasons: " + strings.Join(top, "; ")
	}
	return s + "."
}

// seerrWhy looks the title up among requests. exact says the title (and
// year) matched and Seerr alone explains it.
func (r *Runner) seerrWhy(ctx context.Context, src *config.Source, want string, year int) (string, bool) {
	if src == nil {
		return "", false
	}
	var v struct {
		Results []struct {
			Title, Name, ReleaseDate, FirstAirDate string
			MediaInfo                              *struct {
				Status   int
				Requests []struct{ Status int }
			}
		} `json:"results"`
	}
	// Seerr refuses "+" for a space.
	if err := r.arrGet(ctx, src, "/api/v1/search?query="+url.PathEscape(want), &v); err != nil {
		return "", false
	}
	for _, it := range v.Results {
		date := firstNonEmpty(it.ReleaseDate, it.FirstAirDate)
		y := 0
		if len(date) >= 4 {
			y, _ = strconv.Atoi(date[:4])
		}
		name := firstNonEmpty(it.Title, it.Name)
		if s := titleScore(want, year, name, y); s < 4 {
			continue
		}
		if y > 0 {
			name = fmt.Sprintf("%s (%d)", name, y)
		}
		m := it.MediaInfo
		if m == nil || (len(m.Requests) == 0 && m.Status < 2) {
			return name + " hasn't been requested yet. It can be asked for on the Requests page.", true
		}
		if m.Status == 5 {
			return name + " is marked as available, so it should be on Plex.", true
		}
		for _, q := range m.Requests {
			if q.Status == 1 {
				return name + " was requested but is still waiting for approval.", true
			}
		}
		if len(m.Requests) > 0 && !slices.ContainsFunc(m.Requests, func(q struct{ Status int }) bool { return q.Status != 3 }) {
			return "The request for " + name + " was declined.", true
		}
		return "", false // approved: Radarr/Sonarr know more
	}
	return "", false
}

// arrGet reads from Seerr, Radarr or Sonarr. Whole libraries are big.
func (r *Runner) arrGet(ctx context.Context, src *config.Source, path string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(src.URL, "/")+path, nil)
	if err != nil {
		return err
	}
	for k, val := range key("X-Api-Key", src.KeyEnv) {
		req.Header.Set(k, val)
	}
	hc := *r.HTTP
	hc.Timeout = 0 // the board's 30s cuts a search off; ctx bounds it
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("not answering (%s)", shortErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("answered %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(v)
}
