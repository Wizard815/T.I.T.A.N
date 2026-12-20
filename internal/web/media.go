package web

// The Plex page and the Requests page (config media:). T.I.T.A.N reads
// Tautulli and Seerr with their keys from env and hands the page plain
// data, so no key, Plex token or Seerr login ever reaches a tablet.
//
//   - Plex: what's playing, what was added lately, the libraries and the
//     most watched, like Tautulli's home page. Who is watching shows only
//     to media.names (owner by default); everyone else sees "Someone".
//   - Requests: search Seerr and ask for a film or show. Every ask goes to
//     Seerr as one account (media.requests.seerr_user, the Family one),
//     which has no auto-approve, so it waits for the owner in Seerr. Each
//     T.I.T.A.N account may ask media.requests.per_hour times an hour.
//
// The room never reaches these routes: they need a page session.

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/config"
)

type mediaCache struct {
	mu     sync.Mutex
	vals   map[string]cached
	asks   map[string][]time.Time // account -> when it asked, last hour
	titles map[string]seerrTitle  // "movie/123" -> title and poster
	// reviewMu guards the owner's check list (settings media.review).
	reviewMu sync.Mutex
}

type cached struct {
	at  time.Time
	val any
}

func (c *mediaCache) get(key string, ttl time.Duration) (any, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.vals[key]
	if !ok || time.Since(v.at) > ttl {
		return nil, false
	}
	return v.val, true
}

func (c *mediaCache) put(key string, v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.vals == nil {
		c.vals = map[string]cached{}
	}
	c.vals[key] = cached{time.Now(), v}
}

func (a *App) media() *config.Media { return a.Cfg.Media }

// plexOn and requestsOn say whether this person gets each page.
func (a *App) plexOn(u agent.User) bool {
	m := a.media()
	return m != nil && m.Tautulli != nil && !u.Room && config.AtLeast(u.Role, m.Audience)
}

func (a *App) requestsOn(u agent.User) bool {
	m := a.media()
	return m != nil && m.Seerr != nil && m.Requests != nil && !u.Room && (config.AtLeast(u.Role, m.Requests.Audience) || a.approver(u))
}

// approver: owners, and the accounts in media.requests.approvers. Never a
// device unless it has the owner role (the Household tablet), never the room.
func (a *App) approver(u agent.User) bool {
	m := a.media()
	if m == nil || m.Requests == nil || u.Room {
		return false
	}
	if u.Role == config.Owner {
		return true
	}
	if a.Devices.Is(u.Name) {
		return false
	}
	for _, ap := range a.approvers(context.Background()) {
		if ap.Account != "" && strings.EqualFold(ap.Account, u.Name) {
			return true
		}
	}
	return false
}

// Approver is one Seerr user an owner ticked on the Requests page, and the
// T.I.T.A.N account they sign in with.
type Approver struct {
	SeerrID int    `json:"seerr_id"`
	Account string `json:"account"`
}

const settingApprovers = "media.approvers"

func (a *App) approvers(ctx context.Context) []Approver {
	v, ok, err := a.DB.Setting(ctx, settingApprovers)
	if err != nil || !ok {
		return nil
	}
	var out []Approver
	json.Unmarshal([]byte(v), &out)
	return out
}

type seerrUser struct {
	ID           int    `json:"id"`
	DisplayName  string `json:"displayName"`
	Username     string `json:"username"`
	PlexUsername string `json:"plexUsername"`
	Email        string `json:"email"`
	Permissions  int    `json:"permissions"`
}

// Seerr permission bits: admin 2, manage requests 16.
func (s seerrUser) managesAll() bool { return s.Permissions&(2|16) != 0 }

func (s seerrUser) names() []string {
	n := []string{s.Username, s.PlexUsername, s.DisplayName}
	if at := strings.IndexByte(s.Email, '@'); at > 0 {
		n = append(n, s.Email[:at])
	}
	return n
}

// approversGet: GET /api/owner/media/approvers. Every Seerr user, whether
// they're ticked, and which T.I.T.A.N account they'd answer with.
func (a *App) approversGet(w http.ResponseWriter, r *http.Request) {
	m := a.media()
	if m == nil || m.Requests == nil || m.Seerr == nil {
		fail(w, 404, "Requests aren't set up. Add media.requests to titan.yaml.")
		return
	}
	var res struct {
		Results []seerrUser `json:"results"`
	}
	if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "GET", "/api/v1/user?take=200&skip=0&sort=displayname", nil, &res); err != nil {
		seerrFail(w, err)
		return
	}
	accounts := map[string]bool{}
	if us, err := a.DB.Users(r.Context()); err == nil {
		for _, u := range us {
			if !a.Devices.Is(u.Name) {
				accounts[strings.ToLower(u.Name)] = true
			}
		}
	}
	saved := map[int]string{}
	for _, ap := range a.approvers(r.Context()) {
		saved[ap.SeerrID] = ap.Account
	}
	rows := []map[string]any{}
	for _, su := range res.Results {
		acct, ticked := saved[su.ID]
		if acct == "" {
			for _, n := range su.names() {
				if n = strings.ToLower(strings.TrimSpace(n)); accounts[n] {
					acct = n
					break
				}
			}
		}
		rows = append(rows, map[string]any{
			"seerr_id": su.ID, "name": firstOf(su.DisplayName, su.PlexUsername, su.Username, su.Email),
			"ticked": ticked, "account": acct, "account_exists": accounts[strings.ToLower(acct)],
			"family": su.ID == m.Requests.SeerrUser, "manages_all_in_seerr": su.managesAll(),
		})
	}
	writeJSON(w, 200, map[string]any{"users": rows, "family_id": m.Requests.SeerrUser, "can_edit": !a.Devices.Is(userFrom(r).Name)})
}

