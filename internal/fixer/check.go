package fixer

import (
	"regexp"
	"strings"

	"github.com/wizard815/titan/internal/redact"
)

// protected paths are the walls, the code shared with other apps and the
// build. A run that touches one gets no pull request.
var protected = []string{
	"internal/gateway/", "internal/svccheck/", "internal/hands/", "internal/fixer/",
	"cmd/titan-hands/", "cmd/titan-fixer/", "Dockerfile", "docker-compose", "deploy/",
	"go.mod", "go.sum", "AGENTS.md", "CLAUDE.md", ".gitignore", ".gitattributes", ".forgejo/", ".github/", ".env",
}

func protectedFiles(files []string) (bad []string) {
	for _, f := range files {
		for _, p := range protected {
			if f == p || strings.HasPrefix(f, p) {
				bad = append(bad, f)
				break
			}
		}
	}
	return bad
}

var (
	reIP   = regexp.MustCompile(`\b(10\.\d{1,3}|192\.168|172\.(1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}\b`)
	reHost = regexp.MustCompile(`(?i)\b[a-z0-9-]+\.(lan|local|home\.arpa|internal)\b`)
)

// private says whether a line holds something that must not reach the public
// GitHub mirror.
func private(line string) bool {
	return redact.Line(line) != line || reIP.MatchString(line) || reHost.MatchString(line)
}

// leaks counts added lines of a diff that hold something private.
func leaks(diff string) (n int) {
	for _, l := range strings.Split(diff, "\n") {
		if strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ ") && private(l[1:]) {
			n++
		}
	}
	return n
}

// clean masks secrets and private addresses in text the fixer posts.
func clean(s string) string {
	lines := strings.Split(clip(s, 6000), "\n")
	for i, l := range lines {
		l = redact.Line(l)
		l = reIP.ReplaceAllString(l, "[ADDRESS]")
		l = reHost.ReplaceAllString(l, "[HOST]")
		// "@name" would notify someone.
		lines[i] = strings.ReplaceAll(l, "@", "(at)")
	}
	return strings.Join(lines, "\n")
}
