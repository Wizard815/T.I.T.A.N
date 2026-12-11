package svccheck

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Hermes asks a Hermes Agent's API server (the gateway's api_server
// platform, port 8642 by default) how it is doing. Without a key it can
// only see that the gateway answers. With the API key it also reads
// /health/detailed (gateway state, chat platforms, readiness probes) and
// /api/jobs (scheduled jobs).
//
// The key is Hermes's full API_SERVER_KEY: Hermes has no read-only key yet.
// Give it only to an app you trust with Hermes.
type Hermes struct {
	URL string // e.g. http://hermes-box:8642
	Key string // optional
	// Stale: how old Hermes's own status file may get before it counts as
	// frozen (WARN). Default 10 min.
	Stale time.Duration
	// SkipJobs leaves the scheduled jobs out.
	SkipJobs bool
	Now      func() time.Time
}

func (o Hermes) get(ctx context.Context, c *http.Client, path string, v any) error {
	h := map[string]string{}
	if o.Key != "" {
		h["Authorization"] = "Bearer " + o.Key
	}
	return getJSON(ctx, c, trimURL(o.URL)+path, h, v)
}

func (o Hermes) Check(ctx context.Context, c *http.Client) Result {
	r := Result{Check: "hermes"}
	if o.URL == "" {
		r.State, r.Summary = Unknown, "No Hermes address set"
		return r
	}
	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	var h struct {
		Status  string `json:"status"`
		Version string `json:"version"`
	}
	if err := o.get(ctx, c, "/health", &h); err != nil {
		r.State, r.Summary = Crit, "Hermes isn't answering: "+short(err)
		return r
	}
	name := strings.TrimSpace("Hermes " + h.Version)
	if o.Key == "" {
		r.Summary = name + " is answering"
		r.Lines = []string{"Give T.I.T.A.N or Overseer Hermes's API key to see chat platforms and scheduled jobs"}
		return r
	}

	var d struct {
		Status    string `json:"status"`
		Readiness struct {
			Checks map[string]struct {
				Status string `json:"status"`
				Detail string `json:"detail"`
				Used   any    `json:"used_percent"`
			} `json:"checks"`
		} `json:"readiness"`
		GatewayState string `json:"gateway_state"`
		Platforms    map[string]struct {
			State  string `json:"state"`
			Status string `json:"status"`
		} `json:"platforms"`
		ActiveAgents any `json:"active_agents"`
		MetricsToday struct {
			Requests     float64 `json:"requests"`
			Messages     float64 `json:"messages"`
			Tokens       float64 `json:"tokens"`
			LatencyP95MS float64 `json:"latency_p95_ms"`
		} `json:"metrics_today"`
		UpdatedAt string `json:"updated_at"`
	}
	if err := o.get(ctx, c, "/health/detailed", &d); err != nil {
		r.State = Warn
		if s := statusOf(err); s == 401 || s == 403 {
			r.Summary = name + " is answering but turned the API key down"
		} else {
			r.Summary = name + " is answering but its details didn't load: " + short(err)
		}
		return r
	}

	// The gateway itself.
	gw := d.GatewayState
	if gw == "" {
		gw = "unknown"
	}
	if gw != "running" && gw != "draining" {
		r.raise(Crit)
	}
	sum := name + ": gateway " + gw

	// Chat platforms (Telegram, Discord, Mattermost ...).
	var up, down []string
	for p, st := range d.Platforms {
		s := st.State
		if s == "" {
			s = st.Status
		}
		s = strings.ToLower(s)
		if s == "connected" || s == "running" || s == "ok" {
			up = append(up, p)
		} else {
			down = append(down, p)
		}
	}
	sort.Strings(down)
	if len(d.Platforms) > 0 {
		sum += fmt.Sprintf(", %d of %d platforms connected", len(up), len(d.Platforms))
	}
	if len(down) > 0 {
		r.raise(Warn)
		r.Lines = append(r.Lines, "Not connected: "+list(down, 5))
	}

	// Readiness probes: state db, config, disk, model ...
	var bad []string
	for k, v := range d.Readiness.Checks {
		if v.Status != "" && v.Status != "ok" {
			b := strings.ReplaceAll(k, "_", " ") + " " + v.Status
			if v.Detail != "" {
				b += " (" + v.Detail + ")"
			} else if u, ok := v.Used.(float64); ok {
				b += fmt.Sprintf(" (%g%% used)", u)
			}
			bad = append(bad, b)
		}
	}
	sort.Strings(bad)
	if len(bad) > 0 {
		r.raise(Warn)
		r.Lines = append(r.Lines, "Needs a look: "+strings.Join(bad, ", "))
	}

	// A status file that stopped being written means a frozen gateway.
	if t, err := time.Parse(time.RFC3339Nano, d.UpdatedAt); err == nil {
		stale := o.Stale
		if stale <= 0 {
			stale = 10 * time.Minute
		}
		age := now().Sub(t)
		r.metric("status_age_seconds", age.Seconds(), Limit{Warn: stale.Seconds()})
		if age > stale {
			r.raise(Warn)
			r.Lines = append(r.Lines, fmt.Sprintf("Hermes last wrote its status %d min ago; it may be stuck", int(age.Minutes())))
		}
	}

	active := 0.0
	switch v := d.ActiveAgents.(type) {
	case float64:
		active = v
	case []any:
		active = float64(len(v))
	case map[string]any:
		active = float64(len(v))
	}
	r.metric("active_agents", active)
	r.metric("platforms", float64(len(d.Platforms)))
	r.metric("platforms_connected", float64(len(up)))
	r.metric("api_requests_today", d.MetricsToday.Requests)
	r.metric("api_tokens_today", d.MetricsToday.Tokens)
	r.metric("api_latency_p95_ms", d.MetricsToday.LatencyP95MS)

	// Scheduled jobs.
	if !o.SkipJobs {
		var j struct {
			Jobs []struct {
				Name          string `json:"name"`
				Enabled       *bool  `json:"enabled"`
				State         string `json:"state"`
				LastStatus    string `json:"last_status"`
				FailureStreak int    `json:"failure_streak"`
			} `json:"jobs"`
		}
		err := o.get(ctx, c, "/api/jobs", &j)
		switch {
		case statusOf(err) == 501:
			// this Hermes has no scheduler
		case err != nil:
			r.Lines = append(r.Lines, "Scheduled jobs didn't load: "+short(err))
		default:
			enabled := 0
			var failing []string
			for _, x := range j.Jobs {
				if x.Enabled != nil && !*x.Enabled || x.State == "paused" {
					continue
				}
				enabled++
				if x.LastStatus == "error" || x.FailureStreak > 0 {
					failing = append(failing, x.Name)
				}
			}
			sort.Strings(failing)
			r.metric("jobs", float64(enabled))
			r.metric("jobs_failing", float64(len(failing)), Limit{Warn: 1})
			if len(failing) > 0 {
				r.raise(Warn)
				r.Lines = append(r.Lines, fmt.Sprintf("%d of %d scheduled jobs failing: %s", len(failing), enabled, list(failing, 5)))
			} else if enabled > 0 {
				sum += fmt.Sprintf(", %d scheduled %s fine", enabled, plural(enabled, "job", "jobs"))
			}
		}
	}
	if d.MetricsToday.Requests > 0 {
		r.Lines = append(r.Lines, fmt.Sprintf("%g API requests today, p95 %g ms", d.MetricsToday.Requests, d.MetricsToday.LatencyP95MS))
	}
	r.Summary = sum
	return r
}
