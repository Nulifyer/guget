package gomod

import (
	"github.com/nulifyer/guget/internal/ecosystem/creds"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// The netrc and auth tests were written against this package's own netrc
// parser and basicAuth, which moved to creds and fetch. These keep the
// tests reading as written while they exercise the shared code.

type netrcLine struct{ machine, login, password string }

func parseNetrc(data string) []netrcLine {
	var out []netrcLine
	for _, e := range creds.GoCommand.Parse([]byte(data)).Entries() {
		out = append(out, netrcLine{e.Machine, e.Login, e.Password})
	}
	return out
}

func basicAuth(user, password string) string { return fetch.BasicAuth(user, password) }
