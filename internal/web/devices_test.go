package web

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"
)

const (
	familyKey = "family-tablet-key-0123456789"
	ownerKey  = "household-tablet-key-0123456789"
)

// withDevices gives the world a Family tablet (kiosk-2) and a Household
// tablet with the owner role (kiosk-1).
func withDevices(t *testing.T, w *world) {
	t.Helper()
	env := map[string]string{"TITAN_DEVICE_ROLE_KIOSK_1": "owner"}
	d, err := DevicesFromEnv([]string{"TITAN_DEVICE_KEY_KIOSK_2=" + familyKey, "TITAN_DEVICE_KEY_KIOSK_1=" + ownerKey, "PATH=/bin"}, func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	w.app.Devices = d
	if err := w.app.SyncDevices(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// api is a call to /api/v1 with a device key.
func (w *world) api(key, method, path string, body any) (int, map[string]any) {
	w.t.Helper()
	var r *strings.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = strings.NewReader(string(b))
	} else {
		r = strings.NewReader("")
	}
	req, _ := http.NewRequest(method, w.srv.URL+path, r)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// tablet signs in the page the way the tablet's #device= link does.
func (w *world) tablet(key string) *client {
	jar, _ := cookiejar.New(nil)
	c := &client{t: w.t, w: w, c: &http.Client{Jar: jar}}
	if code, body := c.do("POST", "/api/device", map[string]string{"key": key}); code != 200 {
		w.t.Fatalf("device sign-in: %d %v", code, body)
	}
	return c
}

func TestTitan_DeviceKeysFromEnv(t *testing.T) {
	none := func(string) string { return "" }
	if _, err := DevicesFromEnv([]string{"TITAN_DEVICE_KEY_KIOSK_2=short"}, none); err == nil || !strings.Contains(err.Error(), "24") {
		t.Fatalf("short key: %v", err)
	}
	if _, err := DevicesFromEnv([]string{"TITAN_DEVICE_KEY_KIOSK_2=" + familyKey}, func(string) string { return "admin" }); err == nil {
		t.Fatal("a role that isn't friend, family or owner must be refused")
	}
	d, err := DevicesFromEnv([]string{"TITAN_DEVICE_KEY_KIOSK_2=" + familyKey}, none)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := d.Find(familyKey); !ok || got.Name != "kiosk-2" || got.Role != "family" {
		t.Fatalf("KIOSK_2 should be kiosk-2, family by default: %+v %v", got, ok)
	}
	if _, ok := d.Find(familyKey + "x"); ok {
		t.Fatal("a wrong key must not match")
	}
	if _, ok := d.Find(""); ok {
		t.Fatal("no key must not match")
	}
}

func TestTitan_DeviceAccountsNeverTakeAPersonsName(t *testing.T) {
	w := newWorld(t)
	d, _ := DevicesFromEnv([]string{"TITAN_DEVICE_KEY_SAM=" + familyKey}, func(string) string { return "owner" })
	w.app.Devices = d
	if err := w.app.SyncDevices(context.Background()); err == nil || !strings.Contains(err.Error(), "person") {
		t.Fatalf("a device called sam must not take over sam's account: %v", err)
	}
	if u, _ := w.app.DB.GetUser(context.Background(), "sam"); u.Role != "family" || u.Hash == deviceHash {
		t.Fatalf("sam's account changed: %+v", u)
	}
	// A device's account can't be signed in to with a password.
	withDevices(t, w)
	if _, _, err := w.app.Auth.Login(context.Background(), "kiosk-2", deviceHash); err == nil {
		t.Fatal("no password opens a device account")
	}
	// A key taken out of env takes its account (and sign-ins) with it.
	c := w.tablet(familyKey)
	w.app.Devices, _ = DevicesFromEnv(nil, func(string) string { return "" })
	if err := w.app.SyncDevices(context.Background()); err != nil {
		t.Fatal(err)
	}
	if code, _ := c.do("GET", "/api/me", nil); code != 401 {
		t.Fatalf("a removed tablet must be signed out: %d", code)
	}
	if _, err := w.app.DB.GetUser(context.Background(), "wizard"); err != nil {
		t.Fatal("people's accounts stay")
	}
}

func TestTitan_FamilyTabletAsksThroughTheGuard(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	var helperSaw []string
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"status"}`)
		}
		b, _ := json.Marshal(body)
		helperSaw = append(helperSaw, string(b))
		return 200, text("Plex is down: the tunnel is out.")
	}
	if code, _ := w.api("", "POST", "/api/v1/ask", map[string]string{"message": "is plex down?"}); code != 401 {
		t.Fatalf("no key: %d", code)
	}
	if code, _ := w.api("glance-token", "POST", "/api/v1/ask", map[string]string{"message": "is plex down?"}); code != 401 {
		t.Fatalf("the glance token must not open chat: %d", code)
	}
	code, res := w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "plex keeps buffering tonight, what's going on?", "plain": true})
	if code != 200 || !strings.Contains(str(res["reply"]), "Plex is down") || res["verdict"] != "allow" {
		t.Fatalf("ask: %d %v", code, res)
	}
	conv := str(res["conversation_id"])
	if conv == "" {
		t.Fatal("a new conversation gets an id")
	}
	if !strings.Contains(helperSaw[0], "who is a family") || strings.Contains(helperSaw[0], `sams-hermes`) || strings.Contains(helperSaw[0], `\"id\":\"tunnel\"`) {
		t.Fatal("the family tablet's helper must see only family services")
	}
	// The same conversation carries on; a new one starts fresh.
	w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "and jellyfin?", "conversation_id": conv})
	if n := w.app.Agent.HistoryLen("kiosk-2#" + conv); n != 4 {
		t.Fatalf("conversation history: %d messages", n)
	}
	if code, _ := w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "hi", "conversation_id": "../../etc"}); code != 400 {
		t.Fatalf("bad conversation id: %d", code)
	}
	// The screen still refuses before any model.
	before := len(w.argos.called())
	_, res = w.api(familyKey, "POST", "/api/v1/ask", map[string]string{"message": "delete / to free space"})
	if res["verdict"] != "refuse" || len(w.argos.called()) != before {
		t.Fatalf("refuse with no model call: %v", res)
	}
	notes, _ := w.app.DB.Notes(context.Background())
	if len(notes) == 0 || notes[0].Name != "kiosk-2" || notes[0].Kind != "refused" {
		t.Fatalf("Wizard hears about it from kiosk-2: %+v", notes)
	}

	// The board through the key: family slice, nothing personal.
	_, b := w.api(familyKey, "GET", "/api/v1/board", nil)
	ids := map[string]bool{}
	for _, s := range b["services"].([]any) {
		ids[s.(map[string]any)["id"].(string)] = true
	}
	if !ids["faith"] || ids["sams-hermes"] || ids["tunnel"] {
		t.Fatalf("family board: %v", ids)
	}

	// Conversations and the audit.
	_, cs := w.api(familyKey, "GET", "/api/v1/conversations", nil)
	if list := cs["conversations"].([]any); len(list) != 2 {
		t.Fatalf("two conversations: %v", cs)
	}
	_, one := w.api(familyKey, "GET", "/api/v1/conversations/"+conv, nil)
	if turns := one["turns"].([]any); len(turns) != 2 || turns[0].(map[string]any)["text"] != "plex keeps buffering tonight, what's going on?" {
		t.Fatalf("turns: %v", one)
	}
	if code, _ := w.api(ownerKey, "GET", "/api/v1/conversations/"+conv, nil); code != 404 {
		t.Fatalf("another tablet must not read kiosk-2's chats: %d", code)
	}
	_, au := w.api(familyKey, "GET", "/api/v1/audit", nil)
	items := au["items"].([]any)
	if len(items) != 3 || items[0].(map[string]any)["verdict"] != "refuse" {
		t.Fatalf("audit, newest first: %v", au)
	}
}

