package web

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTitan_AutoFixWaitsRunsOnceAndStaysInsideTheLimits(t *testing.T) {
	w := newWorld(t)
	f := w.withAuto(true)
	ctx := context.Background()
	set := func(s string) { f.mu.Lock(); f.probs = s; f.mu.Unlock() }
	said := func() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.bys) }
	line := func(m, act, target string) string {
		return "- fix waiting for Wizard on " + m + ": " + act + " " + target + " (it stopped (again))\n"
	}
	set(line("nas", "restart_service", "plex"))
	c := w.login("wizard")
	seen := &autoFixSeen{}
	start := time.Now()
	pass := func(after time.Duration) { w.app.autoFixPass(ctx, seen, start.Add(after)) }

	// Off until the owner turns it on.
	pass(0)
	pass(time.Hour)
	if said() != 0 {
		t.Fatal("fixed with the switch off")
	}
	if code, _ := w.login("sam").do("PUT", "/api/owner/auto/fix", map[string]any{"on": true}); code != 403 {
		t.Fatal("family turned auto-fix on:", code)
	}
	if code, _ := c.do("PUT", "/api/owner/auto/fix", map[string]any{"on": true}); code != 200 {
		t.Fatal("switch:", code)
	}
	// It waits for the owner first, then says Yes once.
	pass(0)
	pass(autoFixWait - time.Minute)
	if said() != 0 {
		t.Fatal("didn't wait")
	}
	pass(autoFixWait)
	if said() != 1 || f.bys[0] != autoFixBy {
		t.Fatal("no fix:", f.bys)
	}
	pass(autoFixWait + time.Minute)
	pass(3 * autoFixWait)
	if said() != 1 {
		t.Fatal("ran it again")
	}
	notes, err := w.app.DB.Notes(ctx)
	if err != nil || len(notes) == 0 || !strings.Contains(notes[0].Text, "restart_service plex on nas") {
		t.Fatal("the owner wasn't told:", notes, err)
	}
	// Never a reboot or a package update.
	set(line("nas", "reboot", "") + line("nas", "update_packages", ""))
	pass(0)
	pass(autoFixWait)
	pass(2 * autoFixWait)
	if said() != 1 {
		t.Fatal("rebooted:", f.bys)
	}
	// A fix the owner answered (it left the list) isn't run when it comes back.
	set(line("nas", "clean_temp", ""))
	pass(0)
	set("Nothing is wrong right now.")
	pass(time.Minute)
	set(line("nas", "clean_temp", ""))
	pass(2 * time.Minute)
	pass(time.Hour)
	if said() != 1 {
		t.Fatal("ran a fix the owner had answered")
	}
	// Three an hour at most.
	all := ""
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		all += line(n, "restart_service", "x")
	}
	set(all)
	for i := 0; i < 8; i++ {
		pass(autoFixWait + time.Duration(i)*time.Second)
	}
	pass(3 * autoFixWait)
	pass(3*autoFixWait + time.Second)
	pass(3*autoFixWait + 2*time.Second)
	if said() != 3 {
		t.Fatal("over the hourly limit:", said())
	}
}
