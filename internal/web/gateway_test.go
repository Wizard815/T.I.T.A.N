package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/titan/internal/gateway"
)

// fakeAuto stands in for A.U.T.O's hub: the real gateway package with a
// backend that has one read and one fix that waits for a Yes.
type fakeAuto struct {
	mu  sync.Mutex
	ch  map[string]chan bool
	bys []string
}

func (f *fakeAuto) Ops(c gateway.Caller) []gateway.Op {
	return []gateway.Op{{Name: "fleet", Title: "machines"},
		{Name: "fix", Title: "fix", Changes: true, Args: []gateway.Arg{{Name: "machine", Required: true}, {Name: "action", Required: true}, {Name: "why"}}}}
}
func (f *fakeAuto) Check(ctx context.Context, c gateway.Caller, req gateway.Request) error {
	if req.Args["action"] == "rm_rf" {
		return gateway.NotAllowed("rm_rf isn't on nas's list")
	}
	return nil
}
func (f *fakeAuto) Do(ctx context.Context, c gateway.Caller, r *gateway.Run) (string, error) {
	if r.Op == "fleet" {
		return "- nas (unraid): up, by " + r.By, nil
	}
	ch := make(chan bool, 1)
	f.mu.Lock()
	f.ch[r.ID] = ch
	f.mu.Unlock()
	r.Wait(gateway.Approval{ID: "p_1", Text: "Run " + r.Args["action"] + " on nas"})
	select {
	case yes := <-ch:
		if !yes {
			return "", gateway.Refused("said No")
		}
		r.Resume(true, "")
		return "did " + r.Args["action"], nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
func (f *fakeAuto) Approve(ctx context.Context, c gateway.Caller, r *gateway.Run, yes bool, by string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bys = append(f.bys, by)
	f.ch[r.ID] <- yes
	return nil
}

const autoKey = "auto-key-for-titan-0123456789abc"

// withAuto connects the world to a fake A.U.T.O; approve gives its key the approve scope.
func (w *world) withAuto(approve bool) *fakeAuto {
	f := &fakeAuto{ch: map[string]chan bool{}}
	scopes := []string{gateway.ScopeRead, gateway.ScopeRun}
	if approve {
		scopes = append(scopes, gateway.ScopeApprove)
	}
	g := gateway.New(gateway.Options{App: "auto"}, []gateway.Key{gateway.NewKey("titan", autoKey, scopes...)}, f)
	mux := http.NewServeMux()
	g.Register(mux)
	as := httptest.NewServer(mux)
	w.t.Cleanup(as.Close)
	w.app.Auto = &gateway.Client{BaseURL: as.URL, Key: autoKey}
	w.rebuild()
	return f
}

func (w *world) rebuild() {
	old := w.srv
	w.srv = httptest.NewServer(w.app.Handler())
	old.Close()
	w.t.Cleanup(w.srv.Close)
}

func autoRuns(t *testing.T, c *client) []map[string]any {
	t.Helper()
	_, b := c.do("GET", "/api/owner/auto/runs", nil)
	var out []map[string]any
	for _, r := range b["runs"].([]any) {
		out = append(out, r.(map[string]any))
	}
	return out
}

func waitAuto(t *testing.T, c *client, want string) map[string]any {
	t.Helper()
	for i := 0; i < 200; i++ {
		if rs := autoRuns(t, c); len(rs) > 0 && rs[0]["status"] == want {
			return rs[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("latest A.U.T.O run never got to %s: %v", want, autoRuns(t, c))
	return nil
}

func TestTitan_AutoSectionIsOwnersOnly(t *testing.T) {
	w := newWorld(t)
	owner := w.login("wizard")
	if _, me := owner.do("GET", "/api/me", nil); me["auto"] != false {
		t.Fatalf("auto shown without A.U.T.O: %v", me["auto"])
	}
	if code, _ := owner.do("GET", "/api/owner/auto", nil); code != 404 {
		t.Fatalf("not connected: %d", code)
	}
	w.withAuto(true)
	owner = w.login("wizard")
	if _, me := owner.do("GET", "/api/me", nil); me["auto"] != true {
		t.Fatalf("owner doesn't see the section: %v", me)
	}
	for _, name := range []string{"sam", "alex"} {
		c := w.login(name)
		if _, me := c.do("GET", "/api/me", nil); me["auto"] != false {
			t.Fatalf("%s sees the A.U.T.O section", name)
		}
		for _, p := range []string{"/api/owner/auto", "/api/owner/auto/runs"} {
			if code, _ := c.do("GET", p, nil); code != 403 {
				t.Fatalf("%s got %s: %d", name, p, code)
			}
		}
		if code, _ := c.do("POST", "/api/owner/auto/runs", map[string]any{"op": "fleet"}); code != 403 {
			t.Fatalf("%s started an A.U.T.O run: %d", name, code)
		}
	}
}

func TestTitan_AutoSectionReadsAndOwnerSaysYes(t *testing.T) {
	w := newWorld(t)
	f := w.withAuto(true)
	c := w.login("wizard")
	_, info := c.do("GET", "/api/owner/auto", nil)
	if info["approve"] != true || len(info["ops"].([]any)) != 2 {
		t.Fatalf("info %v", info)
	}
	code, r := c.do("POST", "/api/owner/auto/read", map[string]any{"op": "fleet"})
	if code != 200 || !strings.Contains(str(r["output"]), "nas (unraid): up, by wizard") {
		t.Fatalf("fleet: %d %v", code, r)
	}
	if code, _ := c.do("POST", "/api/owner/auto/read", map[string]any{"op": "fix", "args": map[string]string{"machine": "nas", "action": "restart"}}); code != 400 {
		t.Fatalf("a fix went through read: %d", code)
	}
	if code, r := c.do("POST", "/api/owner/auto/runs", map[string]any{"op": "fix", "args": map[string]string{"machine": "nas", "action": "rm_rf"}}); code != 403 || !strings.Contains(str(r["error"]), "isn't on nas's list") {
		t.Fatalf("A.U.T.O's list didn't hold: %d %v", code, r)
	}
	code, r = c.do("POST", "/api/owner/auto/runs", map[string]any{"op": "fix", "args": map[string]string{"machine": "nas", "action": "restart_service", "why": "plex is down"}})
	if code != 200 || r["by"] != "wizard" {
		t.Fatalf("start: %d %v", code, r)
	}
	run := waitAuto(t, c, "waiting_for_approval")
	id := str(run["run_id"])
	if code, _ := c.do("POST", "/api/owner/auto/runs/"+id+"/answer", map[string]any{"yes": true}); code != 200 {
		t.Fatalf("yes: %d", code)
	}
	done := waitAuto(t, c, "completed")
	if done["output"] != "did restart_service" || len(f.bys) != 1 || f.bys[0] != "wizard" {
		t.Fatalf("done %v, bys %v", done, f.bys)
	}
	// A No cancels; a stop on a waiting fix cancels too.
	c.do("POST", "/api/owner/auto/runs", map[string]any{"op": "fix", "args": map[string]string{"machine": "nas", "action": "restart_service"}})
	no := waitAuto(t, c, "waiting_for_approval")
	c.do("POST", "/api/owner/auto/runs/"+str(no["run_id"])+"/answer", map[string]any{"yes": false})
	waitAuto(t, c, "cancelled")
	ev, _ := w.app.DB.Events(context.Background(), 0, 100)
	n := 0
	for _, e := range ev {
		if e.Kind == "auto" {
			n++
			if strings.Contains(string(e.Data), "wizard") {
				t.Fatalf("events must not carry names: %s", e.Data)
			}
		}
	}
	if n != 4 {
		t.Fatalf("auto events: %d", n)
	}
}

func TestTitan_AutoWithoutApproveScopeCantSayYes(t *testing.T) {
	w := newWorld(t)
	w.withAuto(false)
	c := w.login("wizard")
	_, info := c.do("GET", "/api/owner/auto", nil)
	if info["approve"] != false {
		t.Fatalf("info %v", info)
	}
	c.do("POST", "/api/owner/auto/runs", map[string]any{"op": "fix", "args": map[string]string{"machine": "nas", "action": "restart_service"}})
	run := waitAuto(t, c, "waiting_for_approval")
	code, r := c.do("POST", "/api/owner/auto/runs/"+str(run["run_id"])+"/answer", map[string]any{"yes": true})
	if code != 403 || !strings.Contains(str(r["error"]), "approve") {
		t.Fatalf("yes without approve: %d %v", code, r)
	}
	c.do("POST", "/api/owner/auto/runs/"+str(run["run_id"])+"/stop", nil)
	waitAuto(t, c, "cancelled")
}

// ---- T.I.T.A.N's own gateway ----

const (
	hermesKey = "hermes-key-for-titan-0123456789a"
	scriptKey = "script-key-for-titan-0123456789a"
)

func (w *world) withGateway() (hermes, script *gateway.Client) {
	keys := []gateway.Key{
		gateway.NewKey("hermes", hermesKey, gateway.ScopeRead, gateway.ScopeRun, gateway.ScopeApprove),
		gateway.NewKey("script", scriptKey, gateway.ScopeRead),
	}
	w.app.Gateway = gateway.New(gateway.Options{App: "titan"}, keys, &GatewayBackend{A: w.app, Roles: map[string]string{"hermes": "family", "script": "friend"}})
	w.rebuild()
	return &gateway.Client{BaseURL: w.srv.URL, Key: hermesKey}, &gateway.Client{BaseURL: w.srv.URL, Key: scriptKey}
}

func until(t *testing.T, c *gateway.Client, id, want string) gateway.Run {
	t.Helper()
	for i := 0; i < 300; i++ {
		r, err := c.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status == want {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	r, _ := c.Get(context.Background(), id)
	t.Fatalf("run is %s %+v, want %s", r.Status, r.Error, want)
	return r
}

func gwCode(err error) string {
	var ae *gateway.APIError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

func TestTitan_GatewayBoardKeepsPersonalServicesOut(t *testing.T) {
	w := newWorld(t)
	hermes, script := w.withGateway()
	ctx := context.Background()
	r, err := hermes.Start(ctx, gateway.Request{Op: "board"}, "")
	if err != nil {
		t.Fatal(err)
	}
	out := until(t, hermes, r.ID, gateway.Completed).Output
	if !strings.Contains(out, `"id":"faith"`) || strings.Contains(out, "sams-hermes") || strings.Contains(out, `"id":"tunnel"`) {
		t.Fatalf("family caller's board: %s", out)
	}
	r, _ = script.Start(ctx, gateway.Request{Op: "board"}, "")
	if out := until(t, script, r.ID, gateway.Completed).Output; strings.Contains(out, `"id":"faith"`) {
		t.Fatalf("friend caller sees family services: %s", out)
	}
	if _, err := script.Start(ctx, gateway.Request{Op: "problems", Args: map[string]string{"service": "sams-hermes"}}, ""); gwCode(err) != "bad_args" {
		t.Fatalf("personal service reached: %v", err)
	}
	ops, _ := script.Ops(ctx)
	for _, o := range ops.Ops {
		if o.Name == "fix" {
			t.Fatal("a key without approve was offered fixes")
		}
	}
}

func TestTitan_GatewayFixWaitsForTheCallersYes(t *testing.T) {
	w := newWorld(t)
	hermes, _ := w.withGateway()
	ctx := context.Background()
	if _, err := hermes.Start(ctx, gateway.Request{Op: "fix", Args: map[string]string{"service": "minecraft", "action": "recent_problems"}}, ""); gwCode(err) != "not_allowed" {
		t.Fatalf("logs as a fix: %v", err)
	}
	if _, err := hermes.Start(ctx, gateway.Request{Op: "fix", Args: map[string]string{"service": "tunnel", "action": "restart_service"}}, ""); gwCode(err) != "bad_args" {
		t.Fatalf("owner-only service: %v", err)
	}
	r, err := hermes.Start(ctx, gateway.Request{Op: "fix", Args: map[string]string{"service": "minecraft", "action": "start_service"}, By: "wizard"}, "")
	if err != nil {
		t.Fatal(err)
	}
	wt := until(t, hermes, r.ID, gateway.Waiting)
	if wt.Approval == nil || wt.Approval.Text != "Start Minecraft?" {
		t.Fatalf("approval %+v", wt.Approval)
	}
	if len(w.docker.got()) != 0 {
		t.Fatal("ran before the Yes")
	}
	if _, err := hermes.Answer(ctx, r.ID, true, "wizard"); err != nil {
		t.Fatal(err)
	}
	done := until(t, hermes, r.ID, gateway.Completed)
	if !strings.Contains(done.Output, "minecraft started") {
		t.Fatalf("output %q", done.Output)
	}
	if got := w.docker.got(); len(got) != 1 || got[0] != "start minecraft" {
		t.Fatalf("docker: %v", got)
	}
	w.app.Wait()
}

// Callers name a service the way the board does ("Minecraft"); a name only
// finds services the caller may see.
func TestTitan_GatewayFindsServicesByName(t *testing.T) {
	w := newWorld(t)
	_, script := w.withGateway()
	ctx := context.Background()
	r, err := script.Start(ctx, gateway.Request{Op: "problems", Args: map[string]string{"service": "minecraft "}}, "")
	if err != nil {
		t.Fatalf("by name: %v", err)
	}
	until(t, script, r.ID, gateway.Completed)
	if _, err := script.Start(ctx, gateway.Request{Op: "problems", Args: map[string]string{"service": "Minecraft"}}, ""); err != nil {
		t.Fatalf("by board name: %v", err)
	}
	for _, name := range []string{"FAITH", "Sam's Hermes"} { // family and personal: a friend key gets nothing
		if _, err := script.Start(ctx, gateway.Request{Op: "problems", Args: map[string]string{"service": name}}, ""); gwCode(err) != "bad_args" {
			t.Fatalf("%s reached by name: %v", name, err)
		}
	}
}
