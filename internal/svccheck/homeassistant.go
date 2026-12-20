package svccheck

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// HomeAssistant asks Home Assistant's REST API (a long-lived access token)
// how it is doing.
type HomeAssistant struct {
	URL   string
	Token string
	// Cameras: how many unavailable cameras turn it WARN or CRIT. Default
	// WARN at 1.
	Cameras *Limit
	// Unavailable: how many unavailable entities (not counting cameras and
	// Ignore) turn it WARN or CRIT. Default off: most houses have a few.
	Unavailable *Limit
	// CountUnknown counts "unknown" as unavailable too. Buttons and scenes
	// sit at unknown by design, so it is off by default.
	CountUnknown bool
	// Ignore leaves these entity ids or whole domains out of the counts
	// (a dead plug in the shed you don't care about).
	Ignore []string
}

type haState struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

func (o HomeAssistant) get(ctx context.Context, c *http.Client, path string, v any) error {
	return getJSON(ctx, c, trimURL(o.URL)+path, map[string]string{"Authorization": "Bearer " + o.Token}, v)
}

func (o HomeAssistant) reach(err error) Result {
	r := Result{Check: "homeassistant", State: Crit}
	switch statusOf(err) {
	case 401, 403:
		r.Summary = "Home Assistant turned the token down. Make a new long-lived token in your HA profile"
	case 0:
		r.Summary = "Home Assistant isn't answering: " + short(err)
	default:
		r.Summary = "Home Assistant " + err.Error()
	}
	return r
}

func (o HomeAssistant) ignored(id string) bool {
	dom, _, _ := strings.Cut(id, ".")
	for _, x := range o.Ignore {
		if x == id || x == dom {
			return true
		}
	}
	return false
}

// Check is the health check: version and state, entities, unavailable
// ones by domain, cameras down and updates waiting.
func (o HomeAssistant) Check(ctx context.Context, c *http.Client) Result {
	if o.URL == "" || o.Token == "" {
		return Result{Check: "homeassistant", State: Unknown, Summary: "No Home Assistant address or token set"}
	}
	var cfg struct {
		Version string `json:"version"`
		State   string `json:"state"`
	}
	if err := o.get(ctx, c, "/api/config", &cfg); err != nil {
		return o.reach(err)
	}
	var states []haState
	if err := o.get(ctx, c, "/api/states", &states); err != nil {
		return o.reach(err)
	}
	r := Result{Check: "homeassistant"}
	dead := func(s string) bool { return s == "unavailable" || o.CountUnknown && s == "unknown" }
	var unavailable, unknown, cams, updates int
	var camsDown, updNames []string
	perDomain := map[string]int{}
	for _, s := range states {
		dom, name, _ := strings.Cut(s.EntityID, ".")
		if o.ignored(s.EntityID) {
			continue
		}
		switch s.State {
		case "unavailable":
			unavailable++
		case "unknown":
			unknown++
		}
		switch dom {
		case "camera":
			cams++
			if s.State == "unavailable" {
				camsDown = append(camsDown, friendly(s, name))
			}
			continue
		case "update":
			if s.State == "on" {
				updates++
				updNames = append(updNames, friendly(s, name))
			}
		}
		if dead(s.State) {
			perDomain[dom]++
		}
	}
	nDead := 0
	for _, n := range perDomain {
		nDead += n
	}
	camL := pick(o.Cameras, Limit{Warn: 1})
	deadL := pick(o.Unavailable, Limit{})
	r.raise(camL.Of(float64(len(camsDown))))
	r.raise(deadL.Of(float64(nDead)))
	if cfg.State != "" && cfg.State != "RUNNING" {
		r.raise(Crit)
	}

	sum := fmt.Sprintf("Home Assistant %s", cfg.Version)
	if cfg.State != "" && cfg.State != "RUNNING" {
		sum += " is " + strings.ToLower(strings.ReplaceAll(cfg.State, "_", " "))
	}
	sum += fmt.Sprintf(": %d entities, %d unavailable", len(states), nDead)
	if len(camsDown) > 0 {
		sum += fmt.Sprintf("; %d of %d cameras down", len(camsDown), cams)
	} else if cams == 1 {
		sum += "; 1 camera up"
	} else if cams > 1 {
		sum += fmt.Sprintf("; all %d cameras up", cams)
	}
	r.Summary = sum
	if len(camsDown) > 0 {
		sort.Strings(camsDown)
		r.Lines = append(r.Lines, "Cameras down: "+list(camsDown, 6))
	}
	if len(perDomain) > 0 {
		doms := make([]string, 0, len(perDomain))
		for d := range perDomain {
			doms = append(doms, d)
		}
		sort.Slice(doms, func(i, j int) bool {
			if perDomain[doms[i]] != perDomain[doms[j]] {
				return perDomain[doms[i]] > perDomain[doms[j]]
			}
			return doms[i] < doms[j]
		})
		var parts []string
		for _, d := range doms {
			parts = append(parts, fmt.Sprintf("%s %d", d, perDomain[d]))
		}
		r.Lines = append(r.Lines, "Unavailable by kind: "+list(parts, 5))
	}
	if updates > 0 {
		sort.Strings(updNames)
		r.Lines = append(r.Lines, fmt.Sprintf("%d %s waiting: %s", updates, plural(updates, "update", "updates"), list(updNames, 4)))
	}
	r.metric("entities", float64(len(states)))
	r.metric("unavailable", float64(nDead), deadL)
	r.metric("unknown", float64(unknown))
	r.metric("cameras", float64(cams))
	r.metric("cameras_unavailable", float64(len(camsDown)), camL)
	r.metric("updates", float64(updates))
	return r
}

