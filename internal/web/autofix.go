package web

// Auto-fix: with the owner's switch on, T.I.T.A.N runs machine fixes through
// A.U.T.O when nobody has answered for a while. It is the one place a fix
// gets a Yes without a person, so the limits are all in code:
//
//   - off until an owner turns it on; quiet-all pauses it;
//   - it waits autoFixWait first, so the owner can answer;
//   - only a fix on that machine's A.U.T.O list (A.U.T.O checks), never
//     reboot or update_packages;
//   - each fix once a day, each problem once a day, three an hour, one at a
//     time; a fix the owner answered or that left the list is left alone;
//   - every one is logged and sent to the owner.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/gateway"
)

const (
	settingAutoFix = "autofix"
	autoFixWait    = 15 * time.Minute
	autoFixAgain   = 24 * time.Hour
	autoFixPerHour = 3
	autoFixBy      = "titan (auto-fix)"
)

var neverAutoFix = []string{"reboot", "update_packages"}

type autoFixState struct {
	On    bool             `json:"on"`
	Tried map[string]int64 `json:"tried,omitempty"` // fix or problem -> when
	Runs  []int64          `json:"runs,omitempty"`  // fixes in the last hour
}

func (a *App) autoFixLoad(ctx context.Context) (s autoFixState, err error) {
	v, ok, err := a.DB.Setting(ctx, settingAutoFix)
	if ok && err == nil {
		err = json.Unmarshal([]byte(v), &s)
	}
	if s.Tried == nil {
		s.Tried = map[string]int64{}
	}
	return s, err
}

// autoFixSave changes the saved state under a lock.
func (a *App) autoFixSave(ctx context.Context, change func(*autoFixState)) error {
	a.autoFixMu.Lock()
	defer a.autoFixMu.Unlock()
	s, err := a.autoFixLoad(ctx)
	if err != nil {
		return err
	}
	now := time.Now()
	for k, at := range s.Tried {
		if now.Sub(time.Unix(at, 0)) >= autoFixAgain {
			delete(s.Tried, k)
		}
	}
	s.Runs = slices.DeleteFunc(s.Runs, func(at int64) bool { return now.Sub(time.Unix(at, 0)) >= time.Hour })
	change(&s)
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return a.DB.SetSetting(ctx, settingAutoFix, string(b))
}

// autoFixGet and autoFixPut are the switch on the A.U.T.O tab.
func (a *App) autoFixGet(w http.ResponseWriter, r *http.Request) {
	s, err := a.autoFixLoad(r.Context())
	if err != nil {
		fail(w, 500, "Couldn't read the switch.")
		return
	}
	writeJSON(w, 200, map[string]any{"on": s.On, "wait_minutes": int(autoFixWait.Minutes())})
}

func (a *App) autoFixPut(w http.ResponseWriter, r *http.Request) {
	var b struct {
		On bool `json:"on"`
	}
	u := userFrom(r)
	if a.Devices.Is(u.Name) {
		fail(w, 403, "A tablet can't change this. Do it on your own phone or computer.")
		return
	}
	if readJSON(r, &b) != nil {
		fail(w, 400, "Send {on: true} or {on: false}.")
		return
	}
	if err := a.autoFixSave(r.Context(), func(s *autoFixState) { s.On = b.On }); err != nil {
		fail(w, 500, "Couldn't save the switch.")
		return
	}
	slog.Info("auto-fix switch", "on", b.On, "by", u.Name)
	a.event(r.Context(), "auto_fix", map[string]any{"who": a.who(u.Name), "on": b.On})
	writeJSON(w, 200, map[string]any{"on": b.On})
}

// AutoFix looks every few minutes until ctx ends.
func (a *App) AutoFix(ctx context.Context) {
	if !a.autoOn() {
		return
	}
	seen := &autoFixSeen{}
	t := time.NewTicker(3 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.autoFixPass(ctx, seen, time.Now())
		}
	}
}

// autoFixSeen is when each thing was first seen. A restart starts the wait
// again, which only makes it more careful.
type autoFixSeen struct {
	since   map[string]time.Time
	waiting map[string]bool // fixes that were waiting last time
}

var (
	waitingLine = regexp.MustCompile(`^- fix waiting for Wizard on (.+?): ([a-z_]+) ([^()]*?) *\(`)
	problemLine = regexp.MustCompile(`^- (?:crit|warn) on (.+?): (.+?)(?: \[decided .*)?$`)
	digits      = regexp.MustCompile(`\d+(\.\d+)?`)
)

type machineFix struct{ machine, action, target, why string }

func (f machineFix) key() string { return "fix|" + f.machine + "|" + f.action + "|" + f.target }

