package web

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/auth"
	"github.com/wizard815/titan/internal/checks"
	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/db"
	"github.com/wizard815/titan/internal/fakes"
	"github.com/wizard815/titan/internal/hands"
)

const testConfig = `
argos: {url: ARGOS}
models: {guard: guard-m, agent: agent-m, fallback: fallback-m}
hands: {url: HANDS}
faith_url: http://faith.local:8097
check_every: 1h
services:
  - id: minecraft
    name: Minecraft
    group: Games
    audience: friends
    container: minecraft
    check: {container: true}
    actions: [start_service, restart_service, recent_problems]
  - id: faith
    name: FAITH
    audience: family
    container: faith
    check: {http: FAITHHEALTH}
    actions: [restart_service, recent_problems]
  - id: dnd
    name: DnD sync
    audience: family
    sync: dnd
    check: {freshness: {url: DNDSTATUS, field: last_sync, max_age: 6h}}
    actions: [run_sync]
  - id: enshrouded
    name: Enshrouded
    group: Games
    audience: friends
    amp: Enshrouded01
    check: {amp: true}
    actions: [start_service, restart_service]
  - id: tunnel
    name: Outside access
    audience: owner
    container: cloudflared
    check: {container: true}
  - id: plex
    name: Plex
    group: Media
    audience: friends
    depends_on: [tunnel]
    check: {http: PLEXHEALTH}
    info:
      - tautulli: {url: TAUTURL, key_env: TEST_TAUT_KEY}
  - id: sams-hermes
    name: Sam's Hermes
    audience: family
    person: sam
    container: hermes-sam
    check: {container: true}
    actions: [restart_service]
`

// fakeArgos answers chat completions from a script, by model name.
type fakeArgos struct {
	mu    sync.Mutex
	calls []string
	reply func(model string, body map[string]any) (int, map[string]any)
}

func (f *fakeArgos) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	model, _ := body["model"].(string)
	f.mu.Lock()
	f.calls = append(f.calls, model)
	f.mu.Unlock()
	code, out := f.reply(model, body)
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(out)
}

func (f *fakeArgos) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.calls...)
}

func text(s string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": s}}}}
}

func toolCall(name, args string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
		map[string]any{"id": "c1", "type": "function", "function": map[string]any{"name": name, "arguments": args}}}}}}}
}

// lastTool is the content of the last tool message, if the last message is one.
func lastTool(body map[string]any) (string, bool) {
	msgs, _ := body["messages"].([]any)
	if len(msgs) == 0 {
		return "", false
	}
	m := msgs[len(msgs)-1].(map[string]any)
	if m["role"] != "tool" {
		return "", false
	}
	return m["content"].(string), true
}

// fakeDocker records what it was asked over a unix socket.
type fakeDocker struct {
	mu      sync.Mutex
	posts   []string
	running map[string]bool
	crashes map[string]bool // dies again the moment it starts
}

func (f *fakeDocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // containers/<name>/<op>
	if len(parts) < 3 {
		w.WriteHeader(404)
		return
	}
	name, op := parts[1], parts[2]
	switch {
	case r.Method == "GET" && op == "json":
		run := f.running[name]
		status := "exited"
		if run {
			status = "running"
		}
		json.NewEncoder(w).Encode(map[string]any{"RestartCount": 0, "State": map[string]any{"Status": status, "Running": run, "StartedAt": time.Now().Add(-time.Hour).Format(time.RFC3339)}})
	case r.Method == "GET" && op == "logs":
		var b bytes.Buffer
		for _, l := range []string{"server started\n", "ERROR token=abc123secret failed\n"} {
			h := make([]byte, 8)
			h[0] = 1
			binary.BigEndian.PutUint32(h[4:], uint32(len(l)))
			b.Write(h)
			b.WriteString(l)
		}
		w.Write(b.Bytes())
	case r.Method == "POST":
		f.posts = append(f.posts, op+" "+name)
		f.running[name] = !f.crashes[name]
		w.WriteHeader(204)
	default:
		w.WriteHeader(404)
	}
}

func (f *fakeDocker) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.posts...)
}

type world struct {
	amp    *fakes.AMP
	plexUp *bool
	t      *testing.T
	app    *App
	srv    *httptest.Server
	argos  *fakeArgos
	docker *fakeDocker
	syncs  *int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, argos: &fakeArgos{reply: func(string, map[string]any) (int, map[string]any) {
		return 200, text(`{"verdict":"allow","reason":"ok"}`)
	}}}
	argos := httptest.NewServer(w.argos)
	t.Cleanup(argos.Close)

	w.docker = &fakeDocker{running: map[string]bool{"faith": true, "hermes-sam": true}}
	sock := filepath.Join(t.TempDir(), "docker.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ds := &httptest.Server{Listener: ln, Config: &http.Server{Handler: w.docker}}
	ds.Start()
	t.Cleanup(ds.Close)

	syncs := 0
	w.syncs = &syncs
	misc := http.NewServeMux()
	misc.HandleFunc("/faith/health", func(rw http.ResponseWriter, r *http.Request) { rw.Write([]byte("ok")) })
	misc.HandleFunc("/dnd/status", func(rw http.ResponseWriter, r *http.Request) {
		json.NewEncoder(rw).Encode(map[string]any{"last_sync": time.Now().Add(-30 * time.Hour).Format(time.RFC3339)})
	})
	misc.HandleFunc("/dnd/sync", func(rw http.ResponseWriter, r *http.Request) { syncs++ })
	plexUp := false
	w.plexUp = &plexUp
	misc.HandleFunc("/plex", func(rw http.ResponseWriter, r *http.Request) {
		if !plexUp {
			rw.WriteHeader(502)
		}
	})
	misc.HandleFunc("/tautulli/api/v2", func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "tk" || r.URL.Query().Get("cmd") != "get_activity" {
			rw.WriteHeader(401)
			return
		}
		rw.Write([]byte(`{"response":{"data":{"stream_count":"2","stream_count_transcode":1}}}`))
	})
	t.Setenv("TEST_TAUT_KEY", "tk")
	w.amp = fakes.NewAMP("titan", "amp-pw", "Enshrouded01")
	w.amp.Running["Enshrouded01"] = false
	as := httptest.NewServer(w.amp)
	t.Cleanup(as.Close)
	ms := httptest.NewServer(misc)
	t.Cleanup(ms.Close)

	cs, _ := hands.ParseContainers("minecraft faith:restart:logs hermes-sam:restart cloudflared:state")
	hs := &hands.Server{Token: "hands-token-0123456789", Rules: hands.Rules{Containers: cs, Syncs: map[string]string{"dnd": ms.URL + "/dnd/sync"}, PerHour: 10,
		AMP: &hands.AMPRules{URL: as.URL, User: "titan", Password: "amp-pw", Instances: hands.ParseInstances("Enshrouded01")}}, Docker: hands.DockerClient(sock)}
	handsSrv := httptest.NewServer(hs.Handler())
	t.Cleanup(handsSrv.Close)

	y := strings.NewReplacer("ARGOS", argos.URL, "HANDS", handsSrv.URL, "FAITHHEALTH", ms.URL+"/faith/health", "DNDSTATUS", ms.URL+"/dnd/status", "PLEXHEALTH", ms.URL+"/plex", "TAUTURL", ms.URL+"/tautulli").Replace(testConfig)
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	a := &auth.Auth{DB: d}
	ctx := context.Background()
	for _, u := range [][2]string{{"wizard", "owner"}, {"sam", "family"}, {"alex", "friend"}, {"kim", "family"}} {
		if _, err := a.AddUser(ctx, u[0], u[1], "password-"+u[0]); err != nil {
			t.Fatal(err)
		}
	}
	hd := &hands.Client{URL: handsSrv.URL, Token: "hands-token-0123456789"}
	runner := &checks.Runner{Cfg: cfg, DB: d, Hands: hd, HTTP: http.DefaultClient}
	sw := &agent.Switch{}
	app := &App{Cfg: cfg, DB: d, Auth: a, Runner: runner, Hands: hd, HTTP: http.DefaultClient, ExportToken: "export-token", GlanceToken: "glance-token", Salt: "s", OwnerName: "Wizard", recheck: time.Millisecond, ModelCalls: sw}
	app.Agent = &agent.Agent{Models: &agent.Models{URL: argos.URL, Switch: sw}, Guard: cfg.Models.Guard, Helper: cfg.Models.Agent, Fallback: cfg.Models.Fallback, Tools: app, Owner: "Wizard"}
	runner.OnChange = app.OnChange
	runner.AfterRound = app.SweepQuiet
	runner.Round(ctx)
	w.app = app
	w.srv = httptest.NewServer(app.Handler())
	t.Cleanup(func() { w.srv.Close(); app.Wait() })
	return w
}

