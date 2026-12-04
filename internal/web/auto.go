package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/gateway"
)

// The A.U.T.O section: owners signed in to T.I.T.A.N see Wizard's machines
// and ask A.U.T.O for looks and fixes through its run gateway
// (docs/gateway.md). A.U.T.O stays its own app and keeps its own rules: a
// fix waits for a Yes, which an owner gives here (if A.U.T.O gave the titan
// key the approve scope) or on A.U.T.O's own page. Nobody below owner ever
// reaches these routes, and the room never does.

func (a *App) autoOn() bool { return a.Auto.On() }

func autoFail(w http.ResponseWriter, err error) {
	var ae *gateway.APIError
	if errors.As(err, &ae) {
		code := ae.Status
		if code == 401 {
			// A.U.T.O refused T.I.T.A.N's key; that isn't the person's sign-in.
			code = 502
		}
		fail(w, code, "A.U.T.O said: "+ae.Error())
		return
	}
	fail(w, 502, "A.U.T.O isn't answering. Check that its hub is running and TITAN_AUTO_URL points at it.")
}

func (a *App) autoGuard(w http.ResponseWriter) bool {
	if !a.autoOn() {
		fail(w, 404, "A.U.T.O isn't connected. Set TITAN_AUTO_URL and TITAN_AUTO_KEY.")
		return false
	}
	return true
}

// autoInfo is what the section needs to draw itself.
func (a *App) autoInfo(w http.ResponseWriter, r *http.Request) {
	if !a.autoGuard(w) {
		return
	}
	ops, err := a.Auto.Ops(r.Context())
	if err != nil {
		autoFail(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ops": ops.Ops, "approve": ops.Caller.Can(gateway.ScopeApprove), "caller": ops.Caller.Name})
}

// autoRead runs an op that changes nothing and waits for its answer.
func (a *App) autoRead(w http.ResponseWriter, r *http.Request) {
	if !a.autoGuard(w) {
		return
	}
	var b struct {
		Op   string            `json:"op"`
		Args map[string]string `json:"args"`
	}
	if err := readJSON(r, &b); err != nil {
		fail(w, 400, "Send {op, args}.")
		return
	}
	ops, err := a.Auto.Ops(r.Context())
	if err != nil {
		autoFail(w, err)
		return
	}
	for _, o := range ops.Ops {
		if o.Name == b.Op && o.Changes {
			fail(w, 400, "That one changes something; start it as a run.")
			return
		}
	}
	u := userFrom(r)
	run, err := a.Auto.Start(r.Context(), gateway.Request{Op: b.Op, Args: b.Args, By: u.Name}, "")
	if err != nil {
		autoFail(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Minute)
	defer cancel()
	for !gateway.Terminal(run.Status) {
		select {
		case <-ctx.Done():
			fail(w, 504, "A.U.T.O is still working on it. It shows under Runs when it's done.")
			return
		case <-time.After(300 * time.Millisecond):
		}
		if run, err = a.Auto.Get(ctx, run.ID); err != nil {
			autoFail(w, err)
			return
		}
	}
	writeJSON(w, 200, run)
}

func (a *App) autoRuns(w http.ResponseWriter, r *http.Request) {
	if !a.autoGuard(w) {
		return
	}
	runs, err := a.Auto.List(r.Context(), "")
	if err != nil {
		autoFail(w, err)
		return
	}
	if runs == nil {
		runs = []gateway.Run{}
	}
	writeJSON(w, 200, map[string]any{"runs": runs})
}

func (a *App) autoStart(w http.ResponseWriter, r *http.Request) {
	if !a.autoGuard(w) {
		return
	}
	var b struct {
		Op   string            `json:"op"`
		Args map[string]string `json:"args"`
		Note string            `json:"note"`
	}
	if err := readJSON(r, &b); err != nil {
		fail(w, 400, "Send {op, args}.")
		return
	}
	u := userFrom(r)
	for k, v := range b.Args {
		if strings.TrimSpace(v) == "" {
			delete(b.Args, k)
		}
	}
	run, err := a.Auto.Start(r.Context(), gateway.Request{Op: b.Op, Args: b.Args, Note: b.Note, By: u.Name}, "")
	if err != nil {
		autoFail(w, err)
		return
	}
	a.event(r.Context(), "auto", map[string]any{"who": a.who(u.Name), "op": run.Op, "run": run.ID, "state": run.Status})
	writeJSON(w, 200, run)
}

func (a *App) autoStop(w http.ResponseWriter, r *http.Request) {
	if !a.autoGuard(w) {
		return
	}
	run, err := a.Auto.Stop(r.Context(), r.PathValue("id"))
	if err != nil {
		autoFail(w, err)
		return
	}
	writeJSON(w, 200, run)
}

// autoAnswer is an owner's Yes or No for a fix A.U.T.O is holding. It is
// sent with the owner's name, and A.U.T.O logs who said it.
func (a *App) autoAnswer(w http.ResponseWriter, r *http.Request) {
	if !a.autoGuard(w) {
		return
	}
	var b struct {
		Yes bool `json:"yes"`
	}
	if err := readJSON(r, &b); err != nil {
		fail(w, 400, "Send {yes: true} or {yes: false}.")
		return
	}
	u := userFrom(r)
	run, err := a.Auto.Answer(r.Context(), r.PathValue("id"), b.Yes, u.Name)
	if err != nil {
		autoFail(w, err)
		return
	}
	state := "declined"
	if b.Yes {
		state = "approved"
	}
	a.event(r.Context(), "auto", map[string]any{"who": a.who(u.Name), "op": run.Op, "run": run.ID, "state": state})
	writeJSON(w, 200, run)
}
