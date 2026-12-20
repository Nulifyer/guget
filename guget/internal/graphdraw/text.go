package graphdraw

import (
	"regexp"
	"strings"
)

var (
	majorSuffix   = regexp.MustCompile(`^v\d+$`)
	pseudoVersion = regexp.MustCompile(`-(0\.)?\d{14}-[0-9a-f]{12}$`)
)

// shortName is the text a node shows: a Go module path's last element (two
// for a /vN path), a Maven artifactId, and a version without build
// metadata or a Go pseudo-version's time and commit. The full name is the
// caller's to show elsewhere.
func shortName(name, version string) (string, string) {
	n, v := name, version
	if i := strings.LastIndex(n, ":"); i >= 0 {
		n = n[i+1:]
	} else if parts := strings.Split(n, "/"); len(parts) > 1 && strings.Contains(parts[0], ".") {
		n = parts[len(parts)-1]
		if majorSuffix.MatchString(n) {
			n = strings.Join(parts[len(parts)-2:], "/")
		}
	}
	if i := strings.Index(v, "+"); i >= 0 {
		v = v[:i]
	}
	v = pseudoVersion.ReplaceAllString(v, "")
	if strings.HasPrefix(v, "v0.0.0") {
		v = ""
	}
	return n, v
}