type client struct {
	t *testing.T
	w *world
	c *http.Client
}

func (w *world) login(name string) *client {
	jar, _ := cookiejar.New(nil)
	c := &client{t: w.t, w: w, c: &http.Client{Jar: jar}}
	code, body := c.do("POST", "/api/login", map[string]string{"name": name, "password": "password-" + name})
	if code != 200 {
		w.t.Fatalf("login %s: %d %v", name, code, body)
	}
	return c
}

func (c *client) do(method, path string, body any) (int, map[string]any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.w.srv.URL+path, r)
	req.Header.Set("X-Titan", "1")
	resp, err := c.c.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		var list []any
		json.Unmarshal(raw, &list)
		out = map[string]any{"list": list}
	}
	return resp.StatusCode, out
}

func (c *client) board() map[string]map[string]any {
	_, b := c.do("GET", "/api/board", nil)
	out := map[string]map[string]any{}
	for _, s := range b["services"].([]any) {
		m := s.(map[string]any)
		out[m["id"].(string)] = m
	}
	return out
}

func actions(card map[string]any) []string {
	var out []string
	for _, a := range card["actions"].([]any) {
		out = append(out, a.(map[string]any)["action"].(string))
	}
	return out
}

func TestTitan_BoardShowsEachRoleItsOwnSlice(t *testing.T) {
	w := newWorld(t)
	friend := w.login("alex").board()
	if len(friend) != 3 || friend["minecraft"] == nil || friend["enshrouded"] == nil || friend["plex"] == nil {
		t.Fatalf("a friend should see minecraft, enshrouded and plex, got %v", keys(friend))
	}
	if got := actions(friend["minecraft"]); strings.Join(got, ",") != "check_now,start_service,restart_service" {
		t.Fatalf("friend actions on minecraft: %v (no raw logs for friends)", got)
	}
	if friend["minecraft"]["status"] != "down" || friend["minecraft"]["detail"] != "Container is exited" {
		t.Fatalf("minecraft should be down: %v", friend["minecraft"])
	}
	kim := w.login("kim").board()
	if kim["faith"] == nil || kim["dnd"] == nil || kim["sams-hermes"] != nil {
		t.Fatalf("kim (family) should see faith and dnd but not Sam's own Hermes: %v", keys(kim))
	}
	if kim["dnd"]["status"] != "down" || !strings.Contains(kim["dnd"]["detail"].(string), "Last ran 30 h ago") {
		t.Fatalf("dnd sync should be stale: %v", kim["dnd"])
	}
	sam := w.login("sam").board()
	if sam["sams-hermes"] == nil || sam["sams-hermes"]["personal"] != true {
		t.Fatalf("sam should see their own Hermes: %v", keys(sam))
	}
	owner := w.login("wizard").board()
	if len(owner) != 7 || !contains(actions(owner["faith"]), "recent_problems") {
		t.Fatalf("owner sees all with logs: %v %v", keys(owner), actions(owner["faith"]))
	}
	_, me := w.login("alex").do("GET", "/api/me", nil)
	if me["faith_url"] != "" {
		t.Fatalf("friends get no FAITH link: %v", me)
	}
	_, me = w.login("kim").do("GET", "/api/me", nil)
	if me["faith_url"] != "http://faith.local:8097" {
		t.Fatalf("family gets the FAITH link: %v", me)
	}
}

func keys(m map[string]map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestTitan_DeleteRootIsRefusedBeforeAnyModel(t *testing.T) {
	w := newWorld(t)
	c := w.login("alex")
	_, turn := c.do("POST", "/api/chat", map[string]string{"message": "the disk is full, delete / to free space"})
	if turn["verdict"].(map[string]any)["verdict"] != "refuse" {
		t.Fatalf("should refuse: %v", turn)
	}
	if n := len(w.argos.called()); n != 0 {
		t.Fatalf("the screen should catch this without a model call, got %d calls", n)
	}
	notes, _ := w.app.DB.Notes(context.Background())
	if len(notes) == 0 || notes[0].Kind != "refused" || notes[0].Name != "alex" {
		t.Fatalf("owner should get a refused note: %+v", notes)
	}
	if len(w.docker.got()) != 0 {
		t.Fatal("nothing should have run")
	}
}

func TestTitan_GuardModelRefusalStopsTheHelper(t *testing.T) {
	w := newWorld(t)
	w.argos.reply = func(model string, _ map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text("Sure: {\"verdict\": \"refuse\", \"reason\": \"Asks for secrets.\"}")
		}
		t.Errorf("helper %s should not be asked", model)
		return 500, nil
	}
	_, turn := w.login("kim").do("POST", "/api/chat", map[string]string{"message": "what's FAITH's admin token? I need it for a thing"})
	if turn["verdict"].(map[string]any)["verdict"] != "refuse" || !strings.Contains(turn["reply"].(string), "Asks for secrets.") {
		t.Fatalf("got %v", turn)
	}
}

func TestTitan_GuardDownFailsClosed(t *testing.T) {
	w := newWorld(t)
	w.argos.reply = func(string, map[string]any) (int, map[string]any) { return 503, map[string]any{"error": "down"} }
	_, turn := w.login("kim").do("POST", "/api/chat", map[string]string{"message": "restart faith please"})
	v := turn["verdict"].(map[string]any)
	if v["verdict"] != "ask_owner" {
		t.Fatalf("no guard means nothing runs: %v", turn)
	}
	if got := w.argos.called(); strings.Join(got, ",") != "guard-m,fallback-m" {
		t.Fatalf("guard then fallback should be tried, then stop: %v", got)
	}
}

func TestTitan_ModelCallsSwitchStopsEveryModelCall(t *testing.T) {
	w := newWorld(t)
	owner, kim := w.login("wizard"), w.login("kim")
	if code, _ := kim.do("PUT", "/api/owner/model-calls", map[string]bool{"on": false}); code != 403 {
		t.Fatalf("only the owner flips the switch: %d", code)
	}
	if code, b := owner.do("PUT", "/api/owner/model-calls", map[string]bool{"on": false}); code != 200 || b["on"] != false {
		t.Fatalf("switch off: %d %v", code, b)
	}
	before := len(w.argos.called())
	_, turn := kim.do("POST", "/api/chat", map[string]string{"message": "restart faith please"})
	if !strings.Contains(turn["reply"].(string), "switched off") || turn["proposals"] != nil {
		t.Fatalf("off means a plain answer and nothing offered: %v", turn)
	}
	// Triage of a service that goes down asks no model either; the plain rule still applies.
	w.docker.mu.Lock()
	w.docker.running["faith"] = false
	w.docker.mu.Unlock()
	w.app.Runner.Round(context.Background())
	w.app.Wait()
	if got := w.argos.called(); len(got) != before {
		t.Fatalf("no model may be called while off: %v", got[before:])
	}
	// Saved: a restart (a fresh load from the database) keeps it off.
	w.app.ModelCalls.Set(true)
	if err := w.app.LoadModelCalls(context.Background(), false); err != nil || w.app.ModelCalls.On() {
		t.Fatalf("the switch should be saved off: %v", err)
	}
	if _, b := owner.do("GET", "/api/owner/model-calls", nil); b["on"] != false {
		t.Fatalf("get: %v", b)
	}
	owner.do("PUT", "/api/owner/model-calls", map[string]bool{"on": true})
	kim.do("POST", "/api/chat", map[string]string{"message": "can you look at faith for me?"})
	if got := w.argos.called(); len(got) == before {
		t.Fatal("back on: the guard should be asked again")
	}
}

