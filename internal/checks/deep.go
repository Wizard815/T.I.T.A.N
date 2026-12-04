package checks

import (
	"context"
	"os"

	"github.com/wizard815/titan/internal/config"
	"github.com/wizard815/titan/internal/svccheck"
)

// deepCheck runs a Checkmk-style check when the service has one. Tokens
// come from the env vars the config names and never leave titan.
func (r *Runner) deepCheck(ctx context.Context, c config.Check) (svccheck.Result, bool) {
	switch {
	case c.HomeAssistant != nil:
		h := c.HomeAssistant
		return svccheck.HomeAssistant{URL: h.URL, Token: os.Getenv(h.TokenEnv), Cameras: h.Cameras, Unavailable: h.Unavailable,
			CountUnknown: h.CountUnknown, Ignore: h.Ignore}.Check(ctx, r.HTTP), true
	case c.House != nil:
		h := c.House
		return svccheck.House{URL: h.URL, Token: os.Getenv(h.TokenEnv), CO2: h.CO2, PM25: h.PM25, Motion: h.Motion.D(), Now: r.Now}.Check(ctx, r.HTTP), true
	case c.Plex != nil:
		p := c.Plex
		return svccheck.Plex{URL: p.URL, Token: os.Getenv(p.TokenEnv), Streams: p.Streams, Transcodes: p.Transcodes, SkipLibraries: p.SkipLibraries}.Check(ctx, r.HTTP), true
	case c.Hermes != nil:
		h := c.Hermes
		key := ""
		if h.KeyEnv != "" {
			key = os.Getenv(h.KeyEnv)
		}
		return svccheck.Hermes{URL: h.URL, Key: key, Stale: h.Stale.D(), SkipJobs: h.SkipJobs, Now: r.Now}.Check(ctx, r.HTTP), true
	}
	return svccheck.Result{}, false
}

// Deep is the newest deep check answer for a service: state, lines and
// numbers. ok is false for services without one.
func (r *Runner) Deep(id string) (svccheck.Result, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.deep[id]
	return d, ok
}
