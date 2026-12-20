package config

import (
	"os"
	"strings"
	"testing"
)

func TestConfig_Errors(t *testing.T) {
	for _, tc := range []struct{ y, want string }{
		{"services: [{id: Bad Name, check: {http: x}}]", "id must be"},
		{"services: [{id: a, audience: everyone, fix_by: friends, check: {http: x}, actions: [rm_rf]}]", "isn't a T.I.T.A.N action"},
		{"services: [{id: a, check: {http: x}, actions: [restart_service]}]", "needs container"},
		{"services: [{id: a, check: {}}]", "exactly one check"},
		{"services: [{id: a, audience: family, fix_by: friends, check: {http: x}}]", "wider than audience"},
		{"surprise: 1", "field surprise not found"},
		{"services: [{id: a, check: {plex: {url: http://plex:32400}}}]", "a plex check needs url and token_env"},
		{"services: [{id: a, check: {hermes: {}}}]", "a hermes check needs url"},
		{"services: [{id: a, check: {http: x, homeassistant: {url: u, token_env: T}}}]", "exactly one check"},
	} {
		if _, err := Parse([]byte(tc.y)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v", tc.y, err)
		}
	}
}

func TestConfig_Allows(t *testing.T) {
	c, err := Parse([]byte(`
services:
  - {id: mc, audience: friends, container: mc, check: {container: true}, actions: [restart_service]}
  - {id: faith, audience: family, fix_by: owner, container: faith, check: {container: true}, actions: [restart_service]}
  - {id: mine, audience: family, person: sam, container: h, check: {container: true}, actions: [restart_service]}
`))
	if err != nil {
		t.Fatal(err)
	}
	mc, faith, mine := c.Find("mc"), c.Find("faith"), c.Find("mine")
	for _, tc := range []struct {
		s          *Service
		role, name string
		act        string
		want       bool
	}{
		{mc, Friend, "alex", ActRestart, true},
		{mc, Friend, "alex", ActStart, false}, // not listed
		{faith, Friend, "alex", ActCheck, false},
		{faith, Family, "kim", ActCheck, true},
		{faith, Family, "kim", ActRestart, false}, // fix_by owner
		{faith, Owner, "wizard", ActRestart, true},
		{mine, Family, "kim", ActCheck, false},
		{mine, Family, "sam", ActRestart, true},
		{mine, Owner, "wizard", ActRestart, true},
	} {
		if got := tc.s.Allows(tc.role, tc.name, tc.act); got != tc.want {
			t.Errorf("%s %s(%s) %s: got %v", tc.s.ID, tc.name, tc.role, tc.act, got)
		}
	}
}

func TestConfig_DependsOnAndInfo(t *testing.T) {
	for _, tc := range []struct{ y, want string }{
		{"services: [{id: a, check: {http: x}, depends_on: [nope]}]", "isn't a listed service"},
		{"services: [{id: a, check: {http: x}, depends_on: [b]}, {id: b, check: {http: x}, depends_on: [a]}]", "circle"},
		{"services: [{id: a, check: {http: x}, info: [{}]}]", "exactly one of"},
		{"services: [{id: a, check: {http: x}, info: [{json: {url: u}}]}]", "json needs"},
		{"services: [{id: a, check: {amp: true}}]", "needs amp:"},
		{"services: [{id: a, amp: E1, check: {amp: true}, actions: [recent_problems]}]", "needs container"},
	} {
		if _, err := Parse([]byte(tc.y)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v", tc.y, err)
		}
	}
	if _, err := Parse([]byte("services: [{id: g, amp: Enshrouded01, check: {amp: true}, actions: [start_service, restart_service]}]")); err != nil {
		t.Fatal(err)
	}
}

func TestConfig_RemoteHands(t *testing.T) {
	ok := "hands: {remotes: [{name: pc2, token_env: TITAN_HANDS_PC2_TOKEN}]}\nservices: [{id: llama, container: llama, host: pc2, check: {container: true}, actions: [restart_service]}]"
	c, err := Parse([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if c.Services[0].Host != "pc2" {
		t.Fatalf("host: %q", c.Services[0].Host)
	}
	for _, tc := range []struct{ y, want string }{
		{"services: [{id: a, container: a, host: pc2}]", "isn't in hands.remotes"},
		{"hands: {remotes: [{name: PC2, token_env: X}]}", "lower case"},
		{"hands: {remotes: [{name: pc2}]}", "needs token_env"},
		{"hands: {remotes: [{name: pc2, token_env: A}, {name: pc2, token_env: B}]}", "twice"},
	} {
		if _, err := Parse([]byte(tc.y)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.y, err)
		}
	}
}

func TestConfig_ExampleParses(t *testing.T) {
	b, err := os.ReadFile("../../titan.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(b); err != nil {
		t.Fatalf("titan.example.yaml: %v", err)
	}
}

func TestConfig_MediaDefaultsAndChecks(t *testing.T) {
	base := "argos: {url: http://a}\nmodels: {guard: g, agent: a}\nhands: {url: http://h}\npipeline:\n  tautulli: {url: http://t, key_env: T}\n  seerr: {url: http://s, key_env: S}\n"
	c, err := Parse([]byte(base + "media:\n  requests: {seerr_user: 7}\n"))
	if err != nil {
		t.Fatal(err)
	}
	m := c.Media
	if m.Audience != Family || m.Names != Owner || m.Tautulli.URL != "http://t" || m.Seerr.URL != "http://s" || m.Requests.Audience != Family || m.Requests.PerHour != 5 || m.Requests.ApproveAs != 1 {
		t.Fatalf("defaults: %+v %+v", m, m.Requests)
	}
	if c, err := Parse([]byte(base + "media:\n  requests: {seerr_user: 7, per_hour: off}\n")); err != nil || c.Media.Requests.PerHour != 0 {
		t.Fatalf("per_hour off: %v", err)
	}
	if c, err := Parse([]byte(base + "media:\n  requests: {seerr_user: 7, per_hour: 9}\n")); err != nil || c.Media.Requests.PerHour != 9 {
		t.Fatalf("per_hour 9: %v", err)
	}
	if c, err := Parse([]byte(base + "media: {names: off}\n")); err != nil || c.Media.Names != "off" {
		t.Fatalf("names off: %v", err)
	}
	for _, bad := range []string{
		"media:\n  requests: {}\n",
		"media: {audience: kids}\n",
		"media:\n  requests: {seerr_user: 7, per_hour: 500}\n",
		"media:\n  requests: {seerr_user: 7, approve_as: 7}\n",
	} {
		if _, err := Parse([]byte(base + bad)); err == nil {
			t.Fatalf("should refuse %q", bad)
		}
	}
	if _, err := Parse([]byte("argos: {url: http://a}\nmodels: {guard: g, agent: a}\nhands: {url: http://h}\nmedia:\n  requests: {seerr_user: 7}\n")); err == nil {
		t.Fatal("requests without seerr should be refused")
	}
}
