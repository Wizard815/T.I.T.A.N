// Package config reads titan.yaml: which services the board shows, who may
// see them, which fixes each one allows, and which Argos models to use.
package config

import (
	"fmt"
	"github.com/wizard815/titan/internal/svccheck"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Roles, lowest first. A role sees and fixes everything a lower one can.
const (
	Friend = "friend"
	Family = "family"
	Owner  = "owner"
)

var rank = map[string]int{Friend: 1, Family: 2, Owner: 3}

// ValidRole reports whether r is friend, family or owner.
func ValidRole(r string) bool { return rank[r] > 0 }

// AtLeast reports whether role has at least the rank of need.
func AtLeast(role, need string) bool { return rank[role] > 0 && rank[role] >= rank[need] }

// Actions a service can allow. These are the only things T.I.T.A.N can do.
const (
	ActCheck   = "check_now"       // re-run the check; changes nothing
	ActStart   = "start_service"   // start a stopped container
	ActRestart = "restart_service" // restart a container
	ActSync    = "run_sync"        // call a named sync job
	ActLogs    = "recent_problems" // last log lines, secrets stripped
)

// Changing actions go through titan-hands and need a Yes from the person.
var Changing = map[string]bool{ActStart: true, ActRestart: true, ActSync: true}

var knownAction = map[string]bool{ActCheck: true, ActStart: true, ActRestart: true, ActSync: true, ActLogs: true}

type Config struct {
	Argos    Argos     `yaml:"argos"`
	Models   Models    `yaml:"models"`
	Hands    Hands     `yaml:"hands"`
	Notify   Notify    `yaml:"notify"`
	FaithURL string    `yaml:"faith_url"`
	Kuma     Kuma      `yaml:"kuma"`
	Every    Duration  `yaml:"check_every"`
	KeepDays int       `yaml:"keep_days"`
	Limits   Limits    `yaml:"limits"`
	Services []Service `yaml:"services"`
	Pipeline *Pipeline `yaml:"pipeline"`
	Homelab  *Homelab  `yaml:"homelab"`
	// Media is the Plex page (from Tautulli) and the Requests page (asks
	// Seerr as one Seerr account). Optional.
	Media     *Media   `yaml:"media"`
	Network   *Network `yaml:"network"`
	Style     string   `yaml:"style"` // caveman (default) or plain
	Room      Room     `yaml:"room"`
	Discover  Discover `yaml:"discover"`
	SkillsDir string   `yaml:"skills_dir"` // your own playbooks (.md); same name replaces a built-in one
	// Heal lets T.I.T.A.N start or restart a service that went down by
	// itself, once an hour at most, then check whether that fixed it.
	// On unless set to false; a service can say heal: false too.
	Heal *bool `yaml:"heal"`
	// Overseer is where the helper looks up what happened lately
	// (house_history). Optional.
	Overseer *Overseer `yaml:"overseer"`
	// HealWait is how long a service must stay down before T.I.T.A.N looks
	// at it (asks the model, maybe fixes it). Restarts, updates and
	// recreates finish inside it, so they never reach the model. Default 3m.
	HealWait Duration `yaml:"heal_wait"`
	// DownOK lists services that may be down without it being a problem
	// (kept around just in case). Match by service id, name or container
	// name; found containers and Kuma monitors count too. Their card still
	// shows the state, but there's no alert, no fix and no model call.
	DownOK []string `yaml:"down_ok"`
	// ServerView is who sees the server panel (CPU, memory, disks, GPUs from
	// titan-hands): owner (default), family, friends, or off.
	ServerView string `yaml:"server_view"`
}

// IsDownOK says whether s is on the down_ok list.
func (c *Config) IsDownOK(s Service) bool {
	for _, x := range c.DownOK {
		x = strings.TrimSpace(x)
		if x != "" && (strings.EqualFold(x, s.ID) || strings.EqualFold(x, s.Name) || strings.EqualFold(x, s.Container)) {
			return true
		}
	}
	return false
}

// Heals says whether T.I.T.A.N may fix s by itself when it goes down.
// Found containers never qualify: they have no actions.
func (c *Config) Heals(s Service) bool {
	off := func(b *bool) bool { return b != nil && !*b }
	if off(c.Heal) || off(s.Heal) || s.Check.Found != "" {
		return false
	}
	for _, a := range s.Actions {
		if a == ActStart || a == ActRestart {
			return true
		}
	}
	return false
}

// Discover makes cards from what titan-hands sees in Docker, so a new app
// shows up without editing this file. Services listed under services:
// win (matched by container name).
type Discover struct {
	Docker   bool     `yaml:"docker"`   // list every container
	Audience string   `yaml:"audience"` // who sees found containers; default owner (a titan.audience label overrides)
	Host     string   `yaml:"host"`     // fills [IP] in Unraid's web UI links, e.g. 192.168.20.5
	Skip     []string `yaml:"skip"`     // container names to leave out
	Stopped  bool     `yaml:"stopped"`  // also show containers that are stopped (off by default)
}

// Room is the shared chat everyone signed in can talk in.
type Room struct {
	Off   bool     `yaml:"off"`   // turn the room off
	Words []string `yaml:"words"` // more words to mask, on top of the built-in list
}

// Pipeline is the media chain: Seerr -> Sonarr/Radarr -> SABnzbd -> Plex
// (through Tautulli). Read only. Any stage can be left out.
type Pipeline struct {
	Audience string  `yaml:"audience"` // who may ask about it; default family
	Seerr    *Source `yaml:"seerr"`
	Sonarr   *Source `yaml:"sonarr"`
	Radarr   *Source `yaml:"radarr"`
	Sabnzbd  *Source `yaml:"sabnzbd"`
	Tautulli *Source `yaml:"tautulli"`
}

// Homelab is what the owner's chat may read besides the board and A.U.T.O.
// Read only. Any part can be left out; key_env names the env var with a key.
type Homelab struct {
	HomeAssistant *Source `yaml:"home_assistant"` // a long-lived token
	Argos         *Source `yaml:"argos"`          // the Argos page's URL, not the model API
	Forgejo       *Source `yaml:"forgejo"`        // a read token
	Workshop      *Source `yaml:"workshop"`       // its read key
}

// Media is the Plex page and the Requests page (media.go in web). Both read
// through T.I.T.A.N, so no key reaches a browser. tautulli and seerr default
// to the pipeline's.
type Media struct {
	Audience string    `yaml:"audience"` // who sees the Plex page; default family
	Names    string    `yaml:"names"`    // who sees who is watching; default owner (others see "Someone")
	Tautulli *Source   `yaml:"tautulli"`
	Seerr    *Source   `yaml:"seerr"`
	Requests *Requests `yaml:"requests"`
}

// Requests lets people ask for films and shows through Seerr, as one Seerr
// account (the Family one) that has no auto-approve, so each ask waits for
// the owner in Seerr. Off unless seerr_user is set.
type Requests struct {
	Audience  string `yaml:"audience"`   // who may ask; default family
	SeerrUser int    `yaml:"seerr_user"` // the Seerr user id asks are made as
	// PerHourText is per_hour as written: asks per T.I.T.A.N account per
	// hour (default 5), or off for no limit. PerHour is it read; 0 = no limit.
	PerHourText string `yaml:"per_hour"`
	PerHour     int    `yaml:"-"`
	// Who besides owners may approve the Family account's asks is picked
	// by an owner on the Requests page (saved in T.I.T.A.N's settings), not
	// here. T.I.T.A.N answers in Seerr as ApproveAs.
	ApproveAs int `yaml:"approve_as"`
	// AutoApprove approves every ask right away (as ApproveAs), so nobody
	// has to say yes. The approvers list and buttons then don't show.
	AutoApprove bool `yaml:"auto_approve"` // the Seerr user that approves (needs Manage Requests); default 1, the Seerr admin
}

// Overseer is Wizard's data store. T.I.T.A.N only looks things up there,
// with a lookup token: Overseer first embeds what came in since its nightly
// run, then searches its house sources (container events, Unraid, the
// forge, T.I.T.A.N's own incidents). Never chats or Home Assistant.
type Overseer struct {
	URL      string `yaml:"url"`       // e.g. http://overseer:8099
	TokenEnv string `yaml:"token_env"` // env var with the lookup token; default TITAN_OVERSEER_TOKEN
	Audience string `yaml:"audience"`  // who may use it: owner (default), family or friends; never the room
	// CatchUp is how many seconds Overseer may spend embedding new data
	// before it searches (default 15, at most 60; -1: search only).
	CatchUp int `yaml:"catch_up_seconds"`
}

// Network is the owner's view of the home network (Omada). Pausing a
// device goes through titan-hands, which keeps the Omada login.
type Network struct {
	Enabled bool `yaml:"enabled"`
}

type Argos struct {
	URL       string   `yaml:"url"`         // OpenAI-compatible base, e.g. http://argos:8080/v1
	APIKeyEnv string   `yaml:"api_key_env"` // env var holding a key, if Argos wants one
	Timeout   Duration `yaml:"timeout"`
}

// Models are names Argos serves. Point them at local or cloud models in
// Argos (profiles or selectors), not here.
type Models struct {
	Guard    string  `yaml:"guard"`
	Agent    string  `yaml:"agent"`
	Fallback string  `yaml:"fallback"`
	Ranker   *Ranker `yaml:"ranker"` // a decisions model that screens first (optional)
}

// Ranker is a decisions model such as baseten/joey-1 on OpenRouter. It
// isn't a chat model, so it has its own address.
type Ranker struct {
	URL    string `yaml:"url"`     // default https://openrouter.ai/api/alpha/decisions
	Model  string `yaml:"model"`   // e.g. baseten/joey-1
	KeyEnv string `yaml:"key_env"` // env var with the key, e.g. OPENROUTER_API_KEY
}

type Hands struct {
	URL      string `yaml:"url"`
	TokenEnv string `yaml:"token_env"`
	// Remotes are titan-hands on other PCs. They dial home to titan, so the
	// other PC opens no port. A service on one says host: <name>.
	Remotes []RemoteHands `yaml:"remotes"`
}

// RemoteHands is a titan-hands on another PC.
type RemoteHands struct {
	Name     string `yaml:"name"`      // e.g. pc2; services name it in host:
	TokenEnv string `yaml:"token_env"` // env var with its own token, the same on that PC
}

type Notify struct {
	NtfyURL string `yaml:"ntfy_url"` // optional: POST a line here for the owner
	Hook    *Hook  `yaml:"hook"`     // optional: POST JSON here (Hermes) when T.I.T.A.N needs the owner, fixed something, or something came back
	Hooks   []Hook `yaml:"hooks"`    // optional: more hooks, each signed with its own secret (e.g. Radio Tower next to Hermes)
}

// AllHooks is hook plus hooks, skipping empty ones.
func (n Notify) AllHooks() []Hook {
	var out []Hook
	if n.Hook != nil && n.Hook.URL != "" {
		out = append(out, *n.Hook)
	}
	for _, h := range n.Hooks {
		if h.URL != "" {
			out = append(out, h)
		}
	}
	return out
}

// Hook is another system T.I.T.A.N tells about incidents, such as Hermes.
type Hook struct {
	URL       string `yaml:"url"`        // e.g. http://hermes:8644/webhooks/titan
	SecretEnv string `yaml:"secret_env"` // env var with the HMAC secret (Hermes' generic V2 signature)
	TokenEnv  string `yaml:"token_env"`  // env var with a bearer token instead (optional)
}

// Kuma is an outside uptime app T.I.T.A.N can read: Uptime Kuma (a
// published status page) or Gatus. T.I.T.A.N's own checks work without one.
type Kuma struct {
	Kind      string `yaml:"kind"` // kuma (default) or gatus
	URL       string `yaml:"url"`
	Slug      string `yaml:"slug"`
	ImportAll bool   `yaml:"import_all"` // show monitors not listed under services
	Audience  string `yaml:"audience"`   // who sees imported monitors
}

// Limits apply to changing actions, per service and action.
type Limits struct {
	PerHour int      `yaml:"per_hour"` // default 3
	Confirm Duration `yaml:"confirm_within"`
}

type Service struct {
	ID        string   `yaml:"id"`
	Name      string   `yaml:"name"`
	Group     string   `yaml:"group"`
	About     string   `yaml:"about"`
	Audience  string   `yaml:"audience"` // friends | family | owner: who sees it
	Person    string   `yaml:"person"`   // personal: only this account (and the owner) sees it
	FixBy     string   `yaml:"fix_by"`   // who may ask for fixes; default = audience
	Container string   `yaml:"container"`
	Host      string   `yaml:"host"`       // the PC it runs on: a hands.remotes name; empty = the main titan-hands
	AMP       string   `yaml:"amp"`        // an AMP instance name (game servers); start/restart go through AMP, not Docker
	Sync      string   `yaml:"sync"`       // sync job name known to titan-hands
	DependsOn []string `yaml:"depends_on"` // service ids; when one is down, this card says so
	Info      []Info   `yaml:"info"`       // extra facts shown on the card
	Actions   []string `yaml:"actions"`
	Link      string   `yaml:"link"` // an "Open" button on the card (owner only)
	Join      string   `yaml:"join"` // how to get in, for everyone who sees it (game address, "password is in Discord")
	Check     Check    `yaml:"check"`
	Heal      *bool    `yaml:"heal"` // false: never fix this one by itself (default: the top-level heal)
}

type Check struct {
	HTTP      string     `yaml:"http"`      // GET; 2xx/3xx is up
	Container bool       `yaml:"container"` // the container is running
	Kuma      string     `yaml:"kuma"`      // a monitor name in the uptime app (Uptime Kuma or Gatus)
	TCP       string     `yaml:"tcp"`       // host:port answers (game servers, databases)
	Freshness *Freshness `yaml:"freshness"` // a "last ran" time must be recent
	AMP       bool       `yaml:"amp"`       // the AMP instance's game is running
	Pipeline  bool       `yaml:"pipeline"`  // the media pipeline isn't stuck
	Found     string     `yaml:"-"`         // set for discovered containers: read from the inventory

	// Deep checks (Checkmk style): ask the app's own API how it's doing.
	// They can answer "needs a look" (WARN) as well as up and down.
	HomeAssistant *HACheck     `yaml:"homeassistant"` // entities, cameras, updates
	House         *HouseCheck  `yaml:"house"`         // lights, air quality, motion
	Plex          *PlexCheck   `yaml:"plex"`          // streams, converting, libraries
	Hermes        *HermesCheck `yaml:"hermes"`        // gateway, chat platforms, scheduled jobs
}

// HACheck asks Home Assistant (a long-lived token) how it is doing.
type HACheck struct {
	URL          string          `yaml:"url"`
	TokenEnv     string          `yaml:"token_env"`
	Cameras      *svccheck.Limit `yaml:"cameras"`     // unavailable cameras; default warn: 1
	Unavailable  *svccheck.Limit `yaml:"unavailable"` // unavailable entities; default off
	CountUnknown bool            `yaml:"count_unknown"`
	Ignore       []string        `yaml:"ignore"` // entity ids or domains
}

// HouseCheck reads lights, air and motion from Home Assistant.
type HouseCheck struct {
	URL      string          `yaml:"url"`
	TokenEnv string          `yaml:"token_env"`
	CO2      *svccheck.Limit `yaml:"co2"`    // ppm; default warn 1000, crit 2000
	PM25     *svccheck.Limit `yaml:"pm25"`   // µg/m³; default warn 35, crit 55
	Motion   Duration        `yaml:"motion"` // window; default 1h
}

// PlexCheck asks Plex (an X-Plex-Token) how it is doing.
type PlexCheck struct {
	URL           string          `yaml:"url"`
	TokenEnv      string          `yaml:"token_env"`
	Streams       *svccheck.Limit `yaml:"streams"`    // default off
	Transcodes    *svccheck.Limit `yaml:"transcodes"` // default off
	SkipLibraries bool            `yaml:"skip_libraries"`
}

// HermesCheck asks a Hermes Agent's API server how it is doing. Without
// key_env it only sees that it answers.
type HermesCheck struct {
	URL      string   `yaml:"url"`
	KeyEnv   string   `yaml:"key_env"`
	Stale    Duration `yaml:"stale"` // default 10m
	SkipJobs bool     `yaml:"skip_jobs"`
}

// Info is one extra fact on a card. Give exactly one kind. Keys are read
// from env vars named by key_env and never leave titan.
type Info struct {
	Tautulli *Source   `yaml:"tautulli"` // streams now (and how many transcode)
	Seerr    *Source   `yaml:"seerr"`    // requests waiting and in progress
	Arr      *Source   `yaml:"arr"`      // Sonarr/Radarr/Readarr download queue
	Argos    *Source   `yaml:"argos"`    // which models are loaded
	JSON     *JSONFact `yaml:"json"`     // any value from a JSON URL
}

type Source struct {
	URL    string `yaml:"url"`
	KeyEnv string `yaml:"key_env"`
	Label  string `yaml:"label"`
}

type JSONFact struct {
	URL       string `yaml:"url"`
	Field     string `yaml:"field"` // dot path
	Label     string `yaml:"label"`
	Suffix    string `yaml:"suffix"`
	HeaderEnv string `yaml:"header_env"` // "Name: value" in this env var, e.g. an API key header
}

// Freshness reads a JSON time from URL (Field is a dot path, e.g.
// "sync.last"), as RFC 3339 or Unix seconds, and is up while it is newer
// than MaxAge.
type Freshness struct {
	URL    string   `yaml:"url"`
	Field  string   `yaml:"field"`
	MaxAge Duration `yaml:"max_age"`
}

// Duration reads "90s", "6h" or "2d".
type Duration time.Duration

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseDuration(n.Value)
	*d = Duration(v)
	return err
}

