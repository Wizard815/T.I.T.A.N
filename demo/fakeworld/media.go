package main

// Made-up Tautulli and Seerr for the Plex and Requests pages.

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type film struct {
	ID    int
	Kind  string // movie | tv
	Title string
	Year  string
	Info  string
	State int // Seerr media status: 0 none, 2 asked, 5 on Plex
}

var (
	mediaMu sync.Mutex
	films   = []film{
		{1, "movie", "Moana 2", "2024", "After receiving an unexpected call from her wayfinding ancestors, Moana journeys to the far seas of Oceania.", 5},
		{2, "movie", "The Wild Robot", "2024", "A robot washed ashore on an uninhabited island learns to adapt to the harsh surroundings.", 5},
		{3, "tv", "Bluey", "2018", "An inexhaustible six-year-old Blue Heeler dog turns everyday family life into extraordinary adventures.", 5},
		{4, "movie", "Paddington in Peru", "2024", "Paddington travels to Peru to visit his beloved Aunt Lucy.", 0},
		{5, "tv", "Severance", "2022", "Mark leads a team of office workers whose memories have been surgically divided between their work and personal lives.", 2},
		{6, "movie", "Dune: Part Two", "2024", "Paul Atreides unites with Chani and the Fremen while seeking revenge.", 5},
		{7, "movie", "Inside Out 2", "2024", "Joy, Sadness, Anger, Fear and Disgust make room for new emotions.", 0},
		{8, "tv", "The Bear", "2022", "A young chef comes home to run his family's sandwich shop.", 5},
		{9, "movie", "Wicked", "2024", "Elphaba and Glinda forge an unlikely friendship in the Land of Oz.", 0},
		{10, "tv", "Andor", "2022", "The rebel spy Cassian Andor in the years before Rogue One.", 4},
	}
	asked []map[string]any
)

func findFilm(id int) (film, bool) {
	for _, f := range films {
		if f.ID == id {
			return f, true
		}
	}
	return film{}, false
}

func tautulli(cmd string) string {
	now := time.Now().Unix()
	ago := func(h int) string { return strconv.FormatInt(now-int64(h)*3600, 10) }
	switch cmd {
	case "get_activity":
		return `{"stream_count":"3","stream_count_transcode":1,"total_bandwidth":"23400","sessions":[
		 {"media_type":"episode","title":"Sleepytime","grandparent_title":"Bluey","parent_media_index":"1","media_index":"10","grandparent_thumb":"/library/metadata/3/thumb/1","friendly_name":"Sam","progress_percent":"62","state":"playing","player":"Living room TV","platform":"Android TV","transcode_decision":"direct play","quality_profile":"Original"},
		 {"media_type":"movie","title":"Dune: Part Two","year":"2024","thumb":"/library/metadata/6/thumb/1","friendly_name":"Kim","progress_percent":"18","state":"paused","player":"Kim's iPad","platform":"iOS","transcode_decision":"transcode","quality_profile":"4 Mbps 720p"},
		 {"media_type":"track","title":"How Far I'll Go","grandparent_title":"Auli'i Cravalho","parent_title":"Moana (Soundtrack)","parent_thumb":"/library/metadata/1/thumb/1","friendly_name":"Alex","progress_percent":"40","state":"playing","player":"Plexamp","platform":"Plexamp","transcode_decision":"direct play"}]}`
	case "server_status":
		return `{"connected":true}`
	case "get_recently_added":
		return `{"recently_added":[
		 {"media_type":"movie","title":"Moana 2","year":"2024","added_at":"` + ago(2) + `","thumb":"/library/metadata/1/thumb/1","library_name":"Films"},
		 {"media_type":"episode","title":"Ice","grandparent_title":"The Bear","parent_media_index":"3","media_index":"1","added_at":"` + ago(5) + `","grandparent_thumb":"/library/metadata/8/thumb/1","library_name":"TV"},
		 {"media_type":"movie","title":"The Wild Robot","year":"2024","added_at":"` + ago(20) + `","thumb":"/library/metadata/2/thumb/1","library_name":"Films"},
		 {"media_type":"season","title":"Season 3","parent_title":"Bluey","added_at":"` + ago(30) + `","thumb":"/library/metadata/3/thumb/1","library_name":"Kids TV"},
		 {"media_type":"movie","title":"Dune: Part Two","year":"2024","added_at":"` + ago(52) + `","thumb":"/library/metadata/6/thumb/1","library_name":"Films"},
		 {"media_type":"album","title":"Moana (Soundtrack)","parent_title":"Various Artists","added_at":"` + ago(80) + `","thumb":"/library/metadata/1/thumb/1","library_name":"Music"},
		 {"media_type":"episode","title":"Ghosts","grandparent_title":"Andor","parent_media_index":"2","media_index":"1","added_at":"` + ago(100) + `","grandparent_thumb":"/library/metadata/10/thumb/1","library_name":"TV"}]}`
	case "get_libraries":
		return `[{"section_name":"Films","section_type":"movie","count":"812"},{"section_name":"TV","section_type":"show","count":"164","parent_count":"512","child_count":"7210"},{"section_name":"Kids TV","section_type":"show","count":"38","parent_count":"96","child_count":"2380"},{"section_name":"Music","section_type":"artist","count":"402","parent_count":"1220","child_count":"15890"}]`
	case "get_home_stats":
		return `[{"stat_id":"top_movies","rows":[{"title":"Moana 2","year":"2024","total_plays":14,"thumb":"/library/metadata/1/thumb/1"},{"title":"The Wild Robot","year":"2024","total_plays":9,"thumb":"/library/metadata/2/thumb/1"},{"title":"Dune: Part Two","year":"2024","total_plays":4,"thumb":"/library/metadata/6/thumb/1"}]},
		 {"stat_id":"top_tv","rows":[{"title":"Bluey","media_type":"show","total_plays":63,"thumb":"/library/metadata/3/thumb/1"},{"title":"The Bear","media_type":"show","total_plays":21,"thumb":"/library/metadata/8/thumb/1"},{"title":"Andor","media_type":"show","total_plays":12,"thumb":"/library/metadata/10/thumb/1"}]},
		 {"stat_id":"top_users","rows":[{"friendly_name":"Sam","total_plays":71},{"friendly_name":"Kim","total_plays":30},{"friendly_name":"Alex","total_plays":12}]},
		 {"stat_id":"top_platforms","rows":[{"platform":"Android TV","total_plays":80},{"platform":"iOS","total_plays":22},{"platform":"Plexamp","total_plays":11}]},
		 {"stat_id":"last_watched","rows":[{"title":"Bluey","media_type":"show","friendly_name":"Sam","last_watch":"` + ago(1) + `","thumb":"/library/metadata/3/thumb/1"},{"title":"Dune: Part Two","friendly_name":"Kim","last_watch":"` + ago(3) + `","thumb":"/library/metadata/6/thumb/1"}]}]`
	}
	return ""
}

