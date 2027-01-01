package web

// The owner's chat can ask A.U.T.O about the machines and offer a fix
// through it, over the same run gateway as the A.U.T.O tab (auto.go). Only
// a signed-in owner: never the room, a tablet or another app's gateway key.
// A fix is only ever a proposal: A.U.T.O keeps its own list, and it waits
// for the owner's Yes on the tab or on A.U.T.O's page. The chat can't say
// Yes.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/gateway"
	"github.com/wizard815/titan/internal/redact"
)

// maxReport keeps a machine report small enough for a model to read.
const maxReport = 6000

// CanMachines says whether this chat gets the A.U.T.O tools.
func (a *App) CanMachines(u agent.User) bool {
	return a.autoOn() && a.signedInOwner(u)
}

// signedInOwner is an owner in their own chat, not a device or another app.
func (a *App) signedInOwner(u agent.User) bool {
	return u.Role == config.Owner && !u.Room &&
		!a.Devices.Is(u.Name) && !strings.HasPrefix(u.Name, "gateway:")
}

// Machines reads from A.U.T.O, or runs a look that changes nothing.
func (a *App) Machines(ctx context.Context, u agent.User, what, machine string) (string, error) {
	if !a.CanMachines(u) {
		return "", errors.New("looking at the machines isn't open to this person")
	}
	req := gateway.Request{Op: what, By: u.Name, Args: map[string]string{}}
	switch what {
	case "fleet", "problems":
	case "machine", "history":
		req.Args["machine"] = machine
	case "logs", "recheck":
		// Never run_benchmark from chat: it loads the machine.
		req.Op = "look"
		act := map[string]string{"logs": "collect_logs", "recheck": "recheck"}[what]
		req.Args = map[string]string{"machine": machine, "action": act}
	default:
		return "", fmt.Errorf("what is one of fleet, problems, machine, history, logs or recheck, not %q", what)
	}
	if req.Op != "fleet" && req.Op != "problems" && strings.TrimSpace(machine) == "" {
		return "", errors.New("name the machine (look at fleet for the names)")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	run, err := a.autoRun(ctx, req, func(s string) bool { return false })
	if err != nil {
		return "", err
	}
	if run.Error != nil {
		return "", errors.New("A.U.T.O said: " + run.Error.Message)
	}
	return report(run.Output), nil
}

// MachineFix offers a fix. It returns once A.U.T.O is waiting for the Yes.
func (a *App) MachineFix(ctx context.Context, u agent.User, machine, action, target, why string) (string, error) {
	if !a.CanMachines(u) {
		return "", errors.New("fixing the machines isn't open to this person")
	}
	args := map[string]string{"machine": machine, "action": action, "why": why}
	if target = strings.TrimSpace(target); target != "" {
		args["target"] = target
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	run, err := a.autoRun(ctx, gateway.Request{Op: "fix", By: u.Name, Args: args, Note: why},
		func(s string) bool { return s == gateway.Waiting })
	if err != nil {
		return "", err
	}
	a.event(ctx, "auto", map[string]any{"who": a.who(u.Name), "op": run.Op, "run": run.ID, "state": run.Status})
	if run.Error != nil {
		return "", errors.New("A.U.T.O said: " + run.Error.Message)
	}
	what := action + " " + target
	if run.Approval != nil {
		what = run.Approval.Text
	}
	auto := ""
	if s, err := a.autoFixLoad(ctx); err == nil && s.On && !slices.Contains(neverAutoFix, action) {
		auto = " Auto-fix is on, so T.I.T.A.N runs it if they don't answer in " + strconv.Itoa(int(autoFixWait.Minutes())) + " minutes."
	}
	return "Offered, not run: " + what + ". It waits for their Yes in the A.U.T.O tab." + auto + " Tell them that; there is no Yes button in this chat.", nil
}

// autoRun starts a run and waits until it ends or stop says so.
func (a *App) autoRun(ctx context.Context, req gateway.Request, stop func(status string) bool) (gateway.Run, error) {
	run, err := a.Auto.Start(ctx, req, "")
	return a.autoWait(ctx, run, err, stop)
}

// autoResume waits for a run that has already started.
func (a *App) autoResume(ctx context.Context, id string) (gateway.Run, error) {
	run, err := a.Auto.Get(ctx, id)
	return a.autoWait(ctx, run, err, func(string) bool { return false })
}

func (a *App) autoWait(ctx context.Context, run gateway.Run, err error, stop func(status string) bool) (gateway.Run, error) {
	for err == nil && !gateway.Terminal(run.Status) && !stop(run.Status) {
		select {
		case <-ctx.Done():
			return run, errors.New("A.U.T.O is still working on it; it will show under Runs in the A.U.T.O tab")
		case <-time.After(300 * time.Millisecond):
		}
		run, err = a.Auto.Get(ctx, run.ID)
	}
	if err != nil {
		var ae *gateway.APIError
		if errors.As(err, &ae) {
			return run, errors.New("A.U.T.O said: " + ae.Error())
		}
		return run, errors.New("A.U.T.O isn't answering")
	}
	return run, nil
}

// report takes secrets out of A.U.T.O's text and cuts it to size.
func report(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = redact.Line(l)
	}
	s = strings.Join(lines, "\n")
	if len(s) > maxReport {
		s = strings.ToValidUTF8(s[:maxReport], "") + "\n(cut; ask about one machine for more)"
	}
	return s
}