func friendly(s haState, fallback string) string {
	if n, ok := s.Attributes["friendly_name"].(string); ok && n != "" {
		return n
	}
	return fallback
}

// House is the house check: lights on, the worst air reading of each kind,
// and motion in the last while. It only warns on air.
type House struct {
	URL, Token string
	CO2        *Limit        // ppm, default WARN 1000, CRIT 2000
	PM25       *Limit        // ug/m3, default WARN 35, CRIT 55
	Motion     time.Duration // window for motion events, default 1 h; negative = skip
	Now        func() time.Time
}

var airKinds = []struct{ class, metric, label, unit string }{
	{"carbon_dioxide", "co2_ppm", "CO2", "ppm"},
	{"pm25", "pm25", "PM2.5", "µg/m³"},
	{"pm10", "pm10", "PM10", "µg/m³"},
	{"volatile_organic_compounds_parts", "voc_ppb", "VOC", "ppb"},
}

func (o House) Check(ctx context.Context, c *http.Client) Result {
	ha := HomeAssistant{URL: o.URL, Token: o.Token}
	if o.URL == "" || o.Token == "" {
		return Result{Check: "house", State: Unknown, Summary: "No Home Assistant address or token set"}
	}
	var states []haState
	if err := ha.get(ctx, c, "/api/states", &states); err != nil {
		r := ha.reach(err)
		r.Check = "house"
		return r
	}
	r := Result{Check: "house"}
	lights, on := 0, 0
	air := map[string]float64{}
	motion := map[string]string{} // entity -> room
	for _, s := range states {
		dom, name, _ := strings.Cut(s.EntityID, ".")
		switch dom {
		case "light":
			if _, group := s.Attributes["entity_id"]; group {
				continue // a light group lists its bulbs; counting it would count them twice
			}
			lights++
			if s.State == "on" {
				on++
			}
		case "sensor":
			cls, _ := s.Attributes["device_class"].(string)
			v, err := strconv.ParseFloat(s.State, 64)
			if err != nil {
				continue
			}
			if old, ok := air[cls]; !ok || v > old {
				air[cls] = v
			}
		case "binary_sensor":
			if s.Attributes["device_class"] == "motion" {
				motion[s.EntityID] = strings.TrimSuffix(friendly(s, name), " Motion")
			}
		}
	}
	r.metric("lights", float64(lights))
	r.metric("lights_on", float64(on))
	limits := map[string]Limit{"co2_ppm": pick(o.CO2, Limit{Warn: 1000, Crit: 2000}), "pm25": pick(o.PM25, Limit{Warn: 35, Crit: 55})}
	var airTxt []string
	for _, k := range airKinds {
		v, ok := air[k.class]
		if !ok {
			continue
		}
		l := limits[k.metric]
		st := l.Of(v)
		r.raise(st)
		mark := ""
		if st != OK {
			mark = " (" + map[State]string{Warn: "high", Crit: "very high"}[st] + ")"
		}
		airTxt = append(airTxt, fmt.Sprintf("%s %g %s%s", k.label, v, k.unit, mark))
		r.metric(k.metric, v, l)
	}
	sum := fmt.Sprintf("%d of %d lights on", on, lights)
	if len(airTxt) > 0 {
		sum += "; air: " + strings.Join(airTxt, ", ")
	}
	if o.Motion >= 0 && len(motion) > 0 {
		win := o.Motion
		if win == 0 {
			win = time.Hour
		}
		now := time.Now
		if o.Now != nil {
			now = o.Now
		}
		ids := make([]string, 0, len(motion))
		for id := range motion {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		start := now().Add(-win).UTC().Format(time.RFC3339)
		var hist [][]struct {
			EntityID string `json:"entity_id"`
			State    string `json:"state"`
		}
		err := ha.get(ctx, c, "/api/history/period/"+url.PathEscape(start)+"?minimal_response&no_attributes&filter_entity_id="+url.QueryEscape(strings.Join(ids, ",")), &hist)
		if err != nil {
			r.Lines = append(r.Lines, "Motion history didn't load: "+short(err))
		} else {
			perRoom := map[string]int{}
			events := 0
			for _, series := range hist {
				if len(series) == 0 {
					continue
				}
				// minimal_response drops entity_id after the first row; the
				// first row is the state at the window's start, not an event.
				room := motion[series[0].EntityID]
				n := 0
				for _, h := range series[1:] {
					if h.State == "on" {
						n++
					}
				}
				if n > perRoom[room] { // a room seen by two sensors counts once
					perRoom[room] = n
				}
			}
			busiest, most := "", 0
			for room, n := range perRoom {
				events += n
				if n > most || n == most && room < busiest {
					busiest, most = room, n
				}
			}
			mins := int(win.Minutes())
			m := fmt.Sprintf("%d motion %s in the last %d min", events, plural(events, "event", "events"), mins)
			if most > 0 {
				m += fmt.Sprintf(", most in %s (%d)", busiest, most)
			}
			r.Lines = append(r.Lines, m)
			r.metric("motion_events", float64(events))
		}
	}
	r.Summary = sum
	return r
}
