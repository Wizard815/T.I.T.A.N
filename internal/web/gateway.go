package web

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/titan/internal/agent"
	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/gateway"
)

// T.I.T.A.N's side of the run gateway (docs/gateway.md). A caller acts as
// its own user, "gateway:<caller>", with the role from
// TITAN_GATEWAY_ROLE_<CALLER> (friend when unset) and the room's limits:
// no personal services, ever. Fixes are proposals like the helper's: they
// run after the Yes, checked against the role again, with the same hourly
// limits. The Yes comes from the caller's own person, so only a key with
// the approve scope is offered the fix op at all.

// GatewayBackend is T.I.T.A.N's gateway backend.
type GatewayBackend struct {
	A     *App
	Roles map[string]string // caller -> friend, family or owner

	mu      sync.Mutex
	answers map[string]chan answer // run id -> its Yes or No
}

type answer struct {
	yes bool
	by  string
}

func (b *GatewayBackend) user(c gateway.Caller) agent.User {
	role := b.Roles[c.Name]
	if role != config.Family && role != config.Owner {
		role = config.Friend
	}
	return agent.User{Name: "gateway:" + c.Name, Role: role, Room: true}
}

var argService = gateway.Arg{Name: "service", Title: "service id, as on the board", Required: true}

func (b *GatewayBackend) Ops(c gateway.Caller) []gateway.Op {
	ops := []gateway.Op{
		{Name: "board", Title: "Every service this caller may see: up or down, why, uptime, allowed fixes"},
		{Name: "problems", Title: "A service's recent log problems (where its role allows)", Args: []gateway.Arg{argService}},
		{Name: "check", Title: "Check a service again now", Args: []gateway.Arg{argService}},
	}
	if c.Can(gateway.ScopeApprove) {
		ops = append(ops, gateway.Op{Name: "fix", Title: "Start, restart or sync a service; waits for the caller's Yes", Changes: true,
			Args: []gateway.Arg{argService, {Name: "action", Title: "start, restart or sync, if listed on that service", Required: true}}})
	}
	return ops
}

// byName finds the one service this caller may see whose name is name (any case).
func (b *GatewayBackend) byName(name string, u agent.User) (config.Service, bool) {
	var hit []config.Service
	for _, s := range b.A.Runner.Services() {
		if strings.EqualFold(s.Name, strings.TrimSpace(name)) && b.A.sees(s, u) {
			hit = append(hit, s)
		}
	}
	if len(hit) != 1 {
		return config.Service{}, false
	}
	return hit[0], true
}

func (b *GatewayBackend) Check(ctx context.Context, c gateway.Caller, req gateway.Request) error {
	id := req.Args["service"]
	if id == "" {
		return nil
	}
	u := b.user(c)
	s, ok := b.A.find(id)
	if !ok { // callers know a service by its name on the board ("Plex"), not only its id
		s, ok = b.byName(id, u)
		if ok {
			req.Args["service"] = s.ID
		}
	}
	if !ok || !b.A.sees(s, u) {
		return gateway.BadArgs("no service %s that %s may see", id, c.Name)
	}
	act := ""
	switch req.Op {
	case "problems":
		act = config.ActLogs
	case "check":
		act = config.ActCheck
	case "fix":
		act = req.Args["action"]
		if !config.Changing[act] {
			return gateway.NotAllowed("%s isn't a fix; fixes are start, restart and sync", act)
		}
	}
	if act != "" && !b.A.allows(s, u, act) {
		return gateway.NotAllowed("%s isn't allowed on %s for a %s", act, s.Name, u.Role)
	}
	return nil
}

func (b *GatewayBackend) Do(ctx context.Context, c gateway.Caller, r *gateway.Run) (string, error) {
	u := b.user(c)
	switch r.Op {
	case "board":
		return b.A.Status(ctx, u)
	case "problems":
		return b.A.Problems(ctx, u, r.Args["service"])
	case "check":
		s, _ := b.A.find(r.Args["service"])
		return b.A.run(ctx, s, config.ActCheck)
	case "fix":
		return b.fix(ctx, c, u, r)
	}
	return "", gateway.NotAllowed("no op %s", r.Op)
}

func (b *GatewayBackend) fix(ctx context.Context, c gateway.Caller, u agent.User, r *gateway.Run) (string, error) {
	p, err := b.A.Propose(ctx, u, r.Args["service"], r.Args["action"])
	if err != nil {
		return "", gateway.NotAllowed("%s", err.Error())
	}
	ch := make(chan answer, 1)
	b.mu.Lock()
	if b.answers == nil {
		b.answers = map[string]chan answer{}
	}
	b.answers[r.ID] = ch
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.answers, r.ID)
		b.mu.Unlock()
	}()
	r.Wait(gateway.Approval{ID: p.ID, Text: p.Label + "?"})
	limit := b.A.Cfg.Limits.Confirm.D()
	var ans answer
	select {
	case ans = <-ch:
	case <-time.After(limit):
		b.A.Decide(context.Background(), u, p.ID, false, "gateway:"+c.Name)
		return "", gateway.Refused("nobody answered within %s", limit)
	case <-ctx.Done():
		b.A.Decide(context.Background(), u, p.ID, false, "gateway:"+c.Name)
		return "", ctx.Err()
	}
	if !ans.yes {
		b.A.Decide(ctx, u, p.ID, false, "gateway:"+c.Name)
		return "", gateway.Refused("%s said No", ans.by)
	}
	r.Resume(true, ans.by)
	msg, err := b.A.Decide(ctx, u, p.ID, true, "gateway:"+c.Name)
	if err != nil {
		return "", err
	}
	return msg, nil
}

// Approve hands the caller's Yes or No to the waiting fix. The fix itself
// runs in Do, through Decide, which checks the role again.
func (b *GatewayBackend) Approve(ctx context.Context, c gateway.Caller, r *gateway.Run, yes bool, by string) error {
	b.mu.Lock()
	ch := b.answers[r.ID]
	b.mu.Unlock()
	if ch == nil {
		return gateway.BadArgs("that run isn't waiting for a Yes")
	}
	select {
	case ch <- answer{yes, by}:
		return nil
	default:
		return gateway.BadArgs("that run already has its answer")
	}
}

// GatewayRoles reads TITAN_GATEWAY_ROLE_<CALLER> for every key.
func GatewayRoles(keys []gateway.Key, getenv func(string) string) (map[string]string, error) {
	roles := map[string]string{}
	for _, k := range keys {
		v := strings.ToLower(strings.TrimSpace(getenv("TITAN_GATEWAY_ROLE_" + strings.ToUpper(k.Caller))))
		switch v {
		case "":
			v = config.Friend
		case config.Friend, config.Family, config.Owner:
		default:
			return nil, fmt.Errorf("TITAN_GATEWAY_ROLE_%s: %q isn't friend, family or owner", strings.ToUpper(k.Caller), v)
		}
		roles[k.Caller] = v
	}
	return roles, nil
}