var hues = []string{"#7a3b2e", "#2e5a7a", "#3f7a2e", "#6a2e7a", "#7a6a2e", "#2e7a6e", "#7a2e4b", "#44507a", "#7a4a2e", "#2e3f7a"}

// poster is a made-up SVG poster with the title on it.
func poster(w http.ResponseWriter, id int) {
	f, ok := findFilm(id)
	if !ok {
		f = film{Title: "?"}
	}
	words := strings.Fields(f.Title)
	var lines strings.Builder
	for i, wd := range words {
		fmt.Fprintf(&lines, `<text x="150" y="%d" text-anchor="middle" font-family="Georgia" font-size="34" fill="#f3e6d3">%s</text>`, 200+i*42, html.EscapeString(wd))
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" width="300" height="450"><defs><linearGradient id="g" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="%s"/><stop offset="1" stop-color="#140d08"/></linearGradient></defs><rect width="300" height="450" fill="url(#g)"/>%s</svg>`, hues[id%len(hues)], lines.String())
}

func addMedia(m *http.ServeMux) {
	m.HandleFunc("GET /tautulli/api/v2", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("cmd") == "pms_image_proxy" {
			var id int
			fmt.Sscanf(q.Get("img"), "/library/metadata/%d/", &id)
			poster(w, id)
			return
		}
		d := tautulli(q.Get("cmd"))
		if d == "" {
			w.WriteHeader(400)
			return
		}
		w.Write([]byte(`{"response":{"result":"success","data":` + d + `}}`))
	})
	// The owner's chat reads these (titan.yaml homelab:).
	for path, body := range map[string]string{
		"/ha/api/states":                               `[{"entity_id":"sensor.front_door_battery","state":"9","attributes":{"friendly_name":"Front door battery","device_class":"battery","unit_of_measurement":"%"}},{"entity_id":"light.hall","state":"unavailable","attributes":{"friendly_name":"Hall light"}}]`,
		"/argosui/api/overview":                        `{"serving":{"on":true},"pcs":[{"name":"unraid","cards":[{"name":"MI50","temp_c":71,"mem_used_gb":28}]}],"problems":[{"message":"codebox is offline"}]}`,
		"/forge/api/v1/repos/search":                   `{"data":[{"full_name":"demo/titan","open_pr_counter":1,"open_issues_count":2}]}`,
		"/forge/api/v1/repos/demo/titan/pulls":         `[{"number":3,"title":"Fix the night check"}]`,
		"/forge/api/v1/repos/demo/titan/actions/tasks": `{"workflow_runs":[{"name":"tests","status":"failure","head_branch":"main"}]}`,
		"/shop/api/runs":                               `{"runs":[{"id":"r7","caller":"fixer","kind":"job","state":"failed","error":"out of memory"}]}`,
	} {
		m.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) })
	}
	// A film with only cam copies out, for "why isn't it on Plex?".
	m.HandleFunc("GET /radarr/api/v3/queue", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"records":[]}`)) })
	m.HandleFunc("GET /radarr/api/v3/movie", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"id":1,"title":"Werwulf","year":2026,"monitored":true,"hasFile":false,"isAvailable":true,"inCinemas":"2026-12-24T00:00:00Z"}]`))
	})
	m.HandleFunc("GET /radarr/api/v3/release", func(w http.ResponseWriter, r *http.Request) {
		cam := `{"title":"Werwulf.2026.CAM","rejected":true,"rejections":["CAM is not wanted in profile"],"quality":{"quality":{"name":"CAM","source":"cam"}}}`
		w.Write([]byte("[" + cam + "," + cam + "," + cam + "]"))
	})
	m.HandleFunc("GET /seerr/api/v1/request/count", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"pending":1,"processing":2}`))
	})
	result := func(f film) map[string]any {
		out := map[string]any{"id": f.ID, "mediaType": f.Kind, "overview": f.Info, "posterPath": fmt.Sprintf("/p%d.jpg", f.ID)}
		if f.Kind == "tv" {
			out["name"], out["firstAirDate"] = f.Title, f.Year+"-01-01"
		} else {
			out["title"], out["releaseDate"] = f.Title, f.Year+"-01-01"
		}
		if f.State > 0 {
			out["mediaInfo"] = map[string]int{"status": f.State}
		}
		return out
	}
	list := func(w http.ResponseWriter, q string) {
		mediaMu.Lock()
		defer mediaMu.Unlock()
		res := []map[string]any{}
		for _, f := range films {
			if q == "" || strings.Contains(strings.ToLower(f.Title), strings.ToLower(q)) {
				res = append(res, result(f))
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"results": res})
	}
	m.HandleFunc("GET /seerr/api/v1/search", func(w http.ResponseWriter, r *http.Request) { list(w, r.URL.Query().Get("query")) })
	m.HandleFunc("GET /seerr/api/v1/discover/trending", func(w http.ResponseWriter, r *http.Request) { list(w, "") })
	m.HandleFunc("GET /seerr/api/v1/movie/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		f, _ := findFilm(id)
		json.NewEncoder(w).Encode(result(f))
	})
	m.HandleFunc("GET /seerr/api/v1/tv/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		f, _ := findFilm(id)
		json.NewEncoder(w).Encode(result(f))
	})
	m.HandleFunc("POST /seerr/api/v1/request", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		id, _ := b["mediaId"].(float64)
		mediaMu.Lock()
		defer mediaMu.Unlock()
		for i := range films {
			if films[i].ID == int(id) {
				if films[i].State > 1 {
					w.WriteHeader(409)
					w.Write([]byte(`{"message":"Request for this media already exists."}`))
					return
				}
				films[i].State = 2
			}
		}
		asked = append(asked, map[string]any{"id": 100 + len(asked), "status": 1, "createdAt": time.Now().UTC().Format(time.RFC3339), "media": map[string]any{"tmdbId": int(id), "mediaType": b["mediaType"], "status": 2}, "requestedBy": map[string]int{"id": 7}})
		w.WriteHeader(201)
		w.Write([]byte(`{}`))
	})
	m.HandleFunc("GET /seerr/api/v1/request", func(w http.ResponseWriter, r *http.Request) {
		mediaMu.Lock()
		defer mediaMu.Unlock()
		out := []map[string]any{{"id": 2, "status": 2, "createdAt": "2026-12-18T19:00:00Z", "media": map[string]any{"tmdbId": 5, "mediaType": "tv", "status": 3}, "requestedBy": map[string]int{"id": 7}},
			{"id": 1, "status": 5, "createdAt": "2026-12-12T19:00:00Z", "media": map[string]any{"tmdbId": 2, "mediaType": "movie", "status": 5}, "requestedBy": map[string]int{"id": 7}}}
		for i := len(asked) - 1; i >= 0; i-- {
			out = append([]map[string]any{asked[i]}, out...)
		}
		json.NewEncoder(w).Encode(map[string]any{"results": out})
	})
	m.HandleFunc("GET /seerr/api/v1/request/{id}", func(w http.ResponseWriter, r *http.Request) {
		mediaMu.Lock()
		defer mediaMu.Unlock()
		for _, q := range asked {
			if fmt.Sprint(q["id"]) == r.PathValue("id") {
				json.NewEncoder(w).Encode(q)
				return
			}
		}
		w.WriteHeader(404)
	})
	m.HandleFunc("POST /seerr/api/v1/request/{id}/{verb}", func(w http.ResponseWriter, r *http.Request) {
		mediaMu.Lock()
		defer mediaMu.Unlock()
		for _, q := range asked {
			if fmt.Sprint(q["id"]) == r.PathValue("id") {
				q["status"] = map[string]int{"approve": 2, "decline": 3}[r.PathValue("verb")]
			}
		}
		w.Write([]byte(`{}`))
	})
	m.HandleFunc("GET /seerr/api/v1/user", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"results":[{"id":1,"displayName":"Wizard","permissions":2},{"id":7,"displayName":"Family","permissions":32},{"id":9,"displayName":"Sam","permissions":32},{"id":11,"displayName":"Alex","permissions":48}]}`))
	})
	m.HandleFunc("GET /seerr/imageproxy/tmdb/t/p/w300_and_h450_face/{file}", func(w http.ResponseWriter, r *http.Request) {
		var id int
		fmt.Sscanf(r.PathValue("file"), "p%d.jpg", &id)
		poster(w, id)
	})
}
