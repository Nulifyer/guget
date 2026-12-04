package pypi

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/creds"
)

// TestParseNetrc was written against this package's own netrc parser, which
// moved to creds. This keeps the test reading as written while it exercises
// creds.Python.

type netrc struct {
	hosts map[string][2]string
	def   *[2]string
}

func parseNetrc(data []byte) netrc {
	l := creds.Python.Parse(data)
	n := netrc{hosts: map[string][2]string{}}
	for _, e := range l.Entries() {
		n.hosts[strings.ToLower(e.Machine)] = [2]string{e.Login, e.Password}
	}
	if user, pass, ok := l.Default(); ok {
		n.def = &[2]string{user, pass}
	}
	return n
}
