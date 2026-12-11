package web

import (
	"context"
	"errors"
	"net/http"
)

// The owner's "Model calls" switch. Off stops every model call (the guard,
// the helper, triage and the ranker) without stopping T.I.T.A.N: the board,
// checks, the room and the Yes buttons keep working, and self-heal falls back
// to its plain rule. It is saved, so it stays off across restarts.
//
//	GET /api/owner/model-calls  {"on": true}
//	PUT /api/owner/model-calls  {"on": false}

const settingModelCalls = "model_calls"

// LoadModelCalls applies the saved switch. startOff (TITAN_MODEL_CALLS=off)
// turns model calls off at start and saves that.
func (a *App) LoadModelCalls(ctx context.Context, startOff bool) error {
	if a.ModelCalls == nil {
		return nil
	}
	if startOff {
		return a.SetModelCalls(ctx, "TITAN_MODEL_CALLS", false)
	}
	v, ok, err := a.DB.Setting(ctx, settingModelCalls)
	if err != nil {
		return err
	}
	a.ModelCalls.Set(!ok || v != "off")
	return nil
}

// SetModelCalls turns model calls on or off, saves it, and records who did it.
func (a *App) SetModelCalls(ctx context.Context, who string, on bool) error {
	if a.ModelCalls == nil {
		return errors.New("no switch is wired up")
	}
	v := "on"
	if !on {
		v = "off"
	}
	if err := a.DB.SetSetting(ctx, settingModelCalls, v); err != nil {
		return err
	}
	a.ModelCalls.Set(on)
	a.event(ctx, "model_calls", map[string]any{"on": on, "who": a.who(who)})
	return nil
}

func (a *App) modelCallsGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]bool{"on": a.ModelCalls.On()})
}

func (a *App) modelCallsPut(w http.ResponseWriter, r *http.Request) {
	var b struct {
		On *bool `json:"on"`
	}
	if err := readJSON(r, &b); err != nil || b.On == nil {
		fail(w, 400, `Send {"on": true} or {"on": false}.`)
		return
	}
	if err := a.SetModelCalls(r.Context(), userFrom(r).Name, *b.On); err != nil {
		fail(w, 500, "Couldn't save the switch: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]bool{"on": *b.On})
}