// autoFixPass runs at most one fix.
func (a *App) autoFixPass(ctx context.Context, seen *autoFixSeen, now time.Time) {
	s, err := a.autoFixLoad(ctx)
	if err != nil || !s.On || a.quiet(ctx, "*") {
		*seen = autoFixSeen{}
		return
	}
	run, err := a.autoRun(ctx, gateway.Request{Op: "problems", By: autoFixBy}, func(string) bool { return false })
	if err != nil || run.Error != nil {
		slog.Warn("auto-fix: A.U.T.O", "err", err)
		return
	}
	var waiting []machineFix
	var problems [][2]string
	for _, l := range strings.Split(run.Output, "\n") {
		if m := waitingLine.FindStringSubmatch(l); m != nil {
			waiting = append(waiting, machineFix{machine: m[1], action: m[2], target: strings.TrimSpace(m[3])})
		} else if m := problemLine.FindStringSubmatch(l); m != nil {
			problems = append(problems, [2]string{m[1], m[2]})
		}
	}
	since := map[string]time.Time{}
	due := func(k string) bool {
		t, ok := seen.since[k]
		if !ok {
			t = now
		}
		since[k] = t
		return now.Sub(t) >= autoFixWait
	}
	still := map[string]bool{}
	var todo *machineFix
	for _, f := range waiting {
		still[f.key()] = true
		if due(f.key()) && todo == nil && s.Tried[f.key()] == 0 {
			todo = &machineFix{f.machine, f.action, f.target, "nobody answered for " + autoFixWait.String()}
		}
	}
	// A waiting fix that went away was answered or withdrawn: leave it.
	for k := range seen.waiting {
		if !still[k] {
			a.autoFixSave(ctx, func(s *autoFixState) { s.Tried[k] = now.Unix() })
			s.Tried[k] = now.Unix()
		}
	}
	var problem, problemKey string
	for _, p := range problems {
		k := "problem|" + p[0] + "|" + digits.ReplaceAllString(p[1], "N")
		// A machine with a fix already waiting is handled above.
		busy := slices.ContainsFunc(waiting, func(f machineFix) bool { return f.machine == p[0] })
		if due(k) && problemKey == "" && !busy && s.Tried[k] == 0 {
			problem, problemKey = p[1], k
		}
	}
	seen.since, seen.waiting = since, still
	if len(s.Runs) >= autoFixPerHour && now.Sub(time.Unix(s.Runs[len(s.Runs)-autoFixPerHour], 0)) < time.Hour {
		return
	}
	if todo == nil && problemKey != "" {
		machine := strings.Split(problemKey, "|")[1]
		todo = a.autoFixPick(ctx, machine, problem)
		if todo == nil {
			return
		}
		a.autoFixSave(ctx, func(s *autoFixState) { s.Tried[problemKey] = now.Unix() })
	}
	if todo == nil || s.Tried[todo.key()] != 0 || slices.Contains(neverAutoFix, todo.action) {
		return
	}
	a.autoFixRun(ctx, *todo, now)
}

// autoFixPick asks the model for one fix for a problem nobody has offered
// one for. nil when it picks none or can't be asked (the problem is then
// looked at again next time, unless it said none).
func (a *App) autoFixPick(ctx context.Context, machine, problem string) *machineFix {
	if a.Agent == nil || a.Agent.Models == nil || !a.Agent.Models.Switch.On() {
		return nil
	}
	run, err := a.autoRun(ctx, gateway.Request{Op: "machine", By: autoFixBy, Args: map[string]string{"machine": machine}},
		func(string) bool { return false })
	if err != nil || run.Error != nil {
		return nil
	}
	p, err := a.Agent.PickFix(ctx, problem, report(run.Output))
	if err != nil {
		slog.Warn("auto-fix: model", "err", err)
		return nil
	}
	if p.Action == "" {
		// Not one a listed action cures: tell the owner once.
		k := "problem|" + machine + "|" + digits.ReplaceAllString(problem, "N")
		a.autoFixSave(ctx, func(s *autoFixState) { s.Tried[k] = time.Now().Unix() })
		a.note(ctx, "auto_fix", "titan", "No fix for "+machine+": "+problem+". "+p.Why)
		return nil
	}
	return &machineFix{machine, p.Action, p.Target, p.Why}
}

// autoFixRun offers the fix, says Yes and reports how it went.
func (a *App) autoFixRun(ctx context.Context, f machineFix, now time.Time) {
	// Marked before it runs, so a crash can't make it a loop.
	if err := a.autoFixSave(ctx, func(s *autoFixState) {
		s.Tried[f.key()] = now.Unix()
		s.Runs = append(s.Runs, now.Unix())
	}); err != nil {
		slog.Warn("auto-fix: can't save, not running", "err", err)
		return
	}
	what := strings.TrimSpace(f.action+" "+f.target) + " on " + f.machine
	args := map[string]string{"machine": f.machine, "action": f.action, "why": f.why}
	if f.target != "" {
		args["target"] = f.target
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	run, err := a.autoRun(ctx, gateway.Request{Op: "fix", By: autoFixBy, Args: args, Note: f.why},
		func(s string) bool { return s == gateway.Waiting })
	if err == nil && run.Status == gateway.Waiting {
		// The switch may have been turned off since this pass began.
		// The offer is left waiting: stopping it would take it back from
		// the owner too.
		if s, e := a.autoFixLoad(ctx); e != nil || !s.On || a.quiet(ctx, "*") {
			return
		}
		if _, err = a.Auto.Answer(ctx, run.ID, true, autoFixBy); err == nil {
			run, err = a.autoResume(ctx, run.ID)
		}
	}
	result := "it ran and finished"
	switch {
	case err != nil:
		result = "it didn't run: " + err.Error()
	case run.Error != nil:
		result = "it failed: " + run.Error.Message
	case run.Status != "completed":
		result = "it ended as " + run.Status
	}
	a.event(ctx, "auto_fix", map[string]any{"op": f.action, "run": run.ID, "state": run.Status})
	a.note(ctx, "auto_fix", "titan", fmt.Sprintf("Auto-fix: %s. Why: %s. Result: %s.", what, f.why, result))
}
