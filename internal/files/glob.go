package files

import (
	"regexp"
	"strings"
	"sync"
)

// Globs is a list of patterns for paths with "/". "*" stays inside one name, "**" crosses
// directories. A pattern without "/" matches a name at any depth. A pattern that matches a
// directory covers everything in it.
type Globs []*regexp.Regexp

var compiled sync.Map

func NewGlobs(patterns []string) Globs {
	var g Globs
	for _, p := range patterns {
		if v, ok := compiled.Load(p); ok {
			g = append(g, v.(*regexp.Regexp))
			continue
		}
		re := regexp.MustCompile(expr(p))
		compiled.Store(p, re)
		g = append(g, re)
	}
	return g
}

func expr(p string) string {
	p = strings.TrimPrefix(strings.TrimSuffix(strings.ToValidUTF8(p, "?"), "/"), "./")
	var b strings.Builder
	b.WriteString("^")
	if !strings.Contains(p, "/") {
		b.WriteString("(?:.*/)?")
	}
	p = strings.TrimPrefix(p, "/")
	for i := 0; i < len(p); i++ {
		switch c := p[i]; {
		case strings.HasPrefix(p[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(p[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
		}
	}
	b.WriteString("(?:/.*)?$")
	return b.String()
}

func (g Globs) Match(path string) bool {
	for _, re := range g {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}
