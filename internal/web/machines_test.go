package web

import (
	"context"
	"strings"
	"testing"

	"github.com/wizard815/titan/internal/agent"
)

func TestTitan_ChatMachinesIsOwnerOnlyAndOnlyOffers(t *testing.T) {
	w := newWorld(t)
	f := w.withAuto(true)
	ctx := context.Background()
	owner := agent.User{Name: "wizard", Role: "owner"}
	for _, u := range []agent.User{
		{Name: "sam", Role: "family"},
		{Name: "wizard", Role: "owner", Room: true},
		{Name: "gateway:hermes", Role: "owner"},
	} {
		if w.app.CanMachines(u) {
			t.Fatalf("%+v got the machine tools", u)
		}
		if _, err := w.app.Machines(ctx, u, "fleet", ""); err == nil {
			t.Fatalf("%+v read the fleet", u)
		}
		if _, err := w.app.MachineFix(ctx, u, "nas", "restart_service", "", "x"); err == nil {
			t.Fatalf("%+v offered a fix", u)
		}
	}
	out, err := w.app.Machines(ctx, owner, "fleet", "")
	if err != nil || !strings.Contains(out, "nas (unraid): up") {
		t.Fatal(out, err)
	}
	if _, err := w.app.Machines(ctx, owner, "fix", "nas"); err == nil {
		t.Fatal("a fix went through the read tool")
	}
	if _, err := w.app.MachineFix(ctx, owner, "nas", "rm_rf", "", "x"); err == nil || !strings.Contains(err.Error(), "isn't on nas's list") {
		t.Fatal("A.U.T.O's list didn't hold:", err)
	}
	out, err = w.app.MachineFix(ctx, owner, "nas", "restart_service", "", "plex is down")
	if err != nil || !strings.Contains(out, "Offered, not run") {
		t.Fatal(out, err)
	}
	if len(f.bys) != 0 {
		t.Fatal("the chat said Yes:", f.bys)
	}
}