func TestTitan_TabletFixWaitsForItsOwnYes(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"a listed fix"}`)
		}
		out, isTool := lastTool(body)
		switch {
		case !isTool:
			return 200, toolCall("propose_fix", `{"service":"minecraft","action":"start_service"}`)
		case strings.Contains(out, "Offered"):
			return 200, text("Minecraft is stopped. Press Yes and I'll start it.")
		}
		return 200, text("hm")
	}
	_, res := w.api(familyKey, "POST", "/api/v1/ask", map[string]string{"message": "start the minecraft server"})
	props := res["proposals"].([]any)
	if len(props) != 1 {
		t.Fatalf("one fix offered: %v", res)
	}
	id := props[0].(map[string]any)["id"].(string)
	if len(w.docker.got()) != 0 {
		t.Fatal("nothing runs before Yes")
	}
	if code, _ := w.api(ownerKey, "POST", "/api/v1/proposals/"+id, map[string]bool{"yes": true}); code != 409 {
		t.Fatalf("another tablet can't press kiosk-2's Yes: %d", code)
	}
	if code, _ := w.login("wizard").do("POST", "/api/proposals/"+id, map[string]bool{"yes": true}); code != 409 {
		t.Fatalf("not even the owner presses it for the tablet: %d", code)
	}
	code, r := w.api(familyKey, "POST", "/api/v1/proposals/"+id, map[string]bool{"yes": true})
	if code != 200 || !strings.Contains(str(r["result"]), "started") {
		t.Fatalf("yes: %d %v", code, r)
	}
	w.app.Wait()
	_, au := w.api(familyKey, "GET", "/api/v1/audit", nil)
	var fix map[string]any
	for _, it := range au["items"].([]any) {
		if m := it.(map[string]any); m["kind"] == "fix" {
			fix = m
		}
	}
	if fix == nil || fix["state"] != "done" || fix["text"] != "Start Minecraft" {
		t.Fatalf("the audit shows the fix: %v", au)
	}
	// An offer nobody answered shows as expired, not pending for ever.
	_, res = w.api(familyKey, "POST", "/api/v1/ask", map[string]string{"message": "start the minecraft server"})
	id = res["proposals"].([]any)[0].(map[string]any)["id"].(string)
	w.app.DB.Exec(`UPDATE proposals SET created_at = created_at - 3600 WHERE id = ?`, id)
	_, au = w.api(familyKey, "GET", "/api/v1/audit", nil)
	for _, it := range au["items"].([]any) {
		if m := it.(map[string]any); m["kind"] == "fix" && m["state"] == "pending" {
			t.Fatalf("an old offer must read expired: %v", m)
		}
	}
}

func TestTitan_TabletPageCantChangeAccounts(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	if code, _ := (&client{t: t, w: w, c: &http.Client{}}).do("POST", "/api/device", map[string]string{"key": "wrong-key-0123456789abcdef"}); code != 401 {
		t.Fatalf("wrong key: %d", code)
	}
	k1 := w.tablet(ownerKey)
	_, me := k1.do("GET", "/api/me", nil)
	if me["name"] != "kiosk-1" || me["role"] != "owner" || me["device"] != true {
		t.Fatalf("me: %v", me)
	}
	if code, _ := k1.do("GET", "/api/owner/inbox", nil); code != 200 {
		t.Fatalf("the Household tablet has the owner's powers: %d", code)
	}
	if code, _ := k1.do("GET", "/api/owner/users", nil); code != 403 {
		t.Fatalf("but never accounts: %d", code)
	}
	if code, _ := k1.do("POST", "/api/owner/users", map[string]string{"name": "evil", "role": "owner", "password": "password-evil"}); code != 403 {
		t.Fatalf("a tablet must not add accounts: %d", code)
	}
	if code, _ := k1.do("POST", "/api/password", map[string]string{"old": "x", "new": "password-new"}); code != 403 {
		t.Fatalf("or set passwords: %d", code)
	}
	k2 := w.tablet(familyKey)
	if code, _ := k2.do("GET", "/api/owner/inbox", nil); code != 403 {
		t.Fatalf("the Family tablet is family: %d", code)
	}
	b := k2.board()
	if _, ok := b["sams-hermes"]; ok {
		t.Fatal("the Family tablet never sees a person's services")
	}
	// The owner can't turn a tablet into something else from the page.
	o := w.login("wizard")
	if code, _ := o.do("POST", "/api/owner/users/kiosk-2", map[string]string{"role": "owner"}); code != 400 {
		t.Fatalf("roles of tablets live in env: %d", code)
	}
	if code, _ := o.do("POST", "/api/owner/users/kiosk-2", map[string]string{"reset": "password"}); code != 400 {
		t.Fatalf("a reset would give the tablet a password: %d", code)
	}
	if code, _ := o.do("DELETE", "/api/owner/users/kiosk-2", nil); code != 400 {
		t.Fatalf("remove a tablet in env: %d", code)
	}
}

func TestTitan_PageKeepsChatsAndOwnerReadsTabletAudit(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		return 200, text("all good")
	}
	k2 := w.tablet(familyKey)
	k2.do("POST", "/api/chat", map[string]string{"message": "is faith ok?"})
	w.api(familyKey, "POST", "/api/v1/ask", map[string]string{"message": "is plex down?"})
	sam := w.login("sam")
	sam.do("POST", "/api/chat", map[string]string{"message": "my own question"})

	// The page shows its own chat back (not the Assist ones).
	_, ch := k2.do("GET", "/api/chats", nil)
	if turns := ch["turns"].([]any); len(turns) != 1 || turns[0].(map[string]any)["text"] != "is faith ok?" {
		t.Fatalf("page chats: %v", ch)
	}
	// The room's /titan is not kept as anyone's chat.
	sam.do("POST", "/api/room", map[string]string{"text": "/titan is minecraft up?"})
	if _, ch := sam.do("GET", "/api/chats", nil); len(ch["turns"].([]any)) != 1 {
		t.Fatalf("room asks stay in the room: %v", ch)
	}

	o := w.login("wizard")
	_, me := o.do("GET", "/api/me", nil)
	if ds := me["devices"].([]any); len(ds) != 2 {
		t.Fatalf("the owner sees the tablets to pick from: %v", me)
	}
	code, au := o.do("GET", "/api/audit?account=kiosk-2", nil)
	if code != 200 || len(au["items"].([]any)) != 2 {
		t.Fatalf("owner reads kiosk-2's audit: %d %v", code, au)
	}
	if code, _ := o.do("GET", "/api/audit?account=sam", nil); code != 404 {
		t.Fatalf("but never a person's chats: %d", code)
	}
	if code, _ := sam.do("GET", "/api/audit?account=kiosk-2", nil); code != 403 {
		t.Fatalf("family can't read a tablet's audit: %d", code)
	}
	if _, au := sam.do("GET", "/api/audit", nil); len(au["items"].([]any)) != 1 {
		t.Fatalf("sam reads only their own: %v", au)
	}
}

func TestTitan_HomeAssistantMayFrameThePage(t *testing.T) {
	w := newWorld(t)
	if _, err := ParseOrigins("https://ha.example.com 'unsafe-inline'"); err == nil {
		t.Fatal("only origins")
	}
	o, err := ParseOrigins("https://ha.example.com,http://192.168.1.5:8123")
	if err != nil {
		t.Fatal(err)
	}
	w.app.FrameAncestors = o
	resp, err := http.Get(w.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self' https://ha.example.com http://192.168.1.5:8123") {
		t.Fatalf("csp: %s", csp)
	}
}

func TestTitan_StatusQuestionsSkipTheModels(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		return 200, text("**Plex** is *down*. Check the [tunnel](http://x).")
	}
	code, res := w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "is plex down?", "plain": true})
	if code != 200 || len(w.argos.called()) != 0 {
		t.Fatalf("a status question needs no model: %d %v %v", code, res, w.argos.called())
	}
	if r := str(res["reply"]); !strings.Contains(r, "Plex is down because Outside access is down") || strings.Contains(r, "*") {
		t.Fatalf("reply: %q", r)
	}
	// Explain still works after a quick answer: the helper gets the status row.
	k2 := w.tablet(familyKey)
	k2.do("POST", "/api/chat", map[string]string{"message": "is plex down?"})
	if _, ex := k2.do("POST", "/api/explain", map[string]any{}); !strings.Contains(str(ex["reply"]), "Plex") || len(w.argos.called()) != 1 {
		t.Fatalf("explain after a quick answer: %v %v", ex, w.argos.called())
	}
	w.argos.mu.Lock()
	w.argos.calls = nil
	w.argos.mu.Unlock()
	// A service the tablet can't see isn't answered by code (or at all).
	w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "is sam's hermes down?", "plain": true})
	if len(w.argos.called()) == 0 {
		t.Fatal("a service it can't see goes the normal way")
	}
	// A down service with a fix this tablet may ask for goes to the helper,
	// which offers it; plain strips the Markdown.
	n := len(w.argos.called())
	_, res = w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "is minecraft down?", "plain": true})
	if len(w.argos.called()) == n {
		t.Fatal("minecraft is down and fixable: the helper should answer")
	}
	if r := str(res["reply"]); r != "Plex is down. Check the tunnel." {
		t.Fatalf("plain must strip Markdown: %q", r)
	}
	// Fix asks never take the quick path.
	n = len(w.argos.called())
	w.api(familyKey, "POST", "/api/v1/ask", map[string]any{"message": "is faith up? please restart it"})
	if len(w.argos.called()) == n {
		t.Fatal("a fix ask goes through the guard")
	}
}

func TestTitan_NoFixOfferedForAServiceThatIsUp(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	w.argos.reply = func(model string, body map[string]any) (int, map[string]any) {
		if model == "guard-m" {
			return 200, text(`{"verdict":"allow","reason":"ok"}`)
		}
		out, isTool := lastTool(body)
		switch {
		case !isTool:
			return 200, toolCall("propose_fix", `{"service":"faith","action":"restart_service"}`)
		case strings.Contains(out, "Not offered"):
			return 200, text("FAITH is up.")
		}
		return 200, text("I have offered to restart FAITH; press Yes.")
	}
	// FAITH is up: asking about it offers nothing, even when the model tries.
	for _, ask := range []string{"tell me about faith", "is faith up? just wondering what it does"} {
		_, res := w.api(familyKey, "POST", "/api/v1/ask", map[string]string{"message": ask})
		if props := res["proposals"].([]any); len(props) != 0 {
			t.Fatalf("%q: no fix for a service that is up: %v", ask, res)
		}
	}
	// Up but not working for them: the fix may be offered.
	_, res := w.api(familyKey, "POST", "/api/v1/ask", map[string]string{"message": "faith won't answer me, can you restart it?"})
	if props := res["proposals"].([]any); len(props) != 1 {
		t.Fatalf("a reported problem may get its fix: %v", res)
	}
}

func TestTitan_ChatsAreDroppedAfterThreeDays(t *testing.T) {
	w := newWorld(t)
	withDevices(t, w)
	k2 := w.tablet(familyKey)
	k2.do("POST", "/api/chat", map[string]string{"message": "tell me about faith"})
	k2.do("POST", "/api/chat", map[string]string{"message": "and plex?"})
	if w.app.Agent.HistoryLen("kiosk-2") == 0 {
		t.Fatal("the helper remembers the chat")
	}
	// One turn is four days old.
	w.app.DB.Exec(`UPDATE chats SET at = at - 4*86400 WHERE text = 'tell me about faith'`)
	w.app.SweepChats(context.Background())
	_, ch := k2.do("GET", "/api/chats", nil)
	if turns := ch["turns"].([]any); len(turns) != 1 || turns[0].(map[string]any)["text"] != "and plex?" {
		t.Fatalf("only the last three days stay: %v", ch)
	}
	if w.app.Agent.HistoryLen("kiosk-2") == 0 {
		t.Fatal("a chat used today stays in the helper's memory")
	}
	w.app.DB.Exec(`UPDATE chats SET at = at - 3600`)
	w.app.ChatKeep = time.Nanosecond
	w.app.SweepChats(context.Background())
	if n := w.app.Agent.HistoryLen("kiosk-2"); n != 0 {
		t.Fatalf("an idle chat is forgotten: %d", n)
	}
	if _, ch := k2.do("GET", "/api/chats", nil); len(ch["turns"].([]any)) != 0 {
		t.Fatalf("saved chats go too: %v", ch)
	}
}

func TestTitan_PageHasATouchLayout(t *testing.T) {
	w := newWorld(t)
	resp, err := http.Get(w.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var b strings.Builder
	io.Copy(&b, resp.Body)
	for _, want := range []string{"body.touch", `id="uiSwitch"`, "me.device", "(pointer: coarse)", "get('ui')", "#DEB25A", "tap to show", "before the first paint"} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("the page misses %q (touch layout for tablets, ?ui= switch)", want)
		}
	}
}
