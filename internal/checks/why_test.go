package checks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wizard815/titan/internal/config"
)

func rel(quality, source, title string, why ...string) map[string]any {
	return map[string]any{"title": title, "rejected": len(why) > 0, "rejections": why,
		"quality": map[string]any{"quality": map[string]any{"name": quality, "source": source}}}
}

func TestChecks_WhyNotOnPlex(t *testing.T) {
	searches := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/radarr/api/v3/queue", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"records":[]}`)) })
	mux.HandleFunc("/radarr/api/v3/movie", func(w http.ResponseWriter, r *http.Request) {
		m := func(id int, title string, year int, file, out bool) map[string]any {
			return map[string]any{"id": id, "title": title, "year": year, "monitored": true, "hasFile": file, "isAvailable": out, "digitalRelease": "2027-03-02T00:00:00Z"}
		}
		json.NewEncoder(w).Encode([]any{
			m(1, "Werwulf", 2026, false, true), m(2, "Dune: Part Three", 2026, false, false), m(3, "Heat", 1995, true, true),
			m(4, "Sinners", 2025, false, true), m(5, "Nothing Yet", 2026, false, true), m(6, "Nosferatu", 1922, true, true),
		})
	})
	mux.HandleFunc("/radarr/api/v3/release", func(w http.ResponseWriter, r *http.Request) {
		searches++
		var out []any
		switch r.URL.Query().Get("movieId") {
		case "1":
			out = []any{
				rel("TELESYNC", "telesync", "Werwulf.2026.TS", "TELESYNC is not wanted in profile"),
				rel("CAM", "cam", "Werwulf 2026 CAM", "CAM is not wanted in profile"),
				rel("Unknown", "unknown", "Werwulf.2026.HDCAM-x", "Unknown quality"),
				rel("WEBDL-1080p", "webdl", "Other.Film", "Unknown Movie. Unable to identify correct movie"),
			}
		case "4":
			out = []any{rel("CAM", "cam", "Sinners CAM", "no"), rel("Bluray-2160p", "bluray", "Sinners 2160p", "81 GB is larger than maximum allowed 30 GB")}
		}
		json.NewEncoder(w).Encode(out)
	})
	mux.HandleFunc("/seerr/api/v1/request/count", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	mux.HandleFunc("/seerr/api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, "+") {
			w.WriteHeader(400)
			return
		}
		w.Write([]byte(`{"results":[
			{"title":"Nosferatu","releaseDate":"2024-12-25","mediaInfo":{"status":2,"requests":[{"status":1}]}},
			{"title":"The Odyssey","releaseDate":"2026-07-17"}]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	r := &Runner{HTTP: srv.Client(), Cfg: &config.Config{Pipeline: &config.Pipeline{
		Seerr:  &config.Source{URL: srv.URL + "/seerr"},
		Radarr: &config.Source{URL: srv.URL + "/radarr"},
	}}}
	for title, want := range map[string]string{
		"Werwulf 2026":     "only copies of Werwulf (2026) out there are cam quality (3 found",
		"dune part three":  "isn't out to download yet. Digital release: 2 March 2027",
		"Heat":             "has already been downloaded",
		"Sinners":          "none passes the download rules (1 are cam quality). Main reasons: 81 GB is larger",
		"Nothing Yet":      "No copies of Nothing Yet (2026) can be found",
		"Nosferatu (2024)": "still waiting for approval",
		"The Odyssey":      "hasn't been requested yet",
		"Made Up Film":     "may never have been asked for",
	} {
		rep, err := r.Pipeline(context.Background(), title)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(rep.Match, want) {
			t.Errorf("%s: %q, want %q", title, rep.Match, want)
		}
	}
	// Asking again soon doesn't search the indexers again.
	n := searches
	r.Pipeline(context.Background(), "werwulf")
	if searches != n {
		t.Errorf("searched again: %d then %d", n, searches)
	}
}

func TestChecks_WhyShowEpisodeMissing(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v3/queue", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"records":[]}`)) })
	mux.HandleFunc("/api/v3/series", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"id":7,"title":"Andor","year":2022,"monitored":true}]`))
	})
	mux.HandleFunc("/api/v3/episode", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"id":1,"seasonNumber":1,"episodeNumber":1,"hasFile":true,"monitored":true,"airDateUtc":"2022-09-21T00:00:00Z"},
			{"id":2,"seasonNumber":1,"episodeNumber":2,"monitored":true,"airDateUtc":"2022-09-28T00:00:00Z"},
			{"id":3,"seasonNumber":1,"episodeNumber":3,"monitored":true,"airDateUtc":"2099-01-01T00:00:00Z"}]`))
	})
	mux.HandleFunc("/api/v3/release", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("episodeId") != "2" {
			t.Errorf("searched %s", r.URL.RawQuery)
		}
		w.Write([]byte(`[]`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	r := &Runner{HTTP: srv.Client(), Cfg: &config.Config{Pipeline: &config.Pipeline{Sonarr: &config.Source{URL: srv.URL}}}}
	rep, err := r.Pipeline(context.Background(), "andor")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rep.Match, "No copies of Andor (2022) S1E2") {
		t.Fatal(rep.Match)
	}
}
