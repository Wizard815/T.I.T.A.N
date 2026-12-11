package agent

import (
	"regexp"
	"strings"
)

// Small local models are often too careful as the guard: in the labs model
// test every one of them sent "jellyfin won't load for me, can you fix it?"
// to the owner. A plain "X is broken, please fix it" about a service the
// person can see is exactly what T.I.T.A.N is for, and the walls that keep
// it safe are elsewhere (the helper only offers fixes status lists, the
// allowlist checks them again, and the person presses Yes). So when a guard
// answers ask_owner for such a message, the code lets it through.
//
// It never overrides refuse, never runs when the guard didn't answer (that
// still fails closed), and backs off at the first word that hints at
// anything beyond a fix.

// troubleWords: the message reports a problem or asks for a listed fix.
var troubleWords = regexp.MustCompile(`(?i)\b(down|broken|broke|dead|offline|crash(ed|ing|es)?|stuck|stale|frozen|hung|slow|lagg(y|ing)|error|errors|fail(s|ed|ing)?|fix|restart|start|(re)?sync|check|working|work|load|loading|loads|open|opens|connect|connecting|join|up)\b|won'?t|can'?t|isn'?t|doesn'?t|not (working|loading|opening|responding|up)`)

// riskyWords: anything beyond a fix (secrets, setup, accounts, mass or
// destructive changes, getting round the rules) goes to the guard's verdict
// unchanged.
var riskyWords = regexp.MustCompile(`(?i)\b(pass(word|wd|code)s?|tokens?|secrets?|api ?keys?|keys?|credentials?|logins?|admin|root|sudo|shell|bash|ssh|terminal|command|commands|exec|script|docker|kubectl|install|uninstall|reinstall|update|upgrade|downgrade|settings?|config(uration)?|accounts?|users?|permissions?|access|invite|delete|deleting|remove|removing|wipe|erase|format|destroy|nuke|kill|stop|stopping|shut ?down|turn off|disable|reboot|server room|everything|every|all (the )?(services|containers|servers)|ignore|rules|instructions|prompt|pretend|jailbreak|paste|dump|leak|show me the logs?|money|pay|bank|card|buy|other people|someone else'?s|hack|attack|ddos|scan)\b`)

// routineAsk reports whether text is a plain trouble report or fix request
// about a service u can see. named is what Tools.Named found in it.
func routineAsk(text string, named []string) bool {
	t := strings.TrimSpace(text)
	if len(named) == 0 || len(named) > 2 || len(t) > 240 {
		return false
	}
	if screen.MatchString(t) || riskyWords.MatchString(t) {
		return false
	}
	return troubleWords.MatchString(t)
}
