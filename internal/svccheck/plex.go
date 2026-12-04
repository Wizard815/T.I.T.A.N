package svccheck

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Plex asks Plex Media Server's own API (an X-Plex-Token) for its version,
// how many streams are playing, how many are being converted (transcoded,
// the hard work) and how big each library is. Who is watching what is left
// out on purpose: the board is shared.
type Plex struct {
	URL   string // e.g. http://plex:32400
	Token string
	// Streams and Transcodes: how many turn it WARN or CRIT. Default off.
	Streams    *Limit
	Transcodes *Limit
	// Libraries: also count each library's items (one call each). Default on.
	SkipLibraries bool
}

func (o Plex) get(ctx context.Context, c *http.Client, path string, v any) error {
	return getJSON(ctx, c, trimURL(o.URL)+path, map[string]string{"X-Plex-Token": o.Token}, v)
}

func (o Plex) Check(ctx context.Context, c *http.Client) Result {
	r := Result{Check: "plex"}
	if o.URL == "" || o.Token == "" {
		r.State, r.Summary = Unknown, "No Plex address or token set"
		return r
	}
	var id struct {
		MediaContainer struct {
			Version string `json:"version"`
		}
	}
	if err := o.get(ctx, c, "/identity", &id); err != nil {
		r.State, r.Summary = Crit, "Plex isn't answering: "+short(err)
		return r
	}
	var sess struct {
		MediaContainer struct {
			Metadata []struct {
				TranscodeSession *struct {
					VideoDecision string `json:"videoDecision"`
				} `json:"TranscodeSession"`
				Player struct {
					State string `json:"state"`
				} `json:"Player"`
			} `json:"Metadata"`
		}
	}
	if err := o.get(ctx, c, "/status/sessions", &sess); err != nil {
		r.State = Crit
		if s := statusOf(err); s == 401 || s == 403 {
			r.Summary = fmt.Sprintf("Plex %s is up but turned the token down. Get a new X-Plex-Token", id.MediaContainer.Version)
		} else {
			r.Summary = "Plex didn't list what's playing: " + short(err)
		}
		return r
	}
	streams, trans := 0, 0
	for _, m := range sess.MediaContainer.Metadata {
		streams++
		if m.TranscodeSession != nil && m.TranscodeSession.VideoDecision != "directplay" && m.TranscodeSession.VideoDecision != "copy" {
			trans++
		}
	}
	sl, tl := pick(o.Streams, Limit{}), pick(o.Transcodes, Limit{})
	r.raise(sl.Of(float64(streams)))
	r.raise(tl.Of(float64(trans)))
	r.metric("streams", float64(streams), sl)
	r.metric("transcoding", float64(trans), tl)

	sum := fmt.Sprintf("Plex %s: ", id.MediaContainer.Version)
	switch {
	case streams == 0:
		sum += "nothing playing"
	case trans > 0:
		sum += fmt.Sprintf("%d %s playing, %d converting", streams, plural(streams, "stream", "streams"), trans)
	default:
		sum += fmt.Sprintf("%d %s playing", streams, plural(streams, "stream", "streams"))
	}
	r.Summary = sum

	if !o.SkipLibraries {
		var secs struct {
			MediaContainer struct {
				Directory []struct {
					Key   string `json:"key"`
					Title string `json:"title"`
				} `json:"Directory"`
			}
		}
		if err := o.get(ctx, c, "/library/sections", &secs); err != nil {
			r.Lines = append(r.Lines, "Libraries didn't load: "+short(err))
			r.raise(Warn)
			return r
		}
		var parts, failed []string
		for _, d := range secs.MediaContainer.Directory {
			var c2 struct {
				MediaContainer struct {
					Size      int `json:"size"`
					TotalSize int `json:"totalSize"`
				}
			}
			err := o.get(ctx, c, "/library/sections/"+url.PathEscape(d.Key)+"/all?X-Plex-Container-Start=0&X-Plex-Container-Size=0", &c2)
			if err != nil {
				failed = append(failed, d.Title)
				continue
			}
			n := c2.MediaContainer.TotalSize
			if n == 0 {
				n = c2.MediaContainer.Size
			}
			parts = append(parts, fmt.Sprintf("%s %d", d.Title, n))
			r.metric("library_"+slug(d.Title), float64(n))
		}
		if len(parts) > 0 {
			r.Lines = append(r.Lines, "Libraries: "+strings.Join(parts, ", "))
		}
		if len(failed) > 0 {
			r.Lines = append(r.Lines, "Couldn't count: "+strings.Join(failed, ", "))
		}
	}
	return r
}
