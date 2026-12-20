package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/wizard815/titan/internal/config"
)

type fakeMedia struct {
	mu       sync.Mutex
	answers  []string // "21 approve as 1"
	asks     []map[string]any
	users    []string // X-Api-User on every Seerr call
	keysSeen []string
}

func (f *fakeMedia) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/taut/") {
		q := r.URL.Query()
		if q.Get("apikey") != "taut-secret" {
			w.WriteHeader(401)
			return
		}
		data := map[string]string{
			"get_activity":       `{"stream_count":"1","stream_count_transcode":1,"total_bandwidth":"12000","sessions":[{"media_type":"episode","title":"The Pilot","grandparent_title":"Bluey","parent_media_index":"2","media_index":"5","grandparent_thumb":"/library/metadata/9/thumb/1","friendly_name":"Sam","progress_percent":"40","state":"playing","player":"Sam's TV","platform":"Android TV","transcode_decision":"transcode","quality_profile":"1080p"}]}`,
			"server_status":      `{"connected":true}`,
			"get_recently_added": `{"recently_added":[{"media_type":"movie","title":"Moana 2","year":"2024","added_at":"1700000000","thumb":"/library/metadata/12/thumb/3","library_name":"Films"},{"media_type":"movie","title":"Bad","thumb":"http://evil/x"}]}`,
			"get_libraries":      `[{"section_name":"Films","section_type":"movie","count":"812"},{"section_name":"TV","section_type":"show","count":"120","parent_count":"300","child_count":"4100"}]`,
			"get_home_stats":     `[{"stat_id":"popular_movies","rows":[{"title":"Moana 2","users_watched":2}]},{"stat_id":"top_movies","rows":[{"title":"Moana 2","total_plays":7,"thumb":"/library/metadata/12/thumb/3"}]},{"stat_id":"top_users","rows":[{"friendly_name":"Sam","total_plays":30}]},{"stat_id":"last_watched","rows":[{"title":"Cars","friendly_name":"Kim","last_watch":"1700000000"}]}]`,
		}
		if q.Get("cmd") == "pms_image_proxy" {
			if q.Get("img") != "/library/metadata/12/thumb/3" {
				w.WriteHeader(404)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write([]byte("JPEG"))
			return
		}
		d, ok := data[q.Get("cmd")]
		if !ok {
			w.WriteHeader(400)
			return
		}
		io.WriteString(w, `{"response":{"result":"success","data":`+d+`}}`)
		return
	}
	// Seerr
	f.keysSeen = append(f.keysSeen, r.Header.Get("X-Api-Key"))
	f.users = append(f.users, r.Header.Get("X-Api-User"))
	if r.Header.Get("X-Api-Key") != "seerr-secret" {
		w.WriteHeader(403)
		return
	}
	switch {
	case r.URL.Path == "/seerr/api/v1/search":
		if r.URL.RawQuery != "page=1&query=moana%20two" {
			w.WriteHeader(400)
			io.WriteString(w, `{"message":"bad query `+r.URL.RawQuery+`"}`)
			return
		}
		io.WriteString(w, `{"results":[{"id":1,"mediaType":"movie","title":"Moana","releaseDate":"2016-11-23","posterPath":"/abc.jpg","mediaInfo":{"status":5}},{"id":2,"mediaType":"tv","name":"Moana Show","firstAirDate":"2026-01-01"},{"id":3,"mediaType":"person","name":"Someone"}]}`)
	case r.URL.Path == "/seerr/api/v1/discover/trending":
		// 20 a page, 3 pages, a repeat across pages
		page := r.URL.Query().Get("page")
		var res []string
		for i := 0; i < 20; i++ {
			id := (int(page[0]-'0')-1)*20 + i
			if page == "2" && i == 0 {
				id = 0 // the same as page 1's first
			}
			res = append(res, `{"id":`+strconv.Itoa(id+100)+`,"mediaType":"movie","title":"Hot"}`)
		}
		if page > "3" {
			res = nil
		}
		io.WriteString(w, `{"results":[`+strings.Join(res, ",")+`]}`)
	case r.URL.Path == "/seerr/api/v1/request" && r.Method == "POST":
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		if b["mediaId"] == float64(99) {
			w.WriteHeader(409)
			io.WriteString(w, `{"message":"Request for this media already exists."}`)
			return
		}
		f.asks = append(f.asks, b)
		w.WriteHeader(201)
		io.WriteString(w, `{"id":`+strconv.Itoa(40+len(f.asks))+`,"media":{"id":`+strconv.Itoa(60+len(f.asks))+`}}`)
	case r.Method == "DELETE" && (strings.HasPrefix(r.URL.Path, "/seerr/api/v1/request/") || strings.HasPrefix(r.URL.Path, "/seerr/api/v1/media/")):
		f.answers = append(f.answers, "delete "+strings.TrimPrefix(r.URL.Path, "/seerr/api/v1/")+" as "+r.Header.Get("X-Api-User"))
		w.WriteHeader(204)
	case r.URL.Path == "/seerr/api/v1/request":
		if r.URL.Query().Get("requestedBy") != "7" {
			w.WriteHeader(400)
			return
		}
		io.WriteString(w, `{"results":[{"status":1,"createdAt":"2026-12-20T10:00:00Z","media":{"tmdbId":2,"mediaType":"tv","status":2},"requestedBy":{"id":7}},{"status":2,"createdAt":"2026-12-20T10:00:00Z","media":{"tmdbId":1,"mediaType":"movie","status":5},"requestedBy":{"id":1}}]}`)
	case strings.HasPrefix(r.URL.Path, "/seerr/api/v1/request/") && r.Method == "GET":
		reqs := map[string]string{
			"21": `{"id":21,"status":1,"requestedBy":{"id":7},"media":{"tmdbId":2,"mediaType":"tv"}}`,
			"22": `{"id":22,"status":1,"requestedBy":{"id":1},"media":{"tmdbId":5,"mediaType":"movie"}}`,
			"23": `{"id":23,"status":2,"requestedBy":{"id":7},"media":{"tmdbId":5,"mediaType":"movie"}}`,
		}
		d, ok := reqs[strings.TrimPrefix(r.URL.Path, "/seerr/api/v1/request/")]
		if !ok {
			w.WriteHeader(404)
			return
		}
		io.WriteString(w, d)
	case strings.HasPrefix(r.URL.Path, "/seerr/api/v1/request/") && r.Method == "POST":
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/seerr/api/v1/request/"), "/")
		f.answers = append(f.answers, parts[0]+" "+parts[1]+" as "+r.Header.Get("X-Api-User"))
		io.WriteString(w, `{}`)
	case r.URL.Path == "/seerr/api/v1/user":
		io.WriteString(w, `{"results":[{"id":1,"displayName":"Wizard","permissions":2},{"id":7,"displayName":"Family","permissions":32},{"id":9,"plexUsername":"Kim","permissions":32},{"id":11,"displayName":"Rick R","email":"rick@example.com","permissions":48}]}`)
	case r.URL.Path == "/seerr/api/v1/tv/2":
		io.WriteString(w, `{"id":2,"name":"Moana Show","firstAirDate":"2026-01-01"}`)
	case r.URL.Path == "/seerr/api/v1/movie/2" && len(f.asks) > 0:
		io.WriteString(w, `{"id":2,"title":"Two","mediaInfo":{"id":62,"status":3,"requests":[]}}`)
	case r.URL.Path == "/seerr/api/v1/movie/7":
		io.WriteString(w, `{"id":7,"title":"Seven","mediaInfo":{"id":63,"status":5,"requests":[]}}`)
	case r.URL.Path == "/seerr/api/v1/movie/2", r.URL.Path == "/seerr/api/v1/movie/5":
		io.WriteString(w, `{"id":5,"title":"Five"}`)
	case strings.HasPrefix(r.URL.Path, "/seerr/imageproxy/tmdb/t/p/w300_and_h450_face/abc.jpg"):
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte("JPEG"))
	default:
		w.WriteHeader(404)
	}
}

