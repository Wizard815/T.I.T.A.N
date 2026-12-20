package web

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/wizard815/titan/internal/config"
)

type fakeMedia struct {
	mu       sync.Mutex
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
			"get_home_stats":     `[{"stat_id":"top_movies","rows":[{"title":"Moana 2","total_plays":7,"thumb":"/library/metadata/12/thumb/3"}]},{"stat_id":"top_users","rows":[{"friendly_name":"Sam","total_plays":30}]},{"stat_id":"last_watched","rows":[{"title":"Cars","friendly_name":"Kim","last_watch":"1700000000"}]}]`,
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
		io.WriteString(w, `{"results":[{"id":4,"mediaType":"movie","title":"Hot"}]}`)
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
		io.WriteString(w, `{}`)
	case r.URL.Path == "/seerr/api/v1/request":
		if r.URL.Query().Get("requestedBy") != "7" {
			w.WriteHeader(400)
			return
		}
		io.WriteString(w, `{"results":[{"status":1,"createdAt":"2026-12-20T10:00:00Z","media":{"tmdbId":2,"mediaType":"tv","status":2},"requestedBy":{"id":7}},{"status":2,"createdAt":"2026-12-20T10:00:00Z","media":{"tmdbId":1,"mediaType":"movie","status":5},"requestedBy":{"id":1}}]}`)
	case r.URL.Path == "/seerr/api/v1/tv/2":
		io.WriteString(w, `{"id":2,"name":"Moana Show","firstAirDate":"2026-01-01"}`)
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
		Requests: &config.Requests{Audience: config.Family, SeerrUser: 7, PerHour: 2}}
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
	for _, bad := range []string{"taut-secret", "Sam's TV", `"Sam"`, `"Kim"`, "Who watched most", "evil"} {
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
		if code != 200 || !strings.Contains(body, "Ask for a film or show") || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'self' http://ha.local:8123") {
			t.Fatalf("%s: %d %s", p, code, h.Get("Content-Security-Policy"))
		}
	}
}
