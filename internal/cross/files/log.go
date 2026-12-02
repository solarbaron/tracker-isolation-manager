package files

import (
	"regexp"
	"strings"
)

// Log is what one cross-seed run wrote.
type Log struct {
	Searched int
	Matches  []LogMatch
	Problems []string
}

// LogMatch says which source a saved torrent belongs to. Hash is the first 8
// characters. It comes from cross-seed, so it is checked before it is used.
type LogMatch struct {
	Hash, Source string
	Exact        bool
}

var (
	lineRe   = regexp.MustCompile(`^\d{4}-\d\d-\d\d [\d:.]+ (info|warn|error): (.*)$`)
	foundRe  = regexp.MustCompile(`^\[\w+\] Found .+ \[([0-9a-f]{8})\.\.\.\]{1,2} on .+ by (MATCH\w*) from dataDir \((.+)\) - saved$`)
	searchRe = regexp.MustCompile(`^\[search\] \(\d+/\d+\) Searching for `)
	// Warnings about settings that are on purpose.
	noise = []string{"maxDataDepth of 3"}
)

const maxProblems = 20

// Sources maps each hash to its best source. The same torrent can be found
// several times, and a weak match must not replace an exact one.
func (l Log) Sources() map[string]string {
	out, exact := map[string]string{}, map[string]bool{}
	for _, m := range l.Matches {
		if _, seen := out[m.Hash]; !seen || m.Exact && !exact[m.Hash] {
			out[m.Hash], exact[m.Hash] = m.Source, m.Exact
		}
	}
	return out
}

// ParseLog reads cross-seed's log.
func ParseLog(s string) Log {
	var l Log
	for _, line := range strings.Split(s, "\n") {
		m := lineRe.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		msg := m[2]
		if searchRe.MatchString(msg) {
			l.Searched++
			continue
		}
		if f := foundRe.FindStringSubmatch(msg); f != nil {
			src := f[3]
			// Either "path" or "title [path]".
			if i := strings.Index(src, " [/"); !strings.HasPrefix(src, "/") && i >= 0 {
				src = strings.TrimSuffix(src[i+2:], "]")
			}
			l.Matches = append(l.Matches, LogMatch{f[1], src, f[2] == "MATCH"})
			continue
		}
		if m[1] == "info" || len(l.Problems) >= maxProblems {
			continue
		}
		known := false
		for _, n := range noise {
			known = known || strings.Contains(msg, n)
		}
		if !known {
			l.Problems = append(l.Problems, strings.TrimSpace(msg))
		}
	}
	return l
}