// approversPut: PUT /api/owner/media/approvers {approvers: [{seerr_id, account}]}
func (a *App) approversPut(w http.ResponseWriter, r *http.Request) {
	m := a.media()
	if m == nil || m.Requests == nil {
		fail(w, 404, "Requests aren't set up. Add media.requests to titan.yaml.")
		return
	}
	if a.Devices.Is(userFrom(r).Name) {
		fail(w, 403, "A tablet can't change who approves. Do it on your own phone or computer.")
		return
	}
	var b struct {
		Approvers []Approver `json:"approvers"`
	}
	if readJSON(r, &b) != nil || len(b.Approvers) > 100 {
		fail(w, 400, "Send the list of approvers.")
		return
	}
	out := []Approver{}
	for _, ap := range b.Approvers {
		ap.Account = strings.ToLower(strings.TrimSpace(ap.Account))
		if ap.SeerrID < 1 || ap.SeerrID == m.Requests.SeerrUser {
			fail(w, 400, "The Family account can't approve its own asks.")
			return
		}
		if ap.Account == "" {
			fail(w, 400, fmt.Sprintf("Seerr user %d needs the T.I.T.A.N account they sign in with.", ap.SeerrID))
			return
		}
		if a.Devices.Is(ap.Account) {
			fail(w, 400, "A tablet can't be an approver. Pick the person's own account.")
			return
		}
		out = append(out, ap)
	}
	v, _ := json.Marshal(out)
	if err := a.DB.SetSetting(r.Context(), settingApprovers, string(v)); err != nil {
		fail(w, 500, "Couldn't save: "+err.Error())
		return
	}
	slog.Info("media approvers changed", "by", userFrom(r).Name, "count", len(out))
	writeJSON(w, 200, map[string]any{"ok": true, "approvers": out})
}

func (a *App) seesNames(u agent.User) bool {
	m := a.media()
	return m != nil && m.Names != "off" && config.AtLeast(u.Role, m.Names)
}

func (a *App) mediaHTTP() *http.Client {
	if a.HTTP != nil {
		return a.HTTP
	}
	return http.DefaultClient
}

// ---- Tautulli ----

