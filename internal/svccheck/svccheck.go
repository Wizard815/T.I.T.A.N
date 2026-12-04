// Package svccheck holds deep service checks in the Checkmk style: each one
// asks a service's own API how it is doing and answers OK, WARN, CRIT or
// UNKNOWN, with one summary line, a few detail lines and numbers (metrics)
// that can be graphed.
//
// The ideas come from NetworkChuck's Checkmk guide (check_homeassistant,
// check_plex and the Hermes local check). Checkmk itself isn't used.
//
// The package uses only the standard library and knows nothing about the app
// it runs in, so the same file set is kept in T.I.T.A.N and Overseer (and
// A.U.T.O, if it joins T.I.T.A.N). Change it in one, copy it to the others.
package svccheck

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// State is a check's verdict. The numbers match Checkmk and Nagios.
type State int

const (
	OK      State = 0
	Warn    State = 1
	Crit    State = 2
	Unknown State = 3 // the check couldn't tell (bad config)
)

func (s State) String() string {
	switch s {
	case OK:
		return "OK"
	case Warn:
		return "WARN"
	case Crit:
		return "CRIT"
	}
	return "UNKNOWN"
}

// MarshalText makes a State read as "OK", "WARN" ... in JSON.
func (s State) MarshalText() ([]byte, error) { return []byte(s.String()), nil }

// Worse is the worse of two states. UNKNOWN sits between WARN and CRIT, as
// in Checkmk.
func Worse(a, b State) State {
	rank := func(s State) int { return map[State]int{OK: 0, Warn: 1, Unknown: 2, Crit: 3}[s] }
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// Limit says when a number turns WARN and CRIT: at or above each. A zero
// limit is not used, so Limit{} never warns.
type Limit struct {
	Warn float64 `yaml:"warn" json:"warn,omitempty"`
	Crit float64 `yaml:"crit" json:"crit,omitempty"`
}

// Of is the state for v.
func (l Limit) Of(v float64) State {
	switch {
	case l.Crit > 0 && v >= l.Crit:
		return Crit
	case l.Warn > 0 && v >= l.Warn:
		return Warn
	}
	return OK
}

func pick(l *Limit, def Limit) Limit {
	if l == nil {
		return def
	}
	return *l
}

// Metric is one number from a check, like Checkmk's performance data.
type Metric struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
	Warn  float64 `json:"warn,omitempty"`
	Crit  float64 `json:"crit,omitempty"`
}

// Result is one check's answer.
type Result struct {
	Check   string   `json:"check"` // homeassistant, house, plex, hermes
	State   State    `json:"state"`
	Summary string   `json:"summary"`
	Lines   []string `json:"lines,omitempty"`
	Metrics []Metric `json:"metrics,omitempty"`
}

// Line is the Nagios-style one-liner: "WARN - summary | a=1 b=2".
func (r Result) Line() string {
	var perf []string
	for _, m := range r.Metrics {
		p := fmt.Sprintf("%s=%g", m.Name, m.Value)
		if m.Warn > 0 || m.Crit > 0 {
			p += fmt.Sprintf(";%g;%g", m.Warn, m.Crit)
		}
		perf = append(perf, p)
	}
	s := r.State.String() + " - " + r.Summary
	if len(perf) > 0 {
		s += " | " + strings.Join(perf, " ")
	}
	return s
}

func (r *Result) metric(name string, v float64, l ...Limit) {
	m := Metric{Name: name, Value: v}
	if len(l) > 0 {
		m.Warn, m.Crit = l[0].Warn, l[0].Crit
	}
	r.Metrics = append(r.Metrics, m)
}

// raise makes the result at least s.
func (r *Result) raise(s State) { r.State = Worse(r.State, s) }

// httpError is a non-2xx answer.
type httpError struct{ code int }

func (e httpError) Error() string { return fmt.Sprintf("answered %d", e.code) }

func statusOf(err error) int {
	if e, ok := err.(httpError); ok {
		return e.code
	}
	return 0
}

func getJSON(ctx context.Context, c *http.Client, u string, header map[string]string, v any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	for k, val := range header {
		req.Header.Set(k, val)
	}
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		return httpError{resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(v)
}

// short trims a Go network error to its last part ("connection refused").
func short(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i >= 0 && i < len(s)-2 {
		s = s[i+2:]
	}
	return s
}

// list shows up to n names and how many more.
func list(names []string, n int) string {
	if len(names) <= n {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:n], ", ") + fmt.Sprintf(" and %d more", len(names)-n)
}

var notWord = regexp.MustCompile(`[^a-z0-9]+`)

// slug makes a metric name part: "TV Shows" -> "tv_shows".
func slug(s string) string {
	return strings.Trim(notWord.ReplaceAllString(strings.ToLower(s), "_"), "_")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func trimURL(u string) string { return strings.TrimRight(strings.TrimSpace(u), "/") }