func (d Duration) D() time.Duration { return time.Duration(d) }

func ptrField[T any](p *T, f func(*T) string) string {
	if p == nil {
		return ""
	}
	return f(p)
}

func ParseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if strings.HasSuffix(s, "d") {
		var n float64
		if _, err := fmt.Sscanf(s, "%gd", &n); err != nil {
			return 0, fmt.Errorf("%q isn't a duration (try 90s, 6h or 2d)", s)
		}
		return time.Duration(n * float64(24*time.Hour)), nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("%q isn't a duration (try 90s, 6h or 2d)", s)
	}
	return v, nil
}

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,40}$`)

// audience words people write, mapped to roles.
// AudienceRole turns "friends", "family" or "owner" into a role.
func AudienceRole(a string) (string, bool) { return audienceRole(a) }

func audienceRole(a string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(a)) {
	case "friends", "friend", "everyone":
		return Friend, true
	case "family":
		return Family, true
	case "owner", "wizard", "":
		return Owner, true
	}
	return "", false
}

// Load reads and checks a config file.
func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("can't read the config at %s: %w (copy titan.example.yaml there)", path, err)
	}
	return Parse(b)
}

// Parse checks and fills defaults. Every problem names the service.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("titan.yaml: %w", err)
	}
	if c.Every == 0 {
		c.Every = Duration(time.Minute)
	}
	if c.KeepDays == 0 {
		c.KeepDays = 90
	}
	if c.Limits.PerHour == 0 {
		c.Limits.PerHour = 3
	}
	if c.Limits.Confirm == 0 {
		c.Limits.Confirm = Duration(10 * time.Minute)
	}
	if c.Argos.Timeout == 0 {
		c.Argos.Timeout = Duration(90 * time.Second)
	}
	if c.Models.Guard == "" {
		c.Models.Guard = "titan-guard"
	}
	if c.Models.Agent == "" {
		c.Models.Agent = "titan-agent"
	}
	if c.Hands.TokenEnv == "" {
		c.Hands.TokenEnv = "TITAN_HANDS_TOKEN"
	}
	remotes := map[string]bool{}
	for i, r := range c.Hands.Remotes {
		if !hostName.MatchString(r.Name) {
			return nil, fmt.Errorf("hands.remotes[%d]: name %q must be lower case letters, digits, - or _", i, r.Name)
		}
		if remotes[r.Name] {
			return nil, fmt.Errorf("hands.remotes: %s is listed twice", r.Name)
		}
		if r.TokenEnv == "" {
			return nil, fmt.Errorf("hands.remotes %s needs token_env (the env var with its token)", r.Name)
		}
		remotes[r.Name] = true
	}
	for _, s := range c.Services {
		if s.Host != "" && !remotes[s.Host] {
			return nil, fmt.Errorf("service %s: host %q isn't in hands.remotes", s.ID, s.Host)
		}
	}
	switch c.Kuma.Kind {
	case "":
		c.Kuma.Kind = "kuma"
	case "kuma", "gatus":
	default:
		return nil, fmt.Errorf("kuma.kind must be kuma or gatus, got %q", c.Kuma.Kind)
	}
	if r, ok := audienceRole(c.Discover.Audience); ok {
		c.Discover.Audience = r
	} else {
		return nil, fmt.Errorf("discover.audience must be friends, family or owner, got %q", c.Discover.Audience)
	}
	if v := c.ServerView; v != "" && v != "off" {
		if _, ok := audienceRole(v); !ok {
			return nil, fmt.Errorf("server_view must be owner, family, friends or off, got %q", v)
		}
	}
	if c.Kuma.Kind == "kuma" && c.Kuma.URL != "" && c.Kuma.Slug == "" {
		return nil, fmt.Errorf("kuma.slug is needed: the name of a published Uptime Kuma status page")
	}
	if c.Kuma.Audience != "" {
		r, ok := audienceRole(c.Kuma.Audience)
		if !ok {
			return nil, fmt.Errorf("kuma.audience must be friends, family or owner, got %q", c.Kuma.Audience)
		}
		c.Kuma.Audience = r
	} else {
		c.Kuma.Audience = Owner
	}
	switch c.Style {
	case "", "caveman", "plain":
	default:
		return nil, fmt.Errorf("style must be caveman or plain, got %q", c.Style)
	}
	if o := c.Overseer; o != nil {
		if o.URL == "" {
			return nil, fmt.Errorf("overseer.url is needed, e.g. http://overseer:8099")
		}
		if o.TokenEnv == "" {
			o.TokenEnv = "TITAN_OVERSEER_TOKEN"
		}
		r, ok := audienceRole(o.Audience)
		if !ok {
			return nil, fmt.Errorf("overseer.audience must be friends, family or owner, got %q", o.Audience)
		}
		o.Audience = r
		switch {
		case o.CatchUp == 0:
			o.CatchUp = 15
		case o.CatchUp < -1 || o.CatchUp > 60:
			return nil, fmt.Errorf("overseer.catch_up_seconds is 1 to 60, or -1 to search without catching up; got %d", o.CatchUp)
		}
	}
	if p := c.Pipeline; p != nil {
		if p.Audience == "" {
			p.Audience = Family
		} else if r, ok := audienceRole(p.Audience); ok {
			p.Audience = r
		} else {
			return nil, fmt.Errorf("pipeline.audience must be friends, family or owner, got %q", p.Audience)
		}
		for name, src := range map[string]*Source{"seerr": p.Seerr, "sonarr": p.Sonarr, "radarr": p.Radarr, "sabnzbd": p.Sabnzbd, "tautulli": p.Tautulli} {
			if src != nil && src.URL == "" {
				return nil, fmt.Errorf("pipeline.%s needs a url", name)
			}
		}
	}
	if h := c.Homelab; h != nil {
		for name, src := range map[string]*Source{"home_assistant": h.HomeAssistant, "argos": h.Argos, "forgejo": h.Forgejo, "workshop": h.Workshop} {
			if src != nil && src.URL == "" {
				return nil, fmt.Errorf("homelab.%s needs a url", name)
			}
		}
	}
	if m := c.Media; m != nil {
		if err := m.check(c.Pipeline); err != nil {
			return nil, err
		}
	}
	seen := map[string]bool{}
	for i := range c.Services {
		s := &c.Services[i]
		if !idPattern.MatchString(s.ID) {
			return nil, fmt.Errorf("services[%d]: id must be lowercase letters, digits, - or _ (like minecraft), got %q", i, s.ID)
		}
		if seen[s.ID] {
			return nil, fmt.Errorf("service %s is listed twice", s.ID)
		}
		seen[s.ID] = true
		if s.Name == "" {
			s.Name = s.ID
		}
		if s.Group == "" {
			s.Group = "Services"
		}
		r, ok := audienceRole(s.Audience)
		if !ok {
			return nil, fmt.Errorf("service %s: audience must be friends, family or owner, got %q", s.ID, s.Audience)
		}
		s.Audience = r
		if s.FixBy == "" {
			s.FixBy = s.Audience
		} else if r, ok = audienceRole(s.FixBy); !ok {
			return nil, fmt.Errorf("service %s: fix_by must be friends, family or owner, got %q", s.ID, s.FixBy)
		} else {
			s.FixBy = r
		}
		if rank[s.FixBy] < rank[s.Audience] {
			return nil, fmt.Errorf("service %s: fix_by can't be wider than audience (people can't fix what they can't see)", s.ID)
		}
		s.Person = strings.ToLower(strings.TrimSpace(s.Person))
		n := 0
		if s.Check.HTTP != "" {
			n++
		}
		if s.Check.Container {
			n++
		}
		if s.Check.Kuma != "" {
			n++
		}
		if s.Check.TCP != "" {
			n++
		}
		if s.Check.AMP {
			n++
			if s.AMP == "" {
				return nil, fmt.Errorf("service %s: an amp check needs amp: <instance name>", s.ID)
			}
		}
		if s.Check.Pipeline {
			n++
			if c.Pipeline == nil {
				return nil, fmt.Errorf("service %s: a pipeline check needs a pipeline: section", s.ID)
			}
		}
		if s.Check.Freshness != nil {
			n++
			f := s.Check.Freshness
			if f.URL == "" || f.Field == "" || f.MaxAge == 0 {
				return nil, fmt.Errorf("service %s: freshness needs url, field and max_age", s.ID)
			}
		}
		deep := []struct {
			on       bool
			name     string
			url, env string
		}{
			{s.Check.HomeAssistant != nil, "homeassistant", ptrField(s.Check.HomeAssistant, func(x *HACheck) string { return x.URL }), ptrField(s.Check.HomeAssistant, func(x *HACheck) string { return x.TokenEnv })},
			{s.Check.House != nil, "house", ptrField(s.Check.House, func(x *HouseCheck) string { return x.URL }), ptrField(s.Check.House, func(x *HouseCheck) string { return x.TokenEnv })},
			{s.Check.Plex != nil, "plex", ptrField(s.Check.Plex, func(x *PlexCheck) string { return x.URL }), ptrField(s.Check.Plex, func(x *PlexCheck) string { return x.TokenEnv })},
			{s.Check.Hermes != nil, "hermes", ptrField(s.Check.Hermes, func(x *HermesCheck) string { return x.URL }), "-"},
		}
		for _, d := range deep {
			if !d.on {
				continue
			}
			n++
			if d.url == "" || d.env == "" {
				return nil, fmt.Errorf("service %s: a %s check needs url and token_env", s.ID, d.name)
			}
		}
		if n != 1 {
			return nil, fmt.Errorf("service %s: give exactly one check (http, tcp, container, kuma, freshness, amp, pipeline, homeassistant, house, plex or hermes)", s.ID)
		}
		if s.Check.Container && s.Container == "" {
			return nil, fmt.Errorf("service %s: a container check needs container: <name>", s.ID)
		}
		for _, a := range s.Actions {
			if !knownAction[a] {
				return nil, fmt.Errorf("service %s: %q isn't a T.I.T.A.N action (use check_now, start_service, restart_service, run_sync, recent_problems)", s.ID, a)
			}
			if (a == ActStart || a == ActRestart) && s.Container == "" && s.AMP == "" {
				return nil, fmt.Errorf("service %s: %s needs container: <name> or amp: <instance>", s.ID, a)
			}
			if a == ActLogs && s.Container == "" {
				return nil, fmt.Errorf("service %s: %s needs container: <name>", s.ID, a)
			}
			if a == ActSync && s.Sync == "" {
				return nil, fmt.Errorf("service %s: run_sync needs sync: <job name>", s.ID)
			}
		}
		for i, in := range s.Info {
			k := 0
			for _, src := range []*Source{in.Tautulli, in.Seerr, in.Arr, in.Argos} {
				if src != nil {
					k++
					if src.URL == "" {
						return nil, fmt.Errorf("service %s: info[%d] needs a url", s.ID, i)
					}
				}
			}
			if in.JSON != nil {
				k++
				if in.JSON.URL == "" || in.JSON.Field == "" || in.JSON.Label == "" {
					return nil, fmt.Errorf("service %s: info[%d] json needs url, field and label", s.ID, i)
				}
			}
			if k != 1 {
				return nil, fmt.Errorf("service %s: info[%d] needs exactly one of tautulli, seerr, arr, argos or json", s.ID, i)
			}
		}
	}
	for _, s := range c.Services {
		for _, d := range s.DependsOn {
			if c.Find(d) == nil {
				return nil, fmt.Errorf("service %s: depends_on %q isn't a listed service", s.ID, d)
			}
		}
		if c.cycle(s.ID, map[string]bool{}) {
			return nil, fmt.Errorf("service %s: depends_on goes round in a circle", s.ID)
		}
	}
	return &c, nil
}

func (c *Config) cycle(id string, path map[string]bool) bool {
	if path[id] {
		return true
	}
	path[id] = true
	defer delete(path, id)
	for _, d := range c.Find(id).DependsOn {
		if c.cycle(d, path) {
			return true
		}
	}
	return false
}

// Find returns the service with this id.
func (c *Config) Find(id string) *Service {
	for i := range c.Services {
		if c.Services[i].ID == id {
			return &c.Services[i]
		}
	}
	return nil
}

// Visible reports whether an account (role, name) may see s.
func (s *Service) Visible(role, name string) bool {
	if role == Owner {
		return true
	}
	if s.Person != "" {
		return s.Person == name
	}
	return AtLeast(role, s.Audience)
}

// Allows reports whether an account may ask for action a on s.
func (s *Service) Allows(role, name, a string) bool {
	if !s.Visible(role, name) {
		return false
	}
	has := a == ActCheck // everyone who sees a service may re-check it
	for _, x := range s.Actions {
		if x == a {
			has = true
		}
	}
	if !has {
		return false
	}
	if a == ActCheck {
		return true
	}
	if s.Person != "" && s.Person == name {
		return true // your own things are yours to fix
	}
	return AtLeast(role, s.FixBy)
}

// hostName is a remote titan-hands' name.
var hostName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func (m *Media) check(p *Pipeline) error {
	role := func(field, v, def string) (string, error) {
		if strings.TrimSpace(v) == "" {
			return def, nil
		}
		if strings.EqualFold(strings.TrimSpace(v), "off") && field == "media.names" {
			return "off", nil
		}
		r, ok := audienceRole(v)
		if !ok {
			return "", fmt.Errorf("%s must be friends, family or owner, got %q", field, v)
		}
		return r, nil
	}
	var err error
	if m.Audience, err = role("media.audience", m.Audience, Family); err != nil {
		return err
	}
	if m.Names, err = role("media.names", m.Names, Owner); err != nil {
		return err
	}
	if m.Tautulli == nil && p != nil {
		m.Tautulli = p.Tautulli
	}
	if m.Seerr == nil && p != nil {
		m.Seerr = p.Seerr
	}
	for name, src := range map[string]*Source{"tautulli": m.Tautulli, "seerr": m.Seerr} {
		if src != nil && src.URL == "" {
			return fmt.Errorf("media.%s needs a url", name)
		}
	}
	if r := m.Requests; r != nil {
		if r.Audience, err = role("media.requests.audience", r.Audience, Family); err != nil {
			return err
		}
		if r.SeerrUser < 1 {
			return fmt.Errorf("media.requests.seerr_user must be the Seerr user id to ask as (Seerr: Users, the Family account's number), got %d", r.SeerrUser)
		}
		if m.Seerr == nil {
			return fmt.Errorf("media.requests needs media.seerr (or pipeline.seerr)")
		}
		switch t := strings.ToLower(strings.TrimSpace(r.PerHourText)); t {
		case "":
			r.PerHour = 5
		case "off", "none", "no limit", "unlimited":
			r.PerHour = 0
		default:
			n, err := strconv.Atoi(t)
			if err != nil || n < 1 || n > 100 {
				return fmt.Errorf("media.requests.per_hour is 1 to 100, or off for no limit; got %q", r.PerHourText)
			}
			r.PerHour = n
		}
		if r.ApproveAs == 0 {
			r.ApproveAs = 1
		}
		if r.ApproveAs < 1 || r.ApproveAs == r.SeerrUser {
			return fmt.Errorf("media.requests.approve_as must be a Seerr user with Manage Requests, not the account the asks come from (%d)", r.SeerrUser)
		}
	}
	return nil
}