func (a *App) tautulli(ctx context.Context, cmd string, args url.Values, out any) error {
	src := a.media().Tautulli
	q := url.Values{}
	for k, v := range args {
		q[k] = v
	}
	q.Set("cmd", cmd)
	q.Set("apikey", os.Getenv(src.KeyEnv))
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(src.URL, "/")+"/api/v2?"+q.Encode(), nil)
	resp, err := a.mediaHTTP().Do(req)
	if err != nil {
		return fmt.Errorf("Tautulli isn't answering")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("Tautulli said %d", resp.StatusCode)
	}
	var env struct {
		Response struct {
			Result  string          `json:"result"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"response"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&env); err != nil {
		return fmt.Errorf("Tautulli sent something T.I.T.A.N can't read")
	}
	if env.Response.Result != "" && env.Response.Result != "success" {
		return fmt.Errorf("Tautulli said: %s", env.Response.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Response.Data, out)
}

// flex reads Tautulli's numbers, which come as numbers or strings.
type flex string

func (f *flex) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flex(s)
		return nil
	}
	*f = flex(strings.Trim(string(b), `"`))
	if *f == "null" {
		*f = ""
	}
	return nil
}

func (f flex) int() int64 { n, _ := strconv.ParseFloat(string(f), 64); return int64(n) }

type PlexItem struct {
	Title    string `json:"title"`
	Sub      string `json:"sub,omitempty"` // "S2 · E5 · Episode name", or the year
	Kind     string `json:"kind"`          // movie | episode | season | show | track | album | other
	Library  string `json:"library,omitempty"`
	Poster   string `json:"poster,omitempty"` // /api/media/plex-img?...
	At       int64  `json:"at,omitempty"`     // added, or last watched
	Plays    int64  `json:"plays,omitempty"`
	Viewers  int64  `json:"viewers,omitempty"`
	Who      string `json:"who,omitempty"`
	Progress int64  `json:"progress,omitempty"` // percent
	State    string `json:"state,omitempty"`    // playing | paused | buffering
	Player   string `json:"player,omitempty"`
	Quality  string `json:"quality,omitempty"`
	Stream   string `json:"stream,omitempty"` // Direct play | Direct stream | Transcode
}

var plexThumb = regexp.MustCompile(`^/library/metadata/\d+/(thumb|art)(/\d+)?$`)

func posterURL(thumb string) string {
	if !plexThumb.MatchString(thumb) {
		return ""
	}
	return "/api/media/plex-img?t=" + url.QueryEscape(thumb)
}

type tItem struct {
	Title            string `json:"title"`
	FullTitle        string `json:"full_title"`
	ParentTitle      string `json:"parent_title"`
	GrandparentTitle string `json:"grandparent_title"`
	MediaType        string `json:"media_type"`
	Year             flex   `json:"year"`
	AddedAt          flex   `json:"added_at"`
	LibraryName      string `json:"library_name"`
	SectionName      string `json:"section_name"`
	Thumb            string `json:"thumb"`
	ParentThumb      string `json:"parent_thumb"`
	GrandparentThumb string `json:"grandparent_thumb"`
	ParentIndex      flex   `json:"parent_media_index"`
	Index            flex   `json:"media_index"`
	// activity
	FriendlyName     string `json:"friendly_name"`
	ProgressPercent  flex   `json:"progress_percent"`
	State            string `json:"state"`
	Player           string `json:"player"`
	Product          string `json:"product"`
	QualityProfile   string `json:"quality_profile"`
	StreamVideoRes   string `json:"stream_video_full_resolution"`
	TranscodeDecided string `json:"transcode_decision"`
	// home stats rows
	TotalPlays flex   `json:"total_plays"`
	UsersWatch flex   `json:"users_watched"`
	LastWatch  flex   `json:"last_watch"`
	LastPlay   flex   `json:"last_play"`
	User       string `json:"user"`
	Platform   string `json:"platform"`
}

func (t tItem) item(names bool) PlexItem {
	it := PlexItem{Title: t.Title, Kind: t.MediaType, Library: firstOf(t.LibraryName, t.SectionName)}
	thumb := t.Thumb
	switch t.MediaType {
	case "episode":
		it.Title = firstOf(t.GrandparentTitle, t.Title)
		it.Sub = strings.Trim(fmt.Sprintf("S%s · E%s · %s", t.ParentIndex, t.Index, t.Title), " ·")
		thumb = firstOf(t.GrandparentThumb, t.ParentThumb, t.Thumb)
	case "season":
		it.Title = firstOf(t.ParentTitle, t.Title)
		it.Sub = t.Title
	case "track":
		it.Title = t.Title
		it.Sub = strings.Trim(t.GrandparentTitle+" · "+t.ParentTitle, " ·")
		thumb = firstOf(t.ParentThumb, t.Thumb)
	case "album":
		it.Sub = t.ParentTitle
	default:
		if y := string(t.Year); y != "" && y != "0" {
			it.Sub = y
		}
	}
	it.Poster = posterURL(thumb)
	it.At = t.AddedAt.int()
	if it.At == 0 {
		it.At = firstInt(t.LastWatch.int(), t.LastPlay.int())
	}
	it.Plays = t.TotalPlays.int()
	it.Viewers = t.UsersWatch.int()
	if t.FriendlyName != "" || t.State != "" {
		it.Who = "Someone"
		if names && t.FriendlyName != "" {
			it.Who = t.FriendlyName
		}
		it.Progress = t.ProgressPercent.int()
		it.State = t.State
		// A player's name ("Kim's iPad") gives the person away; others
		// see only the kind of player.
		it.Player = firstOf(t.Player, t.Product)
		if !names {
			it.Player = firstOf(t.Platform, t.Product)
		}
		it.Quality = firstOf(t.QualityProfile, t.StreamVideoRes)
		switch t.TranscodeDecided {
		case "transcode":
			it.Stream = "Transcode"
		case "copy":
			it.Stream = "Direct stream"
		case "direct play", "":
			it.Stream = "Direct play"
		default:
			it.Stream = t.TranscodeDecided
		}
	}
	return it
}

func firstOf(s ...string) string {
	for _, v := range s {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func firstInt(n ...int64) int64 {
	for _, v := range n {
		if v != 0 {
			return v
		}
	}
	return 0
}

type PlexLibrary struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"` // movie | show | artist | photo
	Count int64  `json:"count"`
	More  string `json:"more,omitempty"` // "312 seasons · 4,120 episodes"
}

type PlexStat struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Rows  []PlexItem `json:"rows"`
}

// plexAll is the slow part of the page (cached 5 minutes): recently added,
// libraries, the most watched over 30 days.
type plexAll struct {
	Added     []PlexItem    `json:"added"`
	Libraries []PlexLibrary `json:"libraries"`
	Stats     []PlexStat    `json:"stats"`
	Errors    []string      `json:"errors,omitempty"`
}

var statTitles = map[string]string{
	// popular_movies and popular_tv (most people) are left out: in one
	// house they're the same list as most watched.
	"top_movies": "Most watched films",
	"top_tv":     "Most watched shows",
	"top_music":  "Most played music", "last_watched": "Last watched",
	"top_users": "Who watched most", "top_platforms": "Watched on",
}

func (a *App) plexSlow(ctx context.Context, names bool) plexAll {
	key := "slow"
	if names {
		key = "slow-names"
	}
	if v, ok := a.mediaCache().get(key, 5*time.Minute); ok {
		return v.(plexAll)
	}
	var out plexAll
	var added struct {
		RecentlyAdded []tItem `json:"recently_added"`
	}
	if err := a.tautulli(ctx, "get_recently_added", url.Values{"count": {"30"}}, &added); err != nil {
		out.Errors = append(out.Errors, err.Error())
	}
	for _, t := range added.RecentlyAdded {
		out.Added = append(out.Added, t.item(names))
	}
	var libs []struct {
		SectionName string `json:"section_name"`
		SectionType string `json:"section_type"`
		Count       flex   `json:"count"`
		ParentCount flex   `json:"parent_count"`
		ChildCount  flex   `json:"child_count"`
	}
	if err := a.tautulli(ctx, "get_libraries", nil, &libs); err != nil {
		out.Errors = append(out.Errors, err.Error())
	}
	for _, l := range libs {
		lib := PlexLibrary{Name: l.SectionName, Kind: l.SectionType, Count: l.Count.int()}
		switch l.SectionType {
		case "show":
			lib.More = fmt.Sprintf("%s seasons · %s episodes", commas(l.ParentCount.int()), commas(l.ChildCount.int()))
		case "artist":
			lib.More = fmt.Sprintf("%s albums · %s tracks", commas(l.ParentCount.int()), commas(l.ChildCount.int()))
		}
		out.Libraries = append(out.Libraries, lib)
	}
	sort.SliceStable(out.Libraries, func(i, j int) bool { return out.Libraries[i].Name < out.Libraries[j].Name })
	var stats []struct {
		StatID string  `json:"stat_id"`
		Rows   []tItem `json:"rows"`
	}
	if err := a.tautulli(ctx, "get_home_stats", url.Values{"time_range": {"30"}, "stats_count": {"5"}}, &stats); err != nil {
		out.Errors = append(out.Errors, err.Error())
	}
	for _, s := range stats {
		title, ok := statTitles[s.StatID]
		if !ok || (s.StatID == "top_users" && !names) {
			continue
		}
		st := PlexStat{ID: s.StatID, Title: title}
		for _, r := range s.Rows {
			it := r.item(names)
			switch s.StatID {
			case "top_users":
				it = PlexItem{Title: r.FriendlyName, Plays: r.TotalPlays.int(), Kind: "user"}
			case "top_platforms":
				it = PlexItem{Title: r.Platform, Plays: r.TotalPlays.int(), Kind: "platform"}
			case "last_watched":
				it.Who = ""
				if names {
					it.Who = r.FriendlyName
				}
			}
			st.Rows = append(st.Rows, it)
		}
		if len(st.Rows) > 0 {
			out.Stats = append(out.Stats, st)
		}
	}
	if len(out.Errors) < 3 {
		a.mediaCache().put(key, out)
	}
	return out
}

func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func (a *App) mediaCache() *mediaCache {
	a.mediaOnce.Do(func() { a.mcache = &mediaCache{} })
	return a.mcache
}

// plexPage: GET /api/media/plex
func (a *App) plexPage(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !a.plexOn(u) {
		fail(w, 404, "The Plex page isn't on for you. Ask "+a.OwnerName+".")
		return
	}
	names := a.seesNames(u)
	out := map[string]any{"names": names}
	var act struct {
		StreamCount flex    `json:"stream_count"`
		Transcodes  flex    `json:"stream_count_transcode"`
		Bandwidth   flex    `json:"total_bandwidth"` // kbps
		Sessions    []tItem `json:"sessions"`
	}
	key := "activity"
	if names {
		key = "activity-names"
	}
	if v, ok := a.mediaCache().get(key, 10*time.Second); ok {
		out["playing"] = v
	} else if err := a.tautulli(r.Context(), "get_activity", nil, &act); err != nil {
		out["plex_error"] = err.Error() + ". Check that Tautulli is running and media.tautulli points at it."
	} else {
		play := map[string]any{"streams": act.StreamCount.int(), "transcodes": act.Transcodes.int(), "mbps": float64(act.Bandwidth.int()) / 1000}
		items := []PlexItem{}
		for _, s := range act.Sessions {
			items = append(items, s.item(names))
		}
		play["sessions"] = items
		a.mediaCache().put(key, play)
		out["playing"] = play
	}
	if _, bad := out["plex_error"]; !bad {
		var st struct {
			Connected bool `json:"connected"`
		}
		if v, ok := a.mediaCache().get("status", time.Minute); ok {
			out["server_up"] = v
		} else if err := a.tautulli(r.Context(), "server_status", nil, &st); err == nil {
			a.mediaCache().put("status", st.Connected)
			out["server_up"] = st.Connected
		}
	}
	slow := a.plexSlow(r.Context(), names)
	out["added"], out["libraries"], out["stats"] = nonNil(slow.Added), slow.Libraries, slow.Stats
	if len(slow.Errors) > 0 {
		out["errors"] = slow.Errors
	}
	writeJSON(w, 200, out)
}

func nonNil(v []PlexItem) []PlexItem {
	if v == nil {
		return []PlexItem{}
	}
	return v
}

// plexImage: GET /api/media/plex-img?t=/library/metadata/1/thumb/2. Only
// Plex poster paths; Tautulli fetches them from Plex and sizes them.
func (a *App) plexImage(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	t := r.URL.Query().Get("t")
	if !a.plexOn(u) || !plexThumb.MatchString(t) {
		http.NotFound(w, r)
		return
	}
	src := a.media().Tautulli
	q := url.Values{"cmd": {"pms_image_proxy"}, "apikey": {os.Getenv(src.KeyEnv)}, "img": {t}, "width": {"300"}, "height": {"450"}, "fallback": {"poster"}}
	if !a.proxyImage(w, r, strings.TrimRight(src.URL, "/")+"/api/v2?"+q.Encode(), nil) {
		http.Error(w, "no picture", 502)
	}
}

// proxyImage copies a picture from u, and writes nothing unless it is one.
func (a *App) proxyImage(w http.ResponseWriter, r *http.Request, u string, hdr http.Header) bool {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
	for k, v := range hdr {
		req.Header[k] = v
	}
	resp, err := a.mediaHTTP().Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if resp.StatusCode != 200 || !strings.HasPrefix(ct, "image/") {
		return false
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	io.Copy(w, io.LimitReader(resp.Body, 5<<20))
	return true
}

// ---- Seerr ----

func (a *App) seerr(ctx context.Context, method, path string, body any, out any) error {
	return a.seerrAs(ctx, a.media().Requests.SeerrUser, method, path, body, out)
}

// seerrAs calls Seerr as one Seerr user (X-Api-User with the API key).
func (a *App) seerrAs(ctx context.Context, user int, method, path string, body any, out any) error {
	m := a.media()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, strings.TrimRight(m.Seerr.URL, "/")+path, rd)
	req.Header.Set("X-Api-Key", os.Getenv(m.Seerr.KeyEnv))
	req.Header.Set("X-Api-User", strconv.Itoa(user))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.mediaHTTP().Do(req)
	if err != nil {
		return fmt.Errorf("Seerr isn't answering. Check that it's running and media.seerr points at it")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		json.Unmarshal(raw, &e)
		if e.Message == "" {
			e.Message = http.StatusText(resp.StatusCode)
		}
		return &seerrError{resp.StatusCode, e.Message}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

type seerrError struct {
	Code int
	Msg  string
}

func (e *seerrError) Error() string { return "Seerr said: " + e.Msg }

// Seerr's media status: 1 unknown, 2 pending, 3 processing, 4 partly
// available, 5 available (6 blocklisted, 7 deleted in newer Seerr).
func mediaStatus(n int) string {
	switch n {
	case 2:
		return "Asked for"
	case 3:
		return "Coming"
	case 4:
		return "Partly on Plex"
	case 5:
		return "On Plex"
	case 6:
		return "Blocked"
	}
	return ""
}

// Seerr's request status: 1 waiting for approval, 2 approved, 3 declined,
// 4 failed, 5 done.
func requestStatus(n int) string {
	switch n {
	case 1:
		return "Waiting for " + "approval"
	case 2:
		return "Approved"
	case 3:
		return "Declined"
	case 4:
		return "Failed"
	case 5:
		return "Done"
	}
	return "Unknown"
}

type SeerrItem struct {
	ID       int    `json:"id"`
	Kind     string `json:"kind"` // movie | tv
	Title    string `json:"title"`
	Year     string `json:"year,omitempty"`
	Overview string `json:"overview,omitempty"`
	Poster   string `json:"poster,omitempty"`
	Status   string `json:"status,omitempty"` // On Plex, Asked for, ...
	CanAsk   bool   `json:"can_ask"`
}

type sResult struct {
	ID           int    `json:"id"`
	MediaType    string `json:"mediaType"`
	Title        string `json:"title"`
	Name         string `json:"name"`
	ReleaseDate  string `json:"releaseDate"`
	FirstAirDate string `json:"firstAirDate"`
	Overview     string `json:"overview"`
	PosterPath   string `json:"posterPath"`
	MediaInfo    *struct {
		Status int `json:"status"`
	} `json:"mediaInfo"`
}

// tmdbImages is TMDB's image server (tests point it at a fake).
var tmdbImages = "https://image.tmdb.org"

var tmdbPoster = regexp.MustCompile(`^/[A-Za-z0-9]+\.(jpg|png)$`)

func seerrPoster(p string) string {
	if !tmdbPoster.MatchString(p) {
		return ""
	}
	return "/api/media/seerr-img?p=" + url.QueryEscape(p)
}

func (s sResult) item(kind string) SeerrItem {
	if kind == "" {
		kind = s.MediaType
	}
	it := SeerrItem{ID: s.ID, Kind: kind, Title: firstOf(s.Title, s.Name), Overview: s.Overview, Poster: seerrPoster(s.PosterPath), CanAsk: true}
	if d := firstOf(s.ReleaseDate, s.FirstAirDate); len(d) >= 4 {
		it.Year = d[:4]
	}
	if len(it.Overview) > 280 {
		it.Overview = strings.TrimSpace(it.Overview[:277]) + "…"
	}
	if s.MediaInfo != nil {
		it.Status = mediaStatus(s.MediaInfo.Status)
		it.CanAsk = s.MediaInfo.Status <= 1 || s.MediaInfo.Status == 7
	}
	return it
}

func seerrQuery(q string) string { return strings.ReplaceAll(url.QueryEscape(q), "+", "%20") }

func (a *App) requestsGuard(w http.ResponseWriter, r *http.Request) bool {
	if !a.requestsOn(userFrom(r)) {
		fail(w, 404, "Requests aren't on for you. Ask "+a.OwnerName+".")
		return false
	}
	return true
}

func seerrFail(w http.ResponseWriter, err error) {
	if se, ok := err.(*seerrError); ok {
		code := 502
		if se.Code == 409 || se.Code == 403 || se.Code == 400 {
			code = se.Code
		}
		fail(w, code, se.Error())
		return
	}
	fail(w, 502, err.Error()+".")
}

// requestsSearch: GET /api/media/search?q=dune (no q: what's trending)
func (a *App) requestsSearch(w http.ResponseWriter, r *http.Request) {
	if !a.requestsGuard(w, r) {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 100 {
		q = q[:100]
	}
	items := []SeerrItem{}
	seen := map[string]bool{}
	pages := 1
	if q == "" {
		pages = 4 // Seerr gives 20 a page; popular shows 50
	}
	for page := 1; page <= pages && len(items) < 50; page++ {
		path := fmt.Sprintf("/api/v1/discover/trending?page=%d", page)
		if q != "" {
			path = "/api/v1/search?page=1&query=" + seerrQuery(q)
		}
		var res struct {
			Results []sResult `json:"results"`
		}
		if err := a.seerr(r.Context(), "GET", path, nil, &res); err != nil {
			if page > 1 {
				break
			}
			seerrFail(w, err)
			return
		}
		if len(res.Results) == 0 {
			break
		}
		for _, s := range res.Results {
			key := fmt.Sprintf("%s/%d", s.MediaType, s.ID)
			if (s.MediaType != "movie" && s.MediaType != "tv") || seen[key] || len(items) >= 50 {
				continue
			}
			seen[key] = true
			items = append(items, s.item(""))
		}
	}
	writeJSON(w, 200, map[string]any{"results": items, "trending": q == ""})
}

type seerrTitle struct {
	Title, Year, Poster string
}

func (a *App) seerrTitle(ctx context.Context, kind string, id int) seerrTitle {
	key := fmt.Sprintf("%s/%d", kind, id)
	c := a.mediaCache()
	c.mu.Lock()
	t, ok := c.titles[key]
	c.mu.Unlock()
	if ok {
		return t
	}
	var s sResult
	if err := a.seerr(ctx, "GET", "/api/v1/"+key, nil, &s); err != nil {
		return seerrTitle{Title: "Something (Seerr didn't say what)"}
	}
	it := s.item(kind)
	t = seerrTitle{it.Title, it.Year, it.Poster}
	c.mu.Lock()
	if c.titles == nil {
		c.titles = map[string]seerrTitle{}
	}
	c.titles[key] = t
	c.mu.Unlock()
	return t
}

type RequestRow struct {
	ID     int    `json:"id"`
	Title  string `json:"title"`
	Year   string `json:"year,omitempty"`
	Kind   string `json:"kind"`
	Poster string `json:"poster,omitempty"`
	Status string `json:"status"` // the request's state, in words
	Media  string `json:"media,omitempty"`
	At     string `json:"at"`
}

// requestsList: GET /api/media/requests, the asks made as the Seerr account
// (so everyone at the Family tablet sees the Family asks, nobody else's).
func (a *App) requestsList(w http.ResponseWriter, r *http.Request) {
	if !a.requestsGuard(w, r) {
		return
	}
	m := a.media()
	var res struct {
		Results []struct {
			ID        int    `json:"id"`
			Status    int    `json:"status"`
			CreatedAt string `json:"createdAt"`
			Media     struct {
				TmdbID    int    `json:"tmdbId"`
				MediaType string `json:"mediaType"`
				Status    int    `json:"status"`
			} `json:"media"`
			RequestedBy struct {
				ID int `json:"id"`
			} `json:"requestedBy"`
		} `json:"results"`
	}
	path := fmt.Sprintf("/api/v1/request?take=20&skip=0&filter=all&sort=added&requestedBy=%d", m.Requests.SeerrUser)
	if err := a.seerr(r.Context(), "GET", path, nil, &res); err != nil {
		seerrFail(w, err)
		return
	}
	rows := []RequestRow{}
	for _, q := range res.Results {
		if q.RequestedBy.ID != 0 && q.RequestedBy.ID != m.Requests.SeerrUser {
			continue // an older Seerr that ignores requestedBy
		}
		t := a.seerrTitle(r.Context(), q.Media.MediaType, q.Media.TmdbID)
		rows = append(rows, RequestRow{ID: q.ID, Title: t.Title, Year: t.Year, Kind: q.Media.MediaType, Poster: t.Poster, Status: requestStatus(q.Status), Media: mediaStatus(q.Media.Status), At: q.CreatedAt})
	}
	u := userFrom(r)
	used, left := a.asksLeft(u.Name, false)
	auto := a.media().Requests.AutoApprove
	writeJSON(w, 200, map[string]any{"requests": rows, "asked_this_hour": used, "left_this_hour": left, "can_answer": a.approver(u) && !auto, "auto_approve": auto})
}

// asksLeft counts this account's asks in the last hour; take uses one.
func (a *App) asksLeft(name string, take bool) (int, int) {
	limit := a.media().Requests.PerHour
	if limit == 0 {
		return 0, -1 // no limit
	}
	c := a.mediaCache()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.asks == nil {
		c.asks = map[string][]time.Time{}
	}
	var keep []time.Time
	for _, t := range c.asks[name] {
		if time.Since(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	if take && len(keep) < limit {
		keep = append(keep, time.Now())
	}
	c.asks[name] = keep
	return len(keep), limit - len(keep)
}

func (a *App) giveBackAsk(name string) {
	c := a.mediaCache()
	c.mu.Lock()
	defer c.mu.Unlock()
	if l := c.asks[name]; len(l) > 0 {
		c.asks[name] = l[:len(l)-1]
	}
}

// requestsAsk: POST /api/media/requests {kind, id}
func (a *App) requestsAsk(w http.ResponseWriter, r *http.Request) {
	if !a.requestsGuard(w, r) {
		return
	}
	u := userFrom(r)
	var b struct {
		Kind string `json:"kind"`
		ID   int    `json:"id"`
	}
	if readJSON(r, &b) != nil || (b.Kind != "movie" && b.Kind != "tv") || b.ID < 1 {
		fail(w, 400, "Pick a film or a show first.")
		return
	}
	before, _ := a.asksLeft(u.Name, false)
	if after, _ := a.asksLeft(u.Name, true); a.media().Requests.PerHour > 0 && after == before {
		fail(w, 429, fmt.Sprintf("That's %d asks this hour from here. Try again later, or ask %s.", a.media().Requests.PerHour, a.OwnerName))
		return
	}
	body := map[string]any{"mediaType": b.Kind, "mediaId": b.ID}
	if b.Kind == "tv" {
		body["seasons"] = "all"
	}
	var made struct {
		ID    int `json:"id"`
		Media struct {
			ID int `json:"id"`
		} `json:"media"`
	}
	if err := a.seerr(r.Context(), "POST", "/api/v1/request", body, &made); err != nil {
		if a.media().Requests.PerHour > 0 {
			a.giveBackAsk(u.Name)
		}
		if se, ok := err.(*seerrError); ok && se.Code == 409 {
			fail(w, 409, "Someone already asked for that one.")
			return
		}
		seerrFail(w, err)
		return
	}
	t := a.seerrTitle(r.Context(), b.Kind, b.ID)
	slog.Info("media request", "by", u.Name, "kind", b.Kind, "tmdb", b.ID)
	says := t.Title + " is asked for. It waits for a yes; it shows below when it's coming."
	if m := a.media().Requests; m.AutoApprove {
		if made.ID < 1 {
			says = t.Title + " is asked for, but Seerr didn't say which request it made, so it waits for a yes in Seerr."
		} else if err := a.seerrAs(r.Context(), m.ApproveAs, "POST", fmt.Sprintf("/api/v1/request/%d/approve", made.ID), nil, nil); err != nil {
			slog.Warn("media request auto-approve failed", "request", made.ID, "err", err)
			says = t.Title + " is asked for, but approving it didn't work (" + err.Error() + "), so it waits for a yes in Seerr."
		} else {
			says = t.Title + " is on its way. It shows below as Coming, then On Plex."
			a.addReview(r.Context(), Review{RequestID: made.ID, MediaID: made.Media.ID, TmdbID: b.ID, Kind: b.Kind, Title: t.Title, Year: t.Year, Poster: t.Poster, By: u.Name, At: time.Now().Unix()})
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true, "title": t.Title, "says": says})
}

// requestsAnswer: POST /api/media/requests/{id}/answer {yes}. Only an
// approver, only for an ask the Family account made, only while it waits.
func (a *App) requestsAnswer(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if !a.approver(u) {
		fail(w, 403, "Only "+a.OwnerName+" and the people they picked can say yes or no here.")
		return
	}
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id < 1 {
		fail(w, 400, "Pick a request first.")
		return
	}
	var b struct {
		Yes *bool `json:"yes"`
	}
	if readJSON(r, &b) != nil || b.Yes == nil {
		fail(w, 400, "Send yes: true or false.")
		return
	}
	m := a.media()
	var q struct {
		Status      int `json:"status"`
		RequestedBy struct {
			ID int `json:"id"`
		} `json:"requestedBy"`
		Media struct {
			TmdbID    int    `json:"tmdbId"`
			MediaType string `json:"mediaType"`
		} `json:"media"`
	}
	if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "GET", fmt.Sprintf("/api/v1/request/%d", id), nil, &q); err != nil {
		seerrFail(w, err)
		return
	}
	if q.RequestedBy.ID != m.Requests.SeerrUser {
		fail(w, 403, "That request isn't one of the Family account's. Answer it in Seerr.")
		return
	}
	if q.Status != 1 {
		fail(w, 409, "That one was already answered: "+strings.ToLower(requestStatus(q.Status))+".")
		return
	}
	verb := "decline"
	if *b.Yes {
		verb = "approve"
	}
	if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "POST", fmt.Sprintf("/api/v1/request/%d/%s", id, verb), nil, nil); err != nil {
		seerrFail(w, err)
		return
	}
	t := a.seerrTitle(r.Context(), q.Media.MediaType, q.Media.TmdbID)
	slog.Info("media request answered", "by", u.Name, "request", id, "answer", verb)
	says := t.Title + " is approved. It shows as Coming, then On Plex."
	if !*b.Yes {
		says = t.Title + " is declined."
	}
	writeJSON(w, 200, map[string]any{"ok": true, "says": says})
}

// seerrImage: GET /api/media/seerr-img?p=/abc.jpg, through Seerr's own
// image cache.
func (a *App) seerrImage(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Query().Get("p")
	if !a.requestsOn(userFrom(r)) || !tmdbPoster.MatchString(p) {
		http.NotFound(w, r)
		return
	}
	m := a.media()
	base := strings.TrimRight(m.Seerr.URL, "/")
	hdr := http.Header{"X-Api-Key": {os.Getenv(m.Seerr.KeyEnv)}}
	// Seerr's own image cache (newer Seerr has /tmdb in the path, Overseerr
	// not), then TMDB's image server itself, where Seerr gets them anyway.
	for _, u := range []string{base + "/imageproxy/tmdb/t/p/w300_and_h450_face" + p, base + "/imageproxy/t/p/w300_and_h450_face" + p} {
		if a.proxyImage(w, r, u, hdr) {
			return
		}
	}
	if a.proxyImage(w, r, tmdbImages+"/t/p/w300_and_h450_face"+p, nil) { // never the key
		return
	}
	http.Error(w, "no picture", 502)
}

//go:embed media.html
var mediaPage []byte

func (a *App) servePlexPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'self'"+a.frameAncestors())
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Write(mediaPage)
}

// ---- the owner's check of auto-approved asks ----
//
// With auto_approve, each Family ask is approved at once and lands in the
// owner's inbox (and ntfy). On the Requests page the owner keeps it, or
// removes it: the request and Seerr's record of the title go, so the title
// is back to not asked for.

// Review is one auto-approved ask waiting for the owner's Keep or Remove.
type Review struct {
	RequestID int    `json:"request_id"`
	MediaID   int    `json:"media_id"`
	TmdbID    int    `json:"tmdb_id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Year      string `json:"year,omitempty"`
	Poster    string `json:"poster,omitempty"`
	By        string `json:"by"`
	At        int64  `json:"at"`
}

const settingReview = "media.review"

func (a *App) reviews(ctx context.Context) []Review {
	v, ok, err := a.DB.Setting(ctx, settingReview)
	if err != nil || !ok {
		return nil
	}
	var out []Review
	json.Unmarshal([]byte(v), &out)
	return out
}

func (a *App) saveReviews(ctx context.Context, l []Review) {
	if l == nil {
		l = []Review{}
	}
	v, _ := json.Marshal(l)
	if err := a.DB.SetSetting(ctx, settingReview, string(v)); err != nil {
		slog.Warn("media review list not saved", "err", err)
	}
}

func reviewTag(id int) string { return fmt.Sprintf("(request #%d)", id) }

func (a *App) addReview(ctx context.Context, rv Review) {
	c := a.mediaCache()
	c.reviewMu.Lock()
	l := append(a.reviews(ctx), rv)
	if len(l) > 200 {
		l = l[len(l)-200:]
	}
	a.saveReviews(ctx, l)
	c.reviewMu.Unlock()
	name := rv.Title
	if rv.Year != "" {
		name += " (" + rv.Year + ")"
	}
	a.note(ctx, "plex_request", name, fmt.Sprintf("%s asked for it and it's approved. Keep or remove it on the Requests page %s.", rv.By, reviewTag(rv.RequestID)))
}

// reviewList: GET /api/owner/media/review
func (a *App) reviewList(w http.ResponseWriter, r *http.Request) {
	if a.Devices.Is(userFrom(r).Name) {
		fail(w, 403, "Tablets can't keep or remove requests. Sign in as yourself.")
		return
	}
	l := a.reviews(r.Context())
	if l == nil {
		l = []Review{}
	}
	sort.SliceStable(l, func(i, j int) bool { return l[i].At > l[j].At })
	writeJSON(w, 200, map[string]any{"review": l})
}

// reviewAnswer: POST /api/owner/media/review/{id} {keep: bool}
func (a *App) reviewAnswer(w http.ResponseWriter, r *http.Request) {
	if a.Devices.Is(userFrom(r).Name) {
		fail(w, 403, "Tablets can't keep or remove requests. Sign in as yourself.")
		return
	}
	m := a.media()
	if m == nil || m.Requests == nil {
		fail(w, 404, "Requests aren't set up.")
		return
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	var b struct {
		Keep *bool `json:"keep"`
	}
	if readJSON(r, &b) != nil || b.Keep == nil {
		fail(w, 400, "Send keep: true or false.")
		return
	}
	c := a.mediaCache()
	c.reviewMu.Lock()
	defer c.reviewMu.Unlock()
	l := a.reviews(r.Context())
	at := -1
	for i, rv := range l {
		if rv.RequestID == id {
			at = i
		}
	}
	if at < 0 {
		fail(w, 404, "That request isn't waiting to be checked any more.")
		return
	}
	rv := l[at]
	says := rv.Title + " is kept."
	if !*b.Keep {
		// The request first. Then, unless the title is already (partly) on
		// Plex or someone else asked for it too, its Radarr/Sonarr entry
		// (stops the download) and Seerr's record, so it reads as not asked.
		if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "DELETE", fmt.Sprintf("/api/v1/request/%d", id), nil, nil); err != nil {
			if se, ok := err.(*seerrError); !ok || se.Code != 404 {
				seerrFail(w, err)
				return
			}
		}
		says = rv.Title + " is removed. It shows as not requested again."
		var info struct {
			MediaInfo *struct {
				ID       int `json:"id"`
				Status   int `json:"status"`
				Requests []struct {
					ID int `json:"id"`
				} `json:"requests"`
			} `json:"mediaInfo"`
		}
		kind := "movie"
		if rv.Kind == "tv" {
			kind = "tv"
		}
		if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "GET", fmt.Sprintf("/api/v1/%s/%d", kind, rv.TmdbID), nil, &info); err != nil {
			slog.Warn("media review: read title", "request", id, "err", err)
			says = rv.Title + "'s request is removed, but Seerr didn't say what else it has for it. Check it in Seerr."
		} else if mi := info.MediaInfo; mi != nil && mi.ID > 0 {
			switch {
			case mi.Status == 4 || mi.Status == 5:
				says = rv.Title + "'s request is removed. It stays on Plex, as it was there already."
			case len(mi.Requests) > 0:
				says = rv.Title + "'s request is removed. Someone else asked for it too, so it stays requested."
			default:
				if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "DELETE", fmt.Sprintf("/api/v1/media/%d/file", mi.ID), nil, nil); err != nil {
					slog.Warn("media review: radarr/sonarr", "request", id, "err", err)
					says = rv.Title + " is removed in Seerr, but taking it out of Radarr/Sonarr didn't work. It may still download; remove it there."
				}
				if err := a.seerrAs(r.Context(), m.Requests.ApproveAs, "DELETE", fmt.Sprintf("/api/v1/media/%d", mi.ID), nil, nil); err != nil {
					slog.Warn("media review: seerr media", "request", id, "err", err)
					says = rv.Title + "'s request is removed, but Seerr kept its record, so it may still show as requested."
				}
			}
		}
	}
	a.saveReviews(r.Context(), append(l[:at:at], l[at+1:]...))
	if notes, err := a.DB.Notes(r.Context()); err == nil {
		for _, n := range notes {
			if n.Kind == "plex_request" && strings.Contains(n.Text, reviewTag(id)) {
				a.DB.DoneNote(r.Context(), n.ID)
			}
		}
	}
	verb := "keep"
	if !*b.Keep {
		verb = "remove"
	}
	slog.Info("media request checked", "by", userFrom(r).Name, "request", id, "answer", verb)
	writeJSON(w, 200, map[string]any{"ok": true, "says": says})
}