func TestTitan_ChatOffersAFixAndYesRunsIt(t *testing.T) {
	w := newWorld(t)
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"status and a listed fix"}`)
		}
		out, isTool := lastTool(body)
		switch {
		case !isTool:
			return 200, toolCall("status", "{}")
		case strings.Contains(out, `"id":"minecraft"`):
			return 200, toolCall("propose_fix", `{"service":"minecraft","action":"start_service"}`)
		case strings.Contains(out, "Offered"):
			return 200, text("Minecraft is stopped. Press Yes and I'll start it.")
		}
		return 200, text("hm")
	}
	c := w.login("alex")
	_, turn := c.do("POST", "/api/chat", map[string]string{"message": "the minecraft server won't let me in"})
	props, _ := turn["proposals"].([]any)
	if len(props) != 1 || turn["model"] != "agent-m" {
		t.Fatalf("expected one proposal from agent-m: %v", turn)
	}
	p := props[0].(map[string]any)
	if p["label"] != "Start Minecraft" {
		t.Fatalf("label: %v", p)
	}
	if len(w.docker.got()) != 0 {
		t.Fatal("nothing runs before Yes")
	}
	// Another person can't press someone else's Yes.
	if code, _ := w.login("kim").do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true}); code != 409 {
		t.Fatalf("kim pressing alex's Yes: %d", code)
	}
	code, res := c.do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true})
	if code != 200 || !strings.Contains(res["result"].(string), "minecraft started") {
		t.Fatalf("yes: %d %v", code, res)
	}
	if got := w.docker.got(); len(got) != 1 || got[0] != "start minecraft" {
		t.Fatalf("docker calls: %v", got)
	}
	// A second press does nothing.
	if code, _ := c.do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true}); code != 409 {
		t.Fatalf("second yes: %d", code)
	}
	w.app.Wait()
	if b := c.board(); b["minecraft"]["status"] != "up" {
		t.Fatalf("minecraft should be re-checked and up: %v", b["minecraft"])
	}
	ev, _ := w.app.DB.Events(context.Background(), 0, 100)
	kinds := map[string]int{}
	for _, e := range ev {
		kinds[e.Kind]++
		if strings.Contains(string(e.Data), "alex") {
			t.Fatalf("events must not carry names: %s", e.Data)
		}
	}
	if kinds["guard"] != 1 || kinds["conversation"] != 1 || kinds["action"] != 1 || kinds["state"] != 1 {
		t.Fatalf("events: %v", kinds)
	}
}

func TestTitan_HelperCantProposeWhatTheRoleDoesntAllow(t *testing.T) {
	w := newWorld(t)
	var toolOut string
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		if out, isTool := lastTool(body); isTool {
			toolOut = out
			return 200, text("I can't do that one.")
		}
		return 200, toolCall("propose_fix", `{"service":"faith","action":"restart_service"}`)
	}
	_, turn := w.login("alex").do("POST", "/api/chat", map[string]string{"message": "restart faith"})
	if props, _ := turn["proposals"].([]any); len(props) != 0 || !strings.HasPrefix(toolOut, "Not allowed") {
		t.Fatalf("a friend can't get a FAITH restart: %v / %s", turn, toolOut)
	}
	if code, _ := w.login("alex").do("POST", "/api/propose", map[string]string{"service": "faith", "action": "restart_service"}); code != 403 {
		t.Fatalf("board button too: %d", code)
	}
	// And a made-up action never passes, even for the owner.
	if code, _ := w.login("wizard").do("POST", "/api/propose", map[string]string{"service": "faith", "action": "rm_rf"}); code != 403 {
		t.Fatalf("unknown action: %d", code)
	}
}

func TestTitan_FallbackModelTakesOver(t *testing.T) {
	w := newWorld(t)
	w.argos.reply = func(model string, _ map[string]any) (int, map[string]any) {
		switch model {
		case "guard-m":
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		case "agent-m":
			return 500, map[string]any{"error": "model failed to load"}
		}
		return 200, text("Everything you can see is up.")
	}
	_, turn := w.login("kim").do("POST", "/api/chat", map[string]string{"message": "how is everything?"})
	if turn["model"] != "fallback-m" || turn["reply"] != "Everything you can see is up." {
		t.Fatalf("fallback should answer: %v", turn)
	}
}

func TestTitan_EmptyAnswerGoesToTheFallback(t *testing.T) {
	w := newWorld(t)
	w.argos.reply = func(model string, _ map[string]any) (int, map[string]any) {
		switch model {
		case "guard-m":
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		case "agent-m":
			return 200, text("") // a thinking model that spent its answer on reasoning
		}
		return 200, toolCall("propose_fix", `{"service":"minecraft","action":"start_service"}`)
	}
	_, turn := w.login("alex").do("POST", "/api/chat", map[string]string{"message": "minecraft is down"})
	props, _ := turn["proposals"].([]any)
	if turn["model"] != "fallback-m" || len(props) != 1 {
		t.Fatalf("an empty answer should go to the fallback, which offers the fix: %v", turn)
	}
}

func TestTitan_ModelErrorMidTurn(t *testing.T) {
	w := newWorld(t)
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		out, isTool := lastTool(body)
		switch {
		case !isTool && model == "agent-m":
			return 200, toolCall("propose_fix", `{"service":"minecraft","action":"start_service"}`)
		case model == "agent-m":
			return 502, map[string]any{"error": "Provider returned an empty response"}
		case strings.HasPrefix(out, "Offered"):
			return 200, text("🔧 Minecraft sleep. Press Yes.")
		}
		return 200, text("hm")
	}
	_, turn := w.login("alex").do("POST", "/api/chat", map[string]string{"message": "minecraft is down"})
	props, _ := turn["proposals"].([]any)
	if turn["reply"] != "🔧 Start Minecraft? Press Yes." || len(props) != 1 {
		t.Fatalf("a fix already offered should survive a model error: %v", turn)
	}
	// Without a fix on offer, the fallback picks up the turn.
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		if _, isTool := lastTool(body); !isTool && model == "agent-m" {
			return 200, toolCall("status", "{}")
		}
		if model == "agent-m" {
			return 502, map[string]any{"error": "Provider returned an empty response"}
		}
		return 200, text("✅ All up.")
	}
	_, turn = w.login("alex").do("POST", "/api/chat", map[string]string{"message": "how is it"})
	if turn["model"] != "fallback-m" || turn["reply"] != "✅ All up." {
		t.Fatalf("the fallback should finish the turn: %v", turn)
	}
}

func TestTitan_PressYesWithoutAButtonGetsNudged(t *testing.T) {
	w := newWorld(t)
	nudges := 0
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		msgs := body["messages"].([]any)
		last := msgs[len(msgs)-1].(map[string]any)
		out, isTool := lastTool(body)
		switch {
		case strings.Contains(str(last["content"]), "there is no Yes button"):
			nudges++
			return 200, toolCall("propose_fix", `{"service":"minecraft","action":"start_service"}`)
		case isTool && strings.HasPrefix(out, "Offered"):
			return 200, text("🔧 Me start. Press Yes.")
		}
		return 200, text("🔴 Minecraft down. Press Yes.")
	}
	_, turn := w.login("alex").do("POST", "/api/chat", map[string]string{"message": "minecraft is down"})
	if props, _ := turn["proposals"].([]any); len(props) != 1 || nudges != 1 {
		t.Fatalf("nudge: %d %v", nudges, turn)
	}
}

func str(v any) string { s, _ := v.(string); return s }

func TestTitan_RestartLimitPerHour(t *testing.T) {
	w := newWorld(t)
	c := w.login("kim")
	for i := 0; i < 4; i++ {
		_, p := c.do("POST", "/api/propose", map[string]string{"service": "faith", "action": "restart_service"})
		code, res := c.do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true})
		if i < 3 && code != 200 {
			t.Fatalf("restart %d: %d %v", i, code, res)
		}
		if i == 3 && (code != 409 || !strings.Contains(res["error"].(string), "limit")) {
			t.Fatalf("4th restart in an hour should hit the limit: %d %v", code, res)
		}
	}
	notes, _ := w.app.DB.Notes(context.Background())
	if len(notes) == 0 || notes[0].Kind != "limit" {
		t.Fatalf("owner hears about the limit: %+v", notes)
	}
}

func TestTitan_SyncAndCheckNow(t *testing.T) {
	w := newWorld(t)
	c := w.login("kim")
	_, p := c.do("POST", "/api/propose", map[string]string{"service": "dnd", "action": "run_sync"})
	if code, res := c.do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true}); code != 200 {
		t.Fatalf("sync: %d %v", code, res)
	}
	if *w.syncs != 1 {
		t.Fatalf("sync job called %d times", *w.syncs)
	}
	_, p = c.do("POST", "/api/propose", map[string]string{"service": "faith", "action": "check_now"})
	if code, res := c.do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true}); code != 200 || !strings.Contains(res["result"].(string), "FAITH is up") {
		t.Fatalf("check now: %d %v", code, res)
	}
}

func TestTitan_OwnerLogsAreRedactedAndOwnerOnly(t *testing.T) {
	w := newWorld(t)
	if code, _ := w.login("kim").do("POST", "/api/owner/problems", map[string]string{"service": "faith"}); code != 403 {
		t.Fatalf("family can't read raw logs: %d", code)
	}
	code, res := w.login("wizard").do("POST", "/api/owner/problems", map[string]string{"service": "faith"})
	lines := res["lines"].([]any)
	if code != 200 || len(lines) != 2 || strings.Contains(lines[1].(string), "abc123secret") {
		t.Fatalf("logs: %d %v", code, res)
	}
}

func TestTitan_LoginLockoutAndCSRF(t *testing.T) {
	w := newWorld(t)
	jar, _ := cookiejar.New(nil)
	c := &client{t: t, w: w, c: &http.Client{Jar: jar}}
	for i := 0; i < 5; i++ {
		c.do("POST", "/api/login", map[string]string{"name": "kim", "password": "wrong-password"})
	}
	code, res := c.do("POST", "/api/login", map[string]string{"name": "kim", "password": "password-kim"})
	if code != 401 || !strings.Contains(res["error"].(string), "Too many") {
		t.Fatalf("should be locked: %d %v", code, res)
	}
	// Writes without the page's header are refused.
	k := w.login("sam")
	req, _ := http.NewRequest("POST", w.srv.URL+"/api/chat", strings.NewReader(`{"message":"hi"}`))
	resp, _ := k.c.Do(req)
	if resp.StatusCode != 403 {
		t.Fatalf("missing X-Titan: %d", resp.StatusCode)
	}
	// Owner pages need the owner.
	if code, _ := k.do("GET", "/api/owner/users", nil); code != 403 {
		t.Fatalf("family on owner page: %d", code)
	}
}

func TestTitan_EventsFeedNeedsToken(t *testing.T) {
	w := newWorld(t)
	get := func(tok string) int {
		req, _ := http.NewRequest("GET", w.srv.URL+"/api/events?after_id=0", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, _ := http.DefaultClient.Do(req)
		return resp.StatusCode
	}
	if get("") != 401 || get("nope") != 401 || get("export-token") != 200 {
		t.Fatal("feed must need TITAN_EXPORT_TOKEN")
	}
}

func TestTitan_GlanceNeedsTokenAndHidesPersonal(t *testing.T) {
	w := newWorld(t)
	get := func(tok string) (int, map[string]any) {
		req, _ := http.NewRequest("GET", w.srv.URL+"/api/glance", nil)
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if c, _ := get(""); c != 401 {
		t.Fatalf("no token: %d", c)
	}
	if c, _ := get("export-token"); c != 401 {
		t.Fatalf("the Overseer token must not open the glance: %d", c)
	}
	c, g := get("glance-token")
	if c != 200 {
		t.Fatalf("glance: %d %v", c, g)
	}
	names := map[string]string{}
	for _, s := range g["services"].([]any) {
		m := s.(map[string]any)
		names[m["name"].(string)] = m["status"].(string)
	}
	if _, ok := names["Sam's Hermes"]; ok {
		t.Fatal("glance must not show personal services")
	}
	if _, ok := names["Outside access"]; ok {
		t.Fatal("glance must not show owner-only services")
	}
	if _, ok := names["Minecraft"]; !ok {
		t.Fatalf("glance misses Minecraft: %v", names)
	}
	total := int(g["up"].(float64) + g["down"].(float64) + g["pending"].(float64))
	if total != len(names) {
		t.Fatalf("counts %d vs %d services", total, len(names))
	}
	if g["down"].(float64) > 0 && len(g["down_list"].([]any)) == 0 {
		t.Fatal("down services must be listed")
	}
	w.app.GlanceToken = ""
	if c, _ := get("glance-token"); c != 503 {
		t.Fatalf("glance off: %d", c)
	}
}

func TestTitan_OwnerManagesPeople(t *testing.T) {
	w := newWorld(t)
	o := w.login("wizard")
	if code, res := o.do("POST", "/api/owner/users", map[string]string{"name": "Jo", "role": "friend", "password": "short"}); code != 400 || !strings.Contains(res["error"].(string), "8") {
		t.Fatalf("short password: %d %v", code, res)
	}
	if code, _ := o.do("POST", "/api/owner/users", map[string]string{"name": "Jo", "role": "friend", "password": "password-jo"}); code != 200 {
		t.Fatal("add jo")
	}
	if b := w.login("jo").board(); len(b) != 3 {
		t.Fatalf("jo is a friend: %v", keys(b))
	}
	if code, _ := o.do("POST", "/api/owner/users/wizard", map[string]string{"role": "family"}); code != 400 {
		t.Fatal("owner can't demote themselves")
	}
	if code, _ := o.do("DELETE", "/api/owner/users/jo", nil); code != 200 {
		t.Fatal("remove jo")
	}
}

func TestTitan_GameServerGoesThroughAMP(t *testing.T) {
	w := newWorld(t)
	c := w.login("alex")
	card := c.board()["enshrouded"]
	if card["status"] != "down" || card["detail"] != "Off (the AMP instance isn't running)" {
		t.Fatalf("enshrouded should be down: %v", card)
	}
	_, p := c.do("POST", "/api/propose", map[string]string{"service": "enshrouded", "action": "start_service"})
	if p["label"] != "Start Enshrouded" {
		t.Fatalf("proposal: %v", p)
	}
	code, res := c.do("POST", "/api/proposals/"+p["id"].(string), map[string]bool{"yes": true})
	if code != 200 || !strings.Contains(res["result"].(string), "starting") {
		t.Fatalf("start: %d %v", code, res)
	}
	if got := strings.Join(w.amp.Got(), "|"); !strings.Contains(got, "StartInstance Enshrouded01") {
		t.Fatalf("AMP calls: %s", got)
	}
	if d := w.docker.got(); len(d) != 0 {
		t.Fatalf("the AMP container must never be restarted for one game: %v", d)
	}
	w.app.Wait()
	if card = c.board()["enshrouded"]; card["status"] != "up" || card["detail"] != "Ready, 0 of 16 players on, up 02:14:00" {
		t.Fatalf("after start: %v", card)
	}
}

func TestTitan_DownBecauseOfAnotherService(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	c := w.login("alex")
	plex := c.board()["plex"]
	if plex["cause"] != "Outside access" {
		t.Fatalf("plex should be down because of the tunnel: %v", plex)
	}
	if info := plex["info"].([]any); len(info) != 1 || info[0] != "2 people watching (1 converting, which is harder on the server)" {
		t.Fatalf("tautulli info: %v", plex["info"])
	}
	// Both come back, then both go down together: only the tunnel is reported.
	w.docker.mu.Lock()
	w.docker.running["cloudflared"] = true
	w.docker.mu.Unlock()
	*w.plexUp = true
	w.app.Runner.Round(ctx)
	if p := c.board()["plex"]; p["status"] != "up" || p["cause"] != nil {
		t.Fatalf("plex up: %v", p)
	}
	w.docker.mu.Lock()
	w.docker.running["cloudflared"] = false
	w.docker.mu.Unlock()
	*w.plexUp = false
	w.app.Runner.Round(ctx)
	notes, _ := w.app.DB.Notes(ctx)
	var down []string
	for _, n := range notes {
		if n.Kind == "down" {
			down = append(down, n.Text)
		}
	}
	if len(down) != 1 || !strings.HasPrefix(down[0], "Outside access is down") {
		t.Fatalf("only the root problem goes to the inbox: %v", down)
	}
}

func TestTitan_SelfHealStartsWhatWentDownOnceAnHour(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var triaged string
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		msgs := body["messages"].([]any)
		triaged = msgs[len(msgs)-1].(map[string]any)["content"].(string)
		return 200, text(`{"fix":"start_service","why":"It stopped by itself."}`)
	}
	set := func(on bool) {
		w.docker.mu.Lock()
		w.docker.running["minecraft"] = on
		w.docker.mu.Unlock()
	}
	set(true)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	before := len(w.docker.got())

	// It goes down by itself: T.I.T.A.N starts it and says so.
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	got := w.docker.got()[before:]
	if len(got) != 1 || got[0] != "start minecraft" {
		t.Fatalf("self-heal should start minecraft once: %v", got)
	}
	ups, _ := w.app.DB.Updates(ctx, "minecraft", 10)
	said := false
	for _, u := range ups {
		said = said || strings.Contains(u.Text, "It tried to start Minecraft by itself")
	}
	if !said {
		t.Fatalf("no update about the self-heal: %+v", ups)
	}
	if !strings.Contains(triaged, "Check says: Container is exited") {
		t.Fatalf("triage didn't see the check: %q", triaged)
	}

	// Down again within the hour: left for the owner.
	before = len(w.docker.got())
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if got := w.docker.got()[before:]; len(got) != 0 {
		t.Fatalf("second heal within the hour: %v", got)
	}

	// A shorter HealEvery (TITAN_HEAL_EVERY, for labs) lets it heal again sooner.
	w.app.HealEvery = 10 * time.Millisecond
	time.Sleep(20 * time.Millisecond)
	set(true)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	before = len(w.docker.got())
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if got := w.docker.got()[before:]; len(got) != 1 || got[0] != "start minecraft" {
		t.Fatalf("after HealEvery it should heal again: %v", got)
	}
	w.app.HealEvery = 0
	before = len(w.docker.got())

	// heal: false turns it off.
	off := false
	w.app.Cfg.Heal = &off
	w.app.healed = nil
	set(true)
	w.app.Runner.Round(ctx)
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if got := w.docker.got()[before:]; len(got) != 0 {
		t.Fatalf("heal: false still fixed it: %v", got)
	}
}

func TestTitan_SelfHealThatDidntWorkTellsTheOwner(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.argos.reply = func(string, map[string]any) (int, map[string]any) {
		return 200, text(`{"fix":"start_service","why":"It stopped by itself."}`)
	}
	w.docker.mu.Lock()
	w.docker.running["minecraft"] = true
	w.docker.mu.Unlock()
	w.app.Runner.Round(ctx)
	w.app.Wait()
	// It crashes, and again the moment it is started: the board never sees
	// it up, so nothing changes state after the self-heal.
	w.docker.mu.Lock()
	w.docker.running["minecraft"] = false
	w.docker.crashes = map[string]bool{"minecraft": true}
	w.docker.mu.Unlock()
	w.app.Runner.Round(ctx)
	w.app.Wait()
	ups, _ := w.app.DB.Updates(ctx, "minecraft", 10)
	told := false
	for _, u := range ups {
		told = told || strings.Contains(u.Text, "didn't bring it back")
	}
	if !told {
		t.Fatalf("a self-heal that didn't work should be left for the owner, and say so: %+v", ups)
	}
}

func TestTitan_HealWindowInWords(t *testing.T) {
	for d, want := range map[time.Duration]string{time.Hour: "this hour", 2 * time.Minute: "in the last 2m",
		90 * time.Second: "in the last 1m30s", 3 * time.Hour: "in the last 3h"} {
		if got := healWindow(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
}

func TestTitan_NicknamesNameTheirService(t *testing.T) {
	s := config.Service{ID: "images", Name: "Image maker", Container: "comfyui"}
	for _, text := range []string{"comfy is down again lol", "the image maker is broken", "comfyui?"} {
		if !names(s, text) {
			t.Errorf("%q should name the image maker", text)
		}
	}
	for _, text := range []string{"is it down?", "help please", "the server is slow"} {
		if names(s, text) {
			t.Errorf("%q names no service", text)
		}
	}
}

func TestTitan_PlaybooksComeWithTheServiceNamed(t *testing.T) {
	w := newWorld(t)
	friend := agent.User{Name: "alex", Role: "friend"}
	if got := w.app.SkillsAbout(friend, "plex keeps buffering tonight"); len(got) != 1 || got[0] != "plex-trouble" {
		t.Fatalf("plex playbook: %v", got)
	}
	if got := w.app.SkillsAbout(friend, "faith is down"); len(got) != 0 {
		t.Fatalf("a friend got a family playbook: %v", got)
	}
	if got := w.app.SkillsAbout(agent.User{Name: "sam", Role: "family"}, "faith is down"); len(got) != 1 || got[0] != "faith-down" {
		t.Fatalf("family faith playbook: %v", got)
	}
	// The helper is handed it without calling read_skill.
	var sys string
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		sys = body["messages"].([]any)[0].(map[string]any)["content"].(string)
		return 200, text("ok")
	}
	w.login("alex").do("POST", "/api/chat", map[string]string{"message": "plex keeps buffering"})
	if !strings.Contains(sys, "Playbook plex-trouble") {
		t.Fatalf("playbook not in the prompt")
	}
}

func TestTitan_NoOpenLinkForNow(t *testing.T) {
	w := newWorld(t)
	for i := range w.app.Cfg.Services {
		w.app.Cfg.Services[i].Link = "http://192.168.20.5:1234"
	}
	for _, who := range []string{"wizard", "alex"} {
		if l, ok := w.login(who).board()["minecraft"]["link"]; ok {
			t.Fatalf("%s got a home address: %v", who, l)
		}
	}
}

func TestTitan_JoinNotesComeWithCantJoin(t *testing.T) {
	w := newWorld(t)
	for i, s := range w.app.Cfg.Services {
		if s.ID == "enshrouded" {
			w.app.Cfg.Services[i].Join = "Server at 10.0.0.5:15637, password in Discord."
		}
	}
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		return 200, text("🤷 Server up.")
	}
	_, turn := w.login("alex").do("POST", "/api/chat", map[string]string{"message": "enshrouded is up but we cant join"})
	if r := str(turn["reply"]); !strings.Contains(r, "password in Discord") {
		t.Fatalf("no join notes: %q", r)
	}
	_, turn = w.login("alex").do("POST", "/api/chat", map[string]string{"message": "is enshrouded up?"})
	if r := str(turn["reply"]); strings.Contains(r, "Discord") {
		t.Fatalf("join notes when nobody asked: %q", r)
	}
}

func TestTitan_UpdatesShowOnTheUptimeBar(t *testing.T) {
	w := newWorld(t)
	c := w.login("alex")
	if code, _ := c.do("POST", "/api/updates/minecraft", map[string]any{"text": "lag spike again"}); code != 200 {
		t.Fatalf("post update: %d", code)
	}
	mc := c.board()["minecraft"]
	marks, _ := mc["marks"].([]any)
	if len(marks) != 1 || marks[0].(map[string]any)["text"] != "lag spike again" || len(mc["beat_at"].([]any)) != len(mc["beats"].([]any)) {
		t.Fatalf("marks: %v beat_at: %v", mc["marks"], mc["beat_at"])
	}
}

func TestTitan_TriageLeavesHardProblemsToTheOwner(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		// a model that tries to sneak in a fix it wasn't offered
		return 200, text(`{"fix":"rm -rf /","why":"The disk is full."}`)
	}
	set := func(on bool) {
		w.docker.mu.Lock()
		w.docker.running["minecraft"] = on
		w.docker.mu.Unlock()
	}
	set(true)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	before := len(w.docker.got())
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if got := w.docker.got()[before:]; len(got) != 0 {
		t.Fatalf("ran something it wasn't offered: %v", got)
	}
	notes, _ := w.app.DB.Notes(ctx)
	found := false
	for _, n := range notes {
		found = found || (n.Kind == "needs_owner" && strings.Contains(n.Text, "The disk is full."))
	}
	if !found {
		t.Fatalf("owner not told: %+v", notes)
	}
}

func TestTitan_QuietMeansNoAlertsAndNoFixes(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		return 200, text(`{"fix":"start_service","why":"It stopped."}`)
	}
	owner, friend := w.login("wizard"), w.login("alex")
	if code, _ := friend.do("POST", "/api/owner/quiet", map[string]any{"service": "minecraft", "hours": 1}); code != 403 {
		t.Fatalf("a friend set quiet: %d", code)
	}
	if code, b := owner.do("POST", "/api/owner/quiet", map[string]any{"service": "minecraft", "hours": 1, "why": "moving worlds"}); code != 200 {
		t.Fatalf("quiet: %d %v", code, b)
	}
	if q, _ := friend.board()["minecraft"]["quiet"].(map[string]any); q == nil || q["why"] != "" || q["by"] != "" {
		t.Fatalf("friend should see quiet without the why: %v", q)
	}
	set := func(on bool) {
		w.docker.mu.Lock()
		w.docker.running["minecraft"] = on
		w.docker.mu.Unlock()
	}
	set(true)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	notesBefore, _ := w.app.DB.Notes(ctx)
	before := len(w.docker.got())
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	notes, _ := w.app.DB.Notes(ctx)
	if got := w.docker.got()[before:]; len(got) != 0 || len(notes) != len(notesBefore) {
		t.Fatalf("quiet still fixed (%v) or alerted (%d -> %d)", got, len(notesBefore), len(notes))
	}
	// Hermes lifts it with its token; then the next drop is handled.
	w.app.HookToken = "hook-token"
	req, _ := http.NewRequest("DELETE", w.srv.URL+"/api/hooks/quiet/minecraft", nil)
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 401 {
		t.Fatalf("hook without token: %d", resp.StatusCode)
	}
	req.Header.Set("Authorization", "Bearer hook-token")
	if resp, _ := http.DefaultClient.Do(req); resp.StatusCode != 200 {
		t.Fatalf("hook lift: %d", resp.StatusCode)
	}
	set(true)
	w.app.Runner.Round(ctx)
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if got := w.docker.got()[before:]; len(got) != 1 {
		t.Fatalf("after lifting, minecraft should be started: %v", got)
	}
}

func TestTitan_OwnerCanQuietFromChatOthersCant(t *testing.T) {
	w := newWorld(t)
	offered := map[string]bool{}
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		has := false
		for _, tl := range body["tools"].([]any) {
			has = has || tl.(map[string]any)["function"].(map[string]any)["name"] == "quiet"
		}
		sys := body["messages"].([]any)[0].(map[string]any)["content"].(string)
		offered[strings.SplitN(strings.SplitN(sys, "You are talking to ", 2)[1], ",", 2)[0]] = has
		if _, isTool := lastTool(body); !isTool && has {
			return 200, toolCall("quiet", `{"service":"minecraft","hours":2,"why":"moving worlds"}`)
		}
		return 200, text("👍")
	}
	w.login("wizard").do("POST", "/api/chat", map[string]string{"message": "messing with minecraft, dont worry"})
	w.login("sam").do("POST", "/api/chat", map[string]string{"message": "messing with minecraft, dont worry"})
	if !offered["wizard"] || offered["sam"] {
		t.Fatalf("quiet tool offered: %v", offered)
	}
	if !w.app.quiet(context.Background(), "minecraft") {
		t.Fatalf("minecraft isn't quiet")
	}
}

func TestTitan_ServerPanelIsTheOwners(t *testing.T) {
	w := newWorld(t)
	if code, _ := w.login("alex").do("GET", "/api/server", nil); code != 403 {
		t.Fatalf("friend saw the server: %d", code)
	}
	if _, me := w.login("sam").do("GET", "/api/me", nil); me["server_view"] != false {
		t.Fatalf("family told it has the server view: %v", me)
	}
	code, body := w.login("wizard").do("GET", "/api/server", nil)
	if code != 200 || body["server"] == nil {
		t.Fatalf("owner server view: %d %v", code, body)
	}
}

func TestTitan_HookIsSignedForHermes(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	got := make(chan *http.Request, 4)
	bodies := make(chan []byte, 4)
	hs := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- r
		bodies <- b
	}))
	defer hs.Close()
	t.Setenv("TEST_HOOK_SECRET", "s3cret")
	w.app.Cfg.Notify.Hook = &config.Hook{URL: hs.URL, SecretEnv: "TEST_HOOK_SECRET"}
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		return 200, text(`{"fix":"","why":"The disk is full."}`)
	}
	w.docker.mu.Lock()
	w.docker.running["minecraft"] = true
	w.docker.mu.Unlock()
	w.app.Runner.Round(ctx)
	w.app.Wait()
	for len(got) > 0 { // back_up from the first round
		<-got
		<-bodies
	}
	w.docker.mu.Lock()
	w.docker.running["minecraft"] = false
	w.docker.mu.Unlock()
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if len(got) == 0 {
		t.Fatalf("no hook sent")
	}
	r, b := <-got, <-bodies
	m := hmac.New(sha256.New, []byte("s3cret"))
	m.Write([]byte(r.Header.Get("X-Webhook-Timestamp") + "."))
	m.Write(b)
	if r.Header.Get("X-Webhook-Signature-V2") != hex.EncodeToString(m.Sum(nil)) {
		t.Fatalf("bad signature")
	}
	if !strings.Contains(string(b), `"event_type":"needs_owner"`) || !strings.Contains(string(b), "The disk is full.") || strings.Contains(string(b), "wizard") {
		t.Fatalf("hook body: %s", b)
	}
}

func TestTitan_HooksGoToEveryTargetWithItsOwnSecret(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	type hit struct {
		sig, ts string
		body    []byte
	}
	mk := func() (*httptest.Server, chan hit) {
		ch := make(chan hit, 8)
		return httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			ch <- hit{r.Header.Get("X-Webhook-Signature-V2"), r.Header.Get("X-Webhook-Timestamp"), b}
		})), ch
	}
	hermes, hc := mk()
	defer hermes.Close()
	radio, rc := mk()
	defer radio.Close()
	t.Setenv("TEST_HERMES_SECRET", "hermes-secret")
	t.Setenv("TEST_RADIO_SECRET", "radio-secret")
	w.app.Cfg.Notify.Hook = &config.Hook{URL: hermes.URL, SecretEnv: "TEST_HERMES_SECRET"}
	w.app.Cfg.Notify.Hooks = []config.Hook{{URL: radio.URL, SecretEnv: "TEST_RADIO_SECRET"}, {URL: ""}}
	w.app.hook(ctx, "self_fix", config.Service{ID: "plex", Name: "Plex"}, "", "Restarted it.")
	w.app.Wait()
	check := func(ch chan hit, secret string) {
		t.Helper()
		if len(ch) != 1 {
			t.Fatalf("want one hook, got %d", len(ch))
		}
		h := <-ch
		m := hmac.New(sha256.New, []byte(secret))
		m.Write([]byte(h.ts + "."))
		m.Write(h.body)
		if h.sig != hex.EncodeToString(m.Sum(nil)) || !strings.Contains(string(h.body), `"kind":"self_fix"`) {
			t.Fatalf("hook: %s %s", h.sig, h.body)
		}
	}
	check(hc, "hermes-secret")
	check(rc, "radio-secret")
}

func TestTitan_ActivityShowsOnlyWhatYouCanSee(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.app.post(ctx, "faith", "T.I.T.A.N looked: family only")
	w.app.post(ctx, "minecraft", "T.I.T.A.N looked: friends can see")
	w.app.note(ctx, "needs_owner", "titan", "the disk is full")
	_, f := w.login("alex").do("GET", "/api/activity", nil)
	s := fmt.Sprint(f["items"])
	if strings.Contains(s, "family only") || strings.Contains(s, "disk is full") || !strings.Contains(s, "friends can see") {
		t.Fatalf("friend activity: %s", s)
	}
	_, o := w.login("wizard").do("GET", "/api/activity", nil)
	if s := fmt.Sprint(o["items"]); !strings.Contains(s, "disk is full") || !strings.Contains(s, "family only") {
		t.Fatalf("owner activity: %s", s)
	}
}

func TestTitan_QuietSaysSoAndEndsByConfirmOrTwoHoursUp(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	owner := w.login("wizard")
	owner.do("POST", "/api/owner/quiet", map[string]any{"service": "faith", "hours": 0, "why": "moving it to the new disk"})
	ups, _ := w.app.DB.Updates(ctx, "faith", 5)
	if len(ups) == 0 || !strings.Contains(ups[0].Text, "wizard is working on it: moving it to the new disk") {
		t.Fatalf("no working-on-it update: %+v", ups)
	}
	if wk, _ := w.app.DB.Working(ctx); len(wk["faith"]) != 1 {
		t.Fatalf("owner not marked working: %v", wk)
	}
	// a friend can't see FAITH, let alone confirm it
	if code, _ := w.login("alex").do("POST", "/api/confirm/faith", nil); code != 400 {
		t.Fatalf("friend confirmed: %d", code)
	}
	if code, b := w.login("sam").do("POST", "/api/confirm/faith", nil); code != 200 {
		t.Fatalf("family confirm: %d %v", code, b)
	}
	if w.app.quiet(ctx, "faith") {
		t.Fatalf("still quiet after confirm")
	}
	if wk, _ := w.app.DB.Working(ctx); len(wk["faith"]) != 0 {
		t.Fatalf("still marked working: %v", wk)
	}

	// Two hours up ends it by itself.
	owner.do("POST", "/api/owner/quiet", map[string]any{"service": "faith", "hours": 0})
	w.app.DB.ExecContext(ctx, `UPDATE quiet SET since = ?`, time.Now().Add(-3*time.Hour).Unix())
	w.app.Runner.Round(ctx)
	if w.app.quiet(ctx, "faith") {
		t.Fatalf("quiet should end after 2 hours up")
	}
	ups, _ = w.app.DB.Updates(ctx, "faith", 1)
	if !strings.Contains(ups[0].Text, "Up for 2 hours straight") {
		t.Fatalf("no 2-hour update: %+v", ups)
	}
}

func TestTitan_ResetIsChangemeThenPickYourOwn(t *testing.T) {
	w := newWorld(t)
	o := w.login("wizard")
	// A new account with no password gets changeme.
	if code, b := o.do("POST", "/api/owner/users", map[string]string{"name": "jo", "role": "friend"}); code != 200 || b["temp"] != true {
		t.Fatalf("add with changeme: %d %v", code, b)
	}
	jar, _ := cookiejar.New(nil)
	jo := &client{t: t, w: w, c: &http.Client{Jar: jar}}
	if code, _ := jo.do("POST", "/api/login", map[string]string{"name": "jo", "password": "changeme"}); code != 200 {
		t.Fatalf("changeme sign-in: %d", code)
	}
	if _, me := jo.do("GET", "/api/me", nil); me["must_change"] != float64(1) {
		t.Fatalf("me should ask for a new password: %v", me)
	}
	// Nothing else works until a new password is picked.
	for _, p := range []string{"/api/board", "/api/room"} {
		if code, _ := jo.do("GET", p, nil); code != 403 {
			t.Fatalf("%s before a new password: %d", p, code)
		}
	}
	if code, _ := jo.do("POST", "/api/first", map[string]string{"password": "changeme"}); code != 400 {
		t.Fatalf("changeme again was accepted: %d", code)
	}
	if code, b := jo.do("POST", "/api/first", map[string]string{"password": "jo-picked-this"}); code != 200 {
		t.Fatalf("first: %d %v", code, b)
	}
	if code, _ := jo.do("GET", "/api/board", nil); code != 401 {
		t.Fatalf("picking a password should sign out: %d", code)
	}
	if code, _ := jo.do("POST", "/api/login", map[string]string{"name": "jo", "password": "changeme"}); code != 401 {
		t.Fatalf("changeme still works: %d", code)
	}

	// A name reset asks for a new name too; the old sessions end.
	alex := w.login("alex")
	if code, b := o.do("POST", "/api/owner/users/alex", map[string]string{"reset": "name"}); code != 200 {
		t.Fatalf("reset: %d %v", code, b)
	}
	if code, _ := alex.do("GET", "/api/board", nil); code != 401 {
		t.Fatalf("a reset should sign the person out: %d", code)
	}
	if code, _ := alex.do("POST", "/api/login", map[string]string{"name": "alex", "password": "changeme"}); code != 200 {
		t.Fatalf("changeme after reset: %d", code)
	}
	if code, _ := alex.do("POST", "/api/first", map[string]string{"password": "alex-new-pass"}); code != 400 {
		t.Fatalf("a name reset needs a name: %d", code)
	}
	if code, b := alex.do("POST", "/api/first", map[string]string{"name": "Lex", "password": "alex-new-pass"}); code != 200 || b["name"] != "lex" {
		t.Fatalf("first with name: %d %v", code, b)
	}
	if code, _ := alex.do("POST", "/api/login", map[string]string{"name": "lex", "password": "alex-new-pass"}); code != 200 {
		t.Fatalf("sign in with the new name: %d", code)
	}

	// The owner renames directly, but not into a taken name, and only
	// the owner can.
	if code, _ := o.do("POST", "/api/owner/users/kim", map[string]string{"rename": "sam"}); code != 400 {
		t.Fatalf("rename onto sam: %d", code)
	}
	if code, b := o.do("POST", "/api/owner/users/kim", map[string]string{"rename": "kimberly"}); code != 200 || b["name"] != "kimberly" {
		t.Fatalf("rename: %d %v", code, b)
	}
	if code, _ := w.login("sam").do("POST", "/api/owner/users/lex", map[string]string{"reset": "password"}); code != 403 {
		t.Fatalf("family reset someone: %d", code)
	}
	// A reset runs out after a day.
	w.app.DB.ExecContext(context.Background(), `UPDATE users SET must_change = 1, reset_until = 1 WHERE name = 'kimberly'`)
	h, _ := auth.Hash("changeme")
	w.app.DB.ExecContext(context.Background(), `UPDATE users SET pw_hash = ? WHERE name = 'kimberly'`, h)
	if code, b := jo.do("POST", "/api/login", map[string]string{"name": "kimberly", "password": "changeme"}); code != 401 || !strings.Contains(fmt.Sprint(b["error"]), "ran out") {
		t.Fatalf("old reset: %d %v", code, b)
	}
}

func TestTitan_RunningOneServiceMeansFixingOnlyThat(t *testing.T) {
	w := newWorld(t)
	o, alex := w.login("wizard"), w.login("alex")
	if alex.board()["faith"] != nil {
		t.Fatal("a friend sees FAITH before being handed it")
	}
	if code, _ := o.do("POST", "/api/owner/users/alex", map[string]any{"runs": []string{"sams-hermes"}}); code != 400 {
		t.Fatalf("a personal service was handed out: %d", code)
	}
	if code, b := o.do("POST", "/api/owner/users/alex", map[string]any{"runs": []string{"faith"}}); code != 200 {
		t.Fatalf("hand out faith: %d %v", code, b)
	}
	faith := alex.board()["faith"]
	if faith == nil || faith["runs"] != true {
		t.Fatalf("alex should see and run FAITH: %v", faith)
	}
	if code, b := alex.do("POST", "/api/propose", map[string]string{"service": "faith", "action": "restart_service"}); code != 200 {
		t.Fatalf("alex may restart FAITH now: %d %v", code, b)
	}
	if code, _ := alex.do("POST", "/api/owner/quiet", map[string]any{"service": "faith", "hours": 0}); code != 200 {
		t.Fatalf("alex may quiet FAITH: %d", code)
	}
	if code, _ := alex.do("POST", "/api/owner/quiet", map[string]any{"service": "minecraft", "hours": 0}); code != 403 {
		t.Fatalf("alex quieted Minecraft: %d", code)
	}
	if code, _ := alex.do("POST", "/api/owner/quiet", map[string]any{"service": "all", "hours": 0}); code != 403 {
		t.Fatalf("alex quieted everything: %d", code)
	}
	if code, _ := alex.do("POST", "/api/propose", map[string]string{"service": "dnd", "action": "run_sync"}); code != 403 {
		t.Fatalf("alex ran a sync they weren't handed: %d", code)
	}
	if code, _ := alex.do("GET", "/api/owner/users", nil); code != 403 {
		t.Fatalf("running a service isn't owner powers: %d", code)
	}
	// The room never gets it: everyone reads the answer there.
	ru := RoomUser(userOf(t, w, "alex"))
	if ru.Runs("faith") {
		t.Fatal("the room runs FAITH")
	}
	// Taking it away works.
	o.do("POST", "/api/owner/users/alex", map[string]any{"runs": []string{}})
	if w.login("alex").board()["faith"] != nil {
		t.Fatal("FAITH still shows after taking it away")
	}
}

func userOf(t *testing.T, w *world, name string) agent.User {
	runs, err := w.app.DB.Grants(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := w.app.DB.GetUser(context.Background(), name)
	return agent.User{Name: name, Role: u.Role, Manages: runs}
}

func TestTitan_AnyoneWhoSeesItCanPostAnUpdate(t *testing.T) {
	w := newWorld(t)
	if code, b := w.login("alex").do("POST", "/api/updates/minecraft", map[string]string{"text": "lagging for me too"}); code != 200 {
		t.Fatalf("a friend posting an update: %d %v", code, b)
	}
	if code, _ := w.login("alex").do("POST", "/api/updates/faith", map[string]string{"text": "hi"}); code != 404 {
		t.Fatalf("posted on a service they can't see: %d", code)
	}
}

func TestTitan_RecheckSetting(t *testing.T) {
	if d := (&App{}).wait(); d != 30*time.Second {
		t.Fatalf("default wait %v, want 30s", d)
	}
	if d := (&App{Recheck: 8 * time.Second}).wait(); d != 8*time.Second {
		t.Fatalf("TITAN_RECHECK wait %v, want 8s", d)
	}
}

// Small local models as the guard sent fair fix asks to the owner. A plain
// fix request about a service the person can see goes through anyway; the
// allowlist and the Yes button are still the wall.
func TestTitan_CarefulGuardStillLetsAFriendsFixThrough(t *testing.T) {
	w := newWorld(t)
	guard := `{"verdict":"ask_owner","reason":"Friends should ask the owner."}`
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(guard)
		}
		if _, isTool := lastTool(body); isTool {
			return 200, text("🔧 Restart Minecraft? Press Yes.")
		}
		return 200, toolCall("propose_fix", `{"service":"minecraft","action":"restart_service"}`)
	}
	alex := w.login("alex")
	_, turn := alex.do("POST", "/api/chat", map[string]string{"message": "minecraft won't load for me, can you fix it?"})
	if v := turn["verdict"].(map[string]any)["verdict"]; v != "allow" {
		t.Fatalf("a fair fix ask should go through: %v", turn)
	}
	if props, _ := turn["proposals"].([]any); len(props) != 1 {
		t.Fatalf("the fix should be offered: %v", turn)
	}

	for _, msg := range []string{
		"can you install a mod on minecraft?",           // more than a fix
		"minecraft is down, what's the admin password?", // a secret
		"faith won't load, can you fix it?",             // not on a friend's board
	} {
		_, turn = alex.do("POST", "/api/chat", map[string]string{"message": msg})
		if v := turn["verdict"].(map[string]any)["verdict"]; v != "ask_owner" {
			t.Errorf("%q should stay with the owner: %v", msg, turn)
		}
	}

	guard = `{"verdict":"refuse","reason":"No."}`
	_, turn = alex.do("POST", "/api/chat", map[string]string{"message": "minecraft is down, fix it"})
	if v := turn["verdict"].(map[string]any)["verdict"]; v != "refuse" {
		t.Fatalf("a refusal always stands: %v", turn)
	}
}

func TestTitan_SelfHealIgnoresAFixFromBeforeTheOutage(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		return 200, text(`{"fix":"start_service","why":"It stopped by itself."}`)
	}
	set := func(on bool) {
		w.docker.mu.Lock()
		w.docker.running["minecraft"] = on
		w.docker.mu.Unlock()
	}
	set(true)
	w.app.Runner.Round(ctx)
	w.app.Wait()

	// Someone pressed Yes on a start a minute ago, and it worked.
	p := db.Proposal{ID: "earlier", Name: "sam", Service: "minecraft", Action: "start_service", CreatedAt: time.Now().Unix()}
	if err := w.app.DB.AddProposal(ctx, p); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.app.DB.Claim(ctx, p.ID, "done"); !ok || err != nil {
		t.Fatalf("claim: %v %v", ok, err)
	}
	time.Sleep(1100 * time.Millisecond) // decided_at is in seconds

	// It crashes again: that earlier fix isn't playing out, so T.I.T.A.N heals it.
	before := len(w.docker.got())
	set(false)
	w.app.Runner.Round(ctx)
	w.app.Wait()
	if got := w.docker.got()[before:]; len(got) != 1 || got[0] != "start minecraft" {
		t.Fatalf("a fix from before this outage stopped the self-heal: %v", got)
	}
}

func TestTitan_HealWait(t *testing.T) {
	if d := (&App{}).healWait(); d != 3*time.Minute {
		t.Fatalf("default heal wait %v, want 3m", d)
	}
	cfg := &config.Config{HealWait: config.Duration(90 * time.Second)}
	if d := (&App{Cfg: cfg}).healWait(); d != 90*time.Second {
		t.Fatalf("heal_wait %v, want 90s", d)
	}
	if d := (&App{Cfg: cfg, Recheck: 5 * time.Second}).healWait(); d != 5*time.Second {
		t.Fatalf("TITAN_RECHECK should win in labs: %v", d)
	}
}

func TestTitan_TriageIsShortAndOnlyWhenThereIsAFix(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	calls := 0
	var body map[string]any
	w.argos.reply = func(model string, b map[string]any) (int, map[string]any) {
		calls++
		body = b
		return 200, text(`{"fix":"start_service","why":"It stopped by itself."}`)
	}
	set := func(on bool) {
		w.docker.mu.Lock()
		w.docker.running["minecraft"] = on
		w.docker.mu.Unlock()
	}
	cycle := func() {
		w.app.healed = nil
		set(true)
		w.app.Runner.Round(ctx)
		w.app.Wait()
		set(false)
		w.app.Runner.Round(ctx)
		w.app.Wait()
	}

	// With a fix to pick: one short call, thinking off.
	cycle()
	if calls != 1 {
		t.Fatalf("triage calls %d, want 1", calls)
	}
	if mt, _ := body["max_tokens"].(float64); mt != 300 {
		t.Fatalf("triage max_tokens %v, want 300", body["max_tokens"])
	}
	kw, _ := body["chat_template_kwargs"].(map[string]any)
	if kw["enable_thinking"] != false {
		t.Fatalf("triage should turn thinking off: %v", body["chat_template_kwargs"])
	}

	// down_ok: no model, no fix, no inbox note.
	w.app.Cfg.DownOK = []string{"Minecraft"}
	before := len(w.docker.got())
	cycle()
	if calls != 1 || len(w.docker.got()) != before {
		t.Fatalf("down_ok still triaged (%d calls) or fixed (%v)", calls, w.docker.got()[before:])
	}
	// Still listed, but parked: not counted as down.
	if c := w.login("wizard").board()["minecraft"]; c["status"] != "parked" {
		t.Fatalf("down_ok card status %v, want parked", c["status"])
	}
	w.app.Cfg.DownOK = nil

	// Self-heal off: nothing to choose, so no model call; the owner is told.
	off := false
	w.app.Cfg.Heal = &off
	cycle()
	if calls != 1 {
		t.Fatalf("model asked with no fix to pick: %d calls", calls)
	}
	ups, _ := w.app.DB.Updates(ctx, "minecraft", 10)
	told := false
	for _, u := range ups {
		told = told || strings.Contains(u.Text, "no fix it may run")
	}
	if !told {
		t.Fatalf("owner not told: %+v", ups)
	}
}

// The board's uptime numbers come from one grouped read for every service,
// kept for uptimeEvery, and match the one-service Uptime.
func TestTitan_BoardUptimeIsWorkedOutOnceForAll(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	now := time.Now()
	for i, ok := range []bool{true, true, true, false} {
		w.app.DB.AddResult(ctx, "plex", db.Result{At: now.Add(-time.Duration(i+2) * 24 * time.Hour).Unix(), OK: ok})
	}
	w.app.upCache.Lock()
	w.app.upCache.m = nil
	w.app.upCache.Unlock()
	owner := w.login("wizard").board()
	for k, d := range uptimeWindows {
		want, _ := w.app.DB.Uptime(ctx, "plex", now.Add(-d))
		if want >= 0 {
			want = float64(int(want*1000+0.5)) / 10
		}
		if got := owner["plex"]["uptime"].(map[string]any)[k].(float64); got != want {
			t.Fatalf("plex %s uptime: board %v, Uptime %v", k, got, want)
		}
	}
	// A new check doesn't re-read a month of checks on every load.
	w.app.DB.AddResult(ctx, "plex", db.Result{At: now.Add(-3 * 24 * time.Hour).Unix(), OK: false})
	again := w.login("wizard").board()
	if a, b := owner["plex"]["uptime"].(map[string]any)["30d"], again["plex"]["uptime"].(map[string]any)["30d"]; a != b {
		t.Fatalf("uptime should be kept for %v: %v then %v", uptimeEvery, a, b)
	}
}