func mediaWorld(t *testing.T) (*world, *fakeMedia) {
	w := newWorld(t)
	f := &fakeMedia{}
	s := httptest.NewServer(f)
	t.Cleanup(s.Close)
	t.Setenv("TEST_TAUT", "taut-secret")
	t.Setenv("TEST_SEERR", "seerr-secret")
	w.app.Cfg.Media = &config.Media{Audience: config.Family, Names: config.Owner,
		Tautulli: &config.Source{URL: s.URL + "/taut", KeyEnv: "TEST_TAUT"},
		Seerr:    &config.Source{URL: s.URL + "/seerr", KeyEnv: "TEST_SEERR"},
		Requests: &config.Requests{Audience: config.Family, SeerrUser: 7, PerHour: 2, ApproveAs: 1}}
	return w, f
}

func raw(c *client, path string) (int, string, http.Header) {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.w.srv.URL+path, nil)
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), resp.Header
}

func TestTitan_PlexPageHidesWhoIsWatchingBelowOwner(t *testing.T) {
	w, _ := mediaWorld(t)
	sam := w.login("sam")
	code, body := sam.do("GET", "/api/media/plex", nil)
	if code != 200 {
		t.Fatalf("family: %d %v", code, body)
	}
	b, _ := json.Marshal(body)
	s := string(b)
	for _, bad := range []string{"taut-secret", "Popular films", "Sam's TV", `"Sam"`, `"Kim"`, "Who watched most", "evil"} {
		if strings.Contains(s, bad) {
			t.Fatalf("family page holds %q: %s", bad, s)
		}
	}
	for _, want := range []string{`"who":"Someone"`, "Bluey", "S2 · E5 · The Pilot", "Moana 2", `"/api/media/plex-img?t=%2Flibrary%2Fmetadata%2F12%2Fthumb%2F3"`, "300 seasons · 4,100 episodes", `"server_up":true`, `"stream":"Transcode"`, `"player":"Android TV"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("family page misses %q: %s", want, s)
		}
	}
	_, ob := w.login("wizard").do("GET", "/api/media/plex", nil)
	b, _ = json.Marshal(ob)
	if !strings.Contains(string(b), `"who":"Sam"`) || !strings.Contains(string(b), "Who watched most") {
		t.Fatalf("owner should see names: %s", b)
	}
	if code, _ := w.login("alex").do("GET", "/api/media/plex", nil); code != 404 {
		t.Fatalf("friend got the Plex page: %d", code)
	}
	_, me := sam.do("GET", "/api/me", nil)
	if me["plex"] != true || me["requests"] != true {
		t.Fatalf("me: %v", me)
	}
}

func TestTitan_PlexImagesOnlyPlexPaths(t *testing.T) {
	w, _ := mediaWorld(t)
	sam := w.login("sam")
	if code, body, h := raw(sam, "/api/media/plex-img?t=/library/metadata/12/thumb/3"); code != 200 || body != "JPEG" || h.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("poster: %d %q", code, body)
	}
	for _, bad := range []string{"http://evil/x", "/library/metadata/12/thumb/3/../../x", "/status/sessions"} {
		if code, _, _ := raw(sam, "/api/media/plex-img?t="+bad); code != 404 {
			t.Fatalf("%s: %d", bad, code)
		}
	}
	if code, _, _ := raw(w.login("alex"), "/api/media/plex-img?t=/library/metadata/12/thumb/3"); code != 404 {
		t.Fatalf("friend got a poster: %d", code)
	}
	anon := &client{t: t, w: w, c: &http.Client{}}
	if code, _, _ := raw(anon, "/api/media/plex-img?t=/library/metadata/12/thumb/3"); code != 401 {
		t.Fatalf("signed out got a poster: %d", code)
	}
}

func TestTitan_RequestsGoAsTheSeerrAccountWithALimit(t *testing.T) {
	w, f := mediaWorld(t)
	sam := w.login("sam")
	code, body := sam.do("GET", "/api/media/search?q=moana+two", nil)
	if code != 200 {
		t.Fatalf("search: %d %v", code, body)
	}
	res := body["results"].([]any)
	if len(res) != 2 {
		t.Fatalf("people should be left out: %v", res)
	}
	first := res[0].(map[string]any)
	if first["status"] != "On Plex" || first["can_ask"] != false || first["poster"] != "/api/media/seerr-img?p=%2Fabc.jpg" || first["year"] != "2016" {
		t.Fatalf("first: %v", first)
	}
	if res[1].(map[string]any)["can_ask"] != true {
		t.Fatalf("second should be askable: %v", res[1])
	}
	if code, b := sam.do("POST", "/api/media/requests", map[string]any{"kind": "tv", "id": 2}); code != 200 || !strings.Contains(str(b["says"]), "Moana Show") {
		t.Fatalf("ask: %d %v", code, b)
	}
	// already asked: Seerr's 409 doesn't use up an ask
	if code, b := sam.do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 99}); code != 409 || !strings.Contains(str(b["error"]), "already asked") {
		t.Fatalf("dupe: %d %v", code, b)
	}
	if code, _ := sam.do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 5}); code != 200 {
		t.Fatalf("second ask: %d", code)
	}
	if code, b := sam.do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 6}); code != 429 {
		t.Fatalf("third ask this hour should wait: %d %v", code, b)
	}
	// another account has its own count
	if code, _ := w.login("kim").do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 5}); code != 200 {
		t.Fatalf("kim: %d", code)
	}
	if code, _ := sam.do("POST", "/api/media/requests", map[string]any{"kind": "person", "id": 3}); code != 400 {
		t.Fatalf("person ask: %d", code)
	}
	f.mu.Lock()
	if len(f.asks) != 3 || f.asks[0]["seasons"] != "all" || f.asks[0]["mediaType"] != "tv" || f.asks[1]["seasons"] != nil {
		t.Fatalf("asks: %v", f.asks)
	}
	for _, u := range f.users {
		if u != "7" {
			t.Fatalf("Seerr call not as user 7: %v", f.users)
		}
	}
	f.mu.Unlock()
	code, b := sam.do("GET", "/api/media/requests", nil)
	if code != 200 {
		t.Fatalf("list: %d %v", code, b)
	}
	rows := b["requests"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["title"] != "Moana Show" || rows[0].(map[string]any)["status"] != "Waiting for approval" {
		t.Fatalf("list should hold only the Family account's asks: %v", rows)
	}
	if b["left_this_hour"] != float64(0) {
		t.Fatalf("left: %v", b["left_this_hour"])
	}
	bs, _ := json.Marshal(b)
	if strings.Contains(string(bs), "seerr-secret") {
		t.Fatal("key leaked")
	}
	if code, _, _ := raw(sam, "/api/media/seerr-img?p=/abc.jpg"); code != 200 {
		t.Fatalf("seerr poster: %d", code)
	}
	if code, _, _ := raw(sam, "/api/media/seerr-img?p=/../x.jpg"); code != 404 {
		t.Fatalf("bad poster path: %d", code)
	}
}

func TestTitan_RequestsNeedTheirRoleAndTheHeader(t *testing.T) {
	w, f := mediaWorld(t)
	if code, _ := w.login("alex").do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 5}); code != 404 {
		t.Fatalf("friend asked: %d", code)
	}
	// a form on another site can't ask (no X-Titan header)
	sam := w.login("sam")
	req, _ := http.NewRequest("POST", w.srv.URL+"/api/media/requests", strings.NewReader(`{"kind":"movie","id":5}`))
	resp, err := sam.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("no header: %d", resp.StatusCode)
	}
	w.app.Cfg.Media.Requests = nil
	if code, _ := sam.do("GET", "/api/media/search?q=x", nil); code != 404 {
		t.Fatalf("requests off: %d", code)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.asks) != 0 {
		t.Fatalf("asks: %v", f.asks)
	}
}

func TestTitan_MediaPageServedForFrames(t *testing.T) {
	w, _ := mediaWorld(t)
	w.app.FrameAncestors = []string{"http://ha.local:8123"}
	anon := &client{t: t, w: w, c: &http.Client{}}
	for _, p := range []string{"/plex", "/requests"} {
		code, body, h := raw(anon, p)
		if code != 200 || !strings.Contains(body, "Request a film or show") || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'self' http://ha.local:8123") {
			t.Fatalf("%s: %d %s", p, code, h.Get("Content-Security-Policy"))
		}
	}
}

func TestTitan_OnlyApproversAnswerAndOnlyFamilyAsks(t *testing.T) {
	w, f := mediaWorld(t)
	yes := map[string]any{"yes": true}
	wiz := w.login("wizard")
	// the owner picks approvers on the page: Seerr users, matched to accounts
	code, b := wiz.do("GET", "/api/owner/media/approvers", nil)
	if code != 200 {
		t.Fatalf("approvers: %d %v", code, b)
	}
	rows := map[float64]map[string]any{}
	for _, x := range b["users"].([]any) {
		m := x.(map[string]any)
		rows[m["seerr_id"].(float64)] = m
	}
	if rows[9]["account"] != "kim" || rows[9]["account_exists"] != true || rows[7]["family"] != true || rows[11]["manages_all_in_seerr"] != true || rows[11]["account_exists"] != false {
		t.Fatalf("rows: %v", rows)
	}
	if code, _ := wiz.do("PUT", "/api/owner/media/approvers", map[string]any{"approvers": []map[string]any{{"seerr_id": 7, "account": "sam"}}}); code != 400 {
		t.Fatalf("family account as approver: %d", code)
	}
	if code, _ := w.login("kim").do("PUT", "/api/owner/media/approvers", map[string]any{"approvers": []map[string]any{{"seerr_id": 9, "account": "kim"}}}); code != 403 {
		t.Fatalf("non-owner edited approvers: %d", code)
	}
	if code, _ := wiz.do("PUT", "/api/owner/media/approvers", map[string]any{"approvers": []map[string]any{{"seerr_id": 9, "account": "Kim"}}}); code != 200 {
		t.Fatalf("save: %d", code)
	}
	if code, _ := w.login("sam").do("POST", "/api/media/requests/21/answer", yes); code != 403 {
		t.Fatalf("family member who isn't an approver answered: %d", code)
	}
	kim := w.login("kim")
	if _, b := kim.do("GET", "/api/media/requests", nil); b["can_answer"] != true {
		t.Fatalf("kim should be an approver: %v", b)
	}
	if code, b := kim.do("POST", "/api/media/requests/21/answer", yes); code != 200 || !strings.Contains(str(b["says"]), "approved") {
		t.Fatalf("approve: %d %v", code, b)
	}
	if code, _ := kim.do("POST", "/api/media/requests/22/answer", yes); code != 403 {
		t.Fatalf("someone else's ask (the owner's) answered: %d", code)
	}
	if code, _ := kim.do("POST", "/api/media/requests/23/answer", yes); code != 409 {
		t.Fatalf("already answered: %d", code)
	}
	if code, _ := kim.do("POST", "/api/media/requests/21/answer", map[string]any{}); code != 400 {
		t.Fatalf("no answer: %d", code)
	}
	if code, b := w.login("wizard").do("POST", "/api/media/requests/21/answer", map[string]any{"yes": false}); code != 200 || !strings.Contains(str(b["says"]), "declined") {
		t.Fatalf("owner decline: %d %v", code, b)
	}
	if code, _ := w.login("alex").do("POST", "/api/media/requests/21/answer", yes); code != 403 {
		t.Fatalf("friend answered: %d", code)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.answers, ",") != "21 approve as 1,21 decline as 1" {
		t.Fatalf("answers: %v", f.answers)
	}
}

func TestTitan_RequestsWithNoLimit(t *testing.T) {
	w, f := mediaWorld(t)
	w.app.Cfg.Media.Requests.PerHour = 0
	sam := w.login("sam")
	for i := 0; i < 4; i++ {
		if code, b := sam.do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 5}); code != 200 {
			t.Fatalf("ask %d: %d %v", i, code, b)
		}
	}
	if _, b := sam.do("GET", "/api/media/requests", nil); b["left_this_hour"] != float64(-1) {
		t.Fatalf("left: %v", b["left_this_hour"])
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.asks) != 4 {
		t.Fatalf("asks: %d", len(f.asks))
	}
}

func TestTitan_PopularShowsFiftyAndPostersFallBackToTMDB(t *testing.T) {
	w, _ := mediaWorld(t)
	sam := w.login("sam")
	code, b := sam.do("GET", "/api/media/search", nil)
	if code != 200 || len(b["results"].([]any)) != 50 || b["trending"] != true {
		t.Fatalf("popular: %d %d", code, len(b["results"].([]any)))
	}
	var gotKey []string
	tm := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		gotKey = append(gotKey, r.Header.Get("X-Api-Key"))
		if r.URL.Path != "/t/p/w300_and_h450_face/zzz.jpg" {
			rw.WriteHeader(404)
			return
		}
		rw.Header().Set("Content-Type", "image/jpeg")
		rw.Write([]byte("TMDB"))
	}))
	defer tm.Close()
	old := tmdbImages
	tmdbImages = tm.URL
	defer func() { tmdbImages = old }()
	if code, body, _ := raw(sam, "/api/media/seerr-img?p=/zzz.jpg"); code != 200 || body != "TMDB" {
		t.Fatalf("fallback: %d %q", code, body)
	}
	if code, body, _ := raw(sam, "/api/media/seerr-img?p=/abc.jpg"); code != 200 || body != "JPEG" {
		t.Fatalf("seerr first: %d %q", code, body)
	}
	if len(gotKey) != 1 || gotKey[0] != "" {
		t.Fatalf("the Seerr key went to TMDB: %v", gotKey)
	}
}

func TestTitan_AutoApproveApprovesEachAsk(t *testing.T) {
	w, f := mediaWorld(t)
	w.app.Cfg.Media.Requests.AutoApprove = true
	sam := w.login("sam")
	code, b := sam.do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": 5})
	if code != 200 || !strings.Contains(str(b["says"]), "on its way") {
		t.Fatalf("ask: %d %v", code, b)
	}
	if _, l := w.login("wizard").do("GET", "/api/media/requests", nil); l["can_answer"] != false || l["auto_approve"] != true {
		t.Fatalf("no buttons when auto: %v", l)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Join(f.answers, ",") != "41 approve as 1" {
		t.Fatalf("answers: %v", f.answers)
	}
}

func TestTitan_AutoApprovedAsksWaitForTheOwnersKeepOrRemove(t *testing.T) {
	w, f := mediaWorld(t)
	withDevices(t, w)
	w.app.Cfg.Media.Requests.AutoApprove = true
	w.app.Cfg.Media.Requests.PerHour = 0
	sam := w.login("sam")
	for _, id := range []int{5, 2, 7} {
		if code, b := sam.do("POST", "/api/media/requests", map[string]any{"kind": "movie", "id": id}); code != 200 {
			t.Fatalf("ask %d: %d %v", id, code, b)
		}
	}
	notes, _ := w.app.DB.Notes(context.Background())
	tagged := 0
	for _, n := range notes {
		if n.Kind == "plex_request" && strings.Contains(n.Text, "(request #4") {
			tagged++
		}
	}
	if tagged != 3 {
		t.Fatalf("the owner gets an alert per ask: %v", notes)
	}

	// Only owners who are people see or answer the list.
	if code, _ := sam.do("GET", "/api/owner/media/review", nil); code != 403 {
		t.Fatalf("non-owner list: %d", code)
	}
	if code, _ := w.tablet(ownerKey).do("POST", "/api/owner/media/review/41", map[string]any{"keep": false}); code != 403 {
		t.Fatalf("an owner tablet must not remove: %d", code)
	}
	wiz := w.login("wizard")
	code, l := wiz.do("GET", "/api/owner/media/review", nil)
	list, _ := l["review"].([]any)
	if code != 200 || len(list) != 3 {
		t.Fatalf("list: %d %v", code, l)
	}
	first, _ := list[0].(map[string]any)
	if first["by"] != "sam" || first["tmdb_id"] == float64(0) {
		t.Fatalf("row: %v", first)
	}

	// Keep: nothing goes to Seerr.
	if code, b := wiz.do("POST", "/api/owner/media/review/41", map[string]any{"keep": true}); code != 200 || !strings.Contains(str(b["says"]), "kept") {
		t.Fatalf("keep: %d %v", code, b)
	}
	// Remove: the request and its media record go, as the approving admin.
	if code, b := wiz.do("POST", "/api/owner/media/review/42", map[string]any{"keep": false}); code != 200 || !strings.Contains(str(b["says"]), "removed") {
		t.Fatalf("remove: %d %v", code, b)
	}
	if code, _ := wiz.do("POST", "/api/owner/media/review/42", map[string]any{"keep": false}); code != 404 {
		t.Fatalf("answered twice: %d", code)
	}
	// Already on Plex: only the request goes.
	if code, b := wiz.do("POST", "/api/owner/media/review/43", map[string]any{"keep": false}); code != 200 || !strings.Contains(str(b["says"]), "stays on Plex") {
		t.Fatalf("on plex: %d %v", code, b)
	}
	f.mu.Lock()
	got := strings.Join(f.answers, ",")
	f.mu.Unlock()
	if got != "41 approve as 1,42 approve as 1,43 approve as 1,delete request/42 as 1,delete media/62/file as 1,delete media/62 as 1,delete request/43 as 1" {
		t.Fatalf("seerr calls: %v", got)
	}
	if _, l := wiz.do("GET", "/api/owner/media/review", nil); len(l["review"].([]any)) != 0 {
		t.Fatalf("both answered: %v", l)
	}
	notes, _ = w.app.DB.Notes(context.Background())
	for _, n := range notes {
		if n.Kind == "plex_request" {
			t.Fatalf("answered alerts are done: %v", n)
		}
	}
}
