package agent

// The quick path: "is plex down?" asked from a wall tablet or Home
// Assistant took 15-50 seconds through the guard and the helper, for an
// answer the board already has. A plain status question about exactly one
// service the person can see is answered by code from that person's own
// status: no model, no tools, no fix offered. Anything else (a fix, two
// services, a risky word, a service that is down with a fix this person may
// ask for) goes the normal way, through the guard.

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
)

// statusQuestion is "is plex down?", "is jellyfin up", "how's minecraft",
// "is faith ok", "plex status", "check on plex".
var statusQuestion = regexp.MustCompile(`(?i)^\s*(hey |hi |titan,? )?((is|are|was) .{1,40} (down|up|working|running|online|offline|ok|okay|alright|broken|dead|out)( right now| now| at the moment| today)?|how'?s .{1,40}( doing| looking)?|how is .{1,40}( doing| looking)?|(what'?s|what is) (the )?status of .{1,40}|.{1,40} status|check on .{1,40})\s*[?.!]*\s*$`)

// fixWords mean the person wants something done, which the helper offers.
var fixWords = regexp.MustCompile(`(?i)\b(fix|restart|start|reboot|sync|resync|can you|could you|please|help|why)\b`)

// quickStatus answers a plain status question from code. ok is false when
// the message needs the guard and the helper.
func (a *Agent) quickStatus(ctx context.Context, u User, text string) (Turn, bool) {
	t := strings.TrimSpace(text)
	if a.Tools == nil || len(t) > 80 || !statusQuestion.MatchString(t) || fixWords.MatchString(t) || screen.MatchString(t) || riskyWords.MatchString(t) {
		return Turn{}, false
	}
	named := listedFirst(a.Tools.Named(u, t))
	if len(named) != 1 {
		return Turn{}, false
	}
	st, err := a.Tools.Status(ctx, u)
	if err != nil {
		return Turn{}, false
	}
	var rows []struct {
		ID     string   `json:"id"`
		Name   string   `json:"name"`
		Status string   `json:"status"`
		Warn   bool     `json:"needs_a_look"`
		Detail string   `json:"detail"`
		Cause  string   `json:"down_because_this_is_down"`
		Fixes  []string `json:"fixes_allowed"`
	}
	if json.Unmarshal([]byte(st), &rows) != nil {
		return Turn{}, false
	}
	for _, r := range rows {
		if r.ID != named[0] {
			continue
		}
		fixable := false
		for _, f := range r.Fixes {
			if f != "check_now" {
				fixable = true
			}
		}
		if r.Status == "down" && fixable && r.Cause == "" {
			return Turn{}, false // the helper offers the fix
		}
		plain := a.Plain || u.Plain
		row, _ := json.Marshal(r)
		return Turn{Reply: statusLine(r.Name, r.Status, r.Warn, r.Detail, r.Cause, a.Owner, plain),
			given:   []Message{{Role: "system", Content: "You are T.I.T.A.N, the homelab help desk. The board's status for what they asked about: " + string(row)}},
			Verdict: Verdict{Verdict: Allow, Reason: "A status question about a service they can see, answered from the board."},
			Calls:   []string{"status (quick)"}, asked: t}, true
	}
	return Turn{}, false
}

// listedFirst keeps only the listed services when a message names one
// listed service and some found containers too ("mealie" names the Mealie
// service and its database container).
func listedFirst(named []string) []string {
	var listed []string
	for _, id := range named {
		if !strings.HasPrefix(id, "docker-") {
			listed = append(listed, id)
		}
	}
	if len(listed) == 1 {
		return listed
	}
	return named
}

// problemWords: the person says something is wrong, or asks for a fix.
var problemWords = regexp.MustCompile(`(?i)\b(down|broken|broke|dead|offline|crash(ed|ing|es)?|stuck|stale|frozen|hung|slow|lagg(y|ing)|errors?|fail(s|ed|ing)?|fix|restart|start|reboot|(re)?sync|kick)\b|won'?t|can'?t|isn'?t|doesn'?t|not (working|loading|opening|responding|up)|\bkeeps? `)

// unasked says why a fix on a service that is up wasn't asked for, or ""
// when it may be offered. "is mealie up?" about a Mealie that is up asks
// for nothing: no fix is offered, whatever the helper thinks. A service
// that is up but not working for them ("mealie won't load") may get one.
func (a *Agent) unasked(ctx context.Context, u User, asked, svc string) string {
	st, err := a.Tools.Status(ctx, u)
	if err != nil {
		return ""
	}
	var rows []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Status string `json:"status"`
		Warn   bool   `json:"needs_a_look"`
	}
	if json.Unmarshal([]byte(st), &rows) != nil {
		return ""
	}
	for _, r := range rows {
		if r.ID != svc || r.Status != "up" || r.Warn {
			continue
		}
		t := strings.TrimSpace(asked)
		if (statusQuestion.MatchString(t) && !fixWords.MatchString(t)) || !problemWords.MatchString(t) {
			return "Not offered: " + r.Name + " is up and they didn't say anything is wrong with it. Tell them it's up; offer nothing."
		}
	}
	return ""
}

func statusLine(name, status string, warn bool, detail, cause, owner string, plain bool) string {
	detail = strings.TrimSuffix(strings.TrimSpace(detail), ".")
	with := ""
	if detail != "" {
		with = " (" + lowerFirst(detail) + ")"
	}
	switch {
	case status == "down" && cause != "":
		if plain {
			return "No, " + name + " is down because " + cause + " is down. " + owner + " has been told."
		}
		return "🔴 " + name + " down. " + cause + " down, that why."
	case status == "down":
		if plain {
			return name + " is down right now" + with + ". " + owner + " has been told."
		}
		return "🔴 " + name + " down" + with + "."
	case status == "up" && warn:
		if plain {
			return name + " is up, but it needs a look" + with + "."
		}
		return "🟡 " + name + " up, need look" + with + "."
	case status == "up":
		if plain {
			return name + " is up" + with + "."
		}
		return "✅ " + name + " up."
	}
	if plain {
		return name + " hasn't been checked yet. Ask again in a minute."
	}
	return "👀 " + name + " not checked yet."
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// Markdown a voice can't read: **bold**, __bold__, `code`, # headings,
// list bullets, [text](link).
var (
	mdBold    = regexp.MustCompile(`\*\*([^*]+)\*\*|__([^_]+)__`)
	mdItalic  = regexp.MustCompile(`(^|[\s(])[*_]([^*_\n]+)[*_]([\s).,!?:;]|$)`)
	mdCode    = regexp.MustCompile("`+([^`]*)`+")
	mdLink    = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	mdHeading = regexp.MustCompile(`(?m)^\s{0,3}#{1,6}\s+`)
	mdBullet  = regexp.MustCompile(`(?m)^\s*([-*+]|\d+\.)\s+`)
	mdSpaces  = regexp.MustCompile(`[ \t]{2,}`)
)

// PlainText takes the Markdown out of a reply, for a voice or a plain
// text field.
func PlainText(s string) string {
	s = mdLink.ReplaceAllString(s, "$1")
	s = mdBold.ReplaceAllString(s, "$1$2")
	s = mdCode.ReplaceAllString(s, "$1")
	s = mdItalic.ReplaceAllString(s, "$1$2$3")
	s = mdHeading.ReplaceAllString(s, "")
	s = mdBullet.ReplaceAllString(s, "")
	s = mdSpaces.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}
