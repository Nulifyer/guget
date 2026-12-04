// Package creds reads .netrc files for the adapters whose native tools read
// them. The go command and Python's tools (pip and requests, uv, Poetry,
// PDM) read the format differently, so each caller names the rules it
// follows and the parser applies them.
package creds

import (
	"net"
	"os"
	"path/filepath"
	"strings"
)

// Rules are the differences between netrc readers.
type Rules struct {
	// LinePairs reads each line on its own as white-space-separated
	// name-value pairs, as cmd/go/internal/auth.parseNetrc does. There are
	// no comments, quoted tokens or escapes, a name whose value is on the
	// next line is ignored, and an entry is recorded as soon as it has a
	// machine, a login and a password; tokens after that start a new,
	// machine-less entry. Only machine, login, password and macdef are
	// read, so AccountAsLogin and UseDefault have no effect.
	//
	// Without LinePairs, tokens run across lines as in Python's netrc
	// module: "quoted" tokens, backslash escapes, # comments, and an entry
	// that runs from machine or default to the next machine, default or
	// macdef. An entry is recorded even when it has no login or password.
	LinePairs bool
	// DefaultEndsParsing stops reading at a default token. With LinePairs
	// that is only a default left over at the end of its line (an
	// odd-numbered token), as in the go command.
	DefaultEndsParsing bool
	// UseDefault keeps the default entry, and For falls back to it for a
	// host no machine names.
	UseDefault bool
	// AccountAsLogin takes the account as the login when an entry has no
	// login, as requests' get_netrc_auth does.
	AccountAsLogin bool
	// LaterWins lets a later entry for a machine replace an earlier one, as
	// Python's netrc.hosts dictionary does. Otherwise the first wins.
	LaterWins bool
	// FoldCase compares machine names without regard to case.
	FoldCase bool
	// IgnorePort drops a port from the host passed to For and Machine,
	// since a machine names a host alone. Otherwise the machine has to
	// match the host and port as given.
	IgnorePort bool
}

// GoCommand is how the go command reads .netrc (cmd/go/internal/auth).
var GoCommand = Rules{LinePairs: true, DefaultEndsParsing: true}

// Python is how pip, uv, Poetry and PDM read .netrc: Python's netrc module
// and requests' get_netrc_auth. FoldCase is guget's choice: requests
// lower-cases the request's host (urlparse().hostname) and uv's url crate
// does too, so a machine written in lower case matches either way.
var Python = Rules{UseDefault: true, AccountAsLogin: true, LaterWins: true, FoldCase: true, IgnorePort: true}

// Entry is one machine's credentials.
type Entry struct {
	Machine, Login, Password string
}

// Lookup is a parsed .netrc.
type Lookup struct {
	rules   Rules
	entries []Entry
	def     *Entry
}

// Netrc reads the file at path. A missing or unreadable file, or an empty
// path, gives an empty Lookup.
func (r Rules) Netrc(path string) Lookup {
	if path == "" {
		return Lookup{rules: r}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Lookup{rules: r}
	}
	return r.Parse(data)
}

// Parse reads .netrc text.
func (r Rules) Parse(data []byte) Lookup {
	l := Lookup{rules: r}
	if r.LinePairs {
		l.parseLines(string(data))
	} else {
		l.parseTokens(string(data))
	}
	return l
}

// Entries are the machine entries in file order, duplicates included.
func (l Lookup) Entries() []Entry { return l.entries }

// Default is the default entry, when the rules keep one and the file has
// one.
func (l Lookup) Default() (user, pass string, ok bool) {
	if l.def == nil {
		return "", "", false
	}
	return l.def.Login, l.def.Password, true
}

// Machine is the entry for host, never the default. ok reports that an
// entry names host; its password may still be empty under rules that keep
// such entries.
func (l Lookup) Machine(host string) (user, pass string, ok bool) {
	if l.rules.IgnorePort {
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
	}
	match := func(e Entry) bool {
		if l.rules.FoldCase {
			return strings.ToLower(e.Machine) == strings.ToLower(host)
		}
		return e.Machine == host
	}
	if l.rules.LaterWins {
		for i := len(l.entries) - 1; i >= 0; i-- {
			if e := l.entries[i]; match(e) {
				return e.Login, e.Password, true
			}
		}
		return "", "", false
	}
	for _, e := range l.entries {
		if match(e) {
			return e.Login, e.Password, true
		}
	}
	return "", "", false
}

// For is the entry for host, else the default entry when the rules use
// one.
func (l Lookup) For(host string) (user, pass string, ok bool) {
	if user, pass, ok = l.Machine(host); ok {
		return user, pass, ok
	}
	return l.Default()
}

// Path is the netrc file to read: netrcEnv (the NETRC variable) when set,
// else the first of names in home that exists, else .netrc in home. It is
// "" when neither netrcEnv nor home is set. The go command passes "_netrc"
// on Windows and nothing elsewhere (cmd/go/internal/auth.netrcPath);
// requests passes ".netrc", "_netrc" (utils.NETRC_FILES).
func Path(netrcEnv, home string, names ...string) string {
	if netrcEnv != "" {
		return netrcEnv
	}
	if home == "" {
		return ""
	}
	for _, name := range names {
		p := filepath.Join(home, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return filepath.Join(home, ".netrc")
}

// parseLines follows cmd/go/internal/auth.parseNetrc: tokens come in
// name-value pairs within a line, an entry counts only once it has a
// machine, a login and a password, and a macdef runs to the next empty
// line.
func (l *Lookup) parseLines(data string) {
	var e Entry
	inMacro := false
	for line := range strings.SplitSeq(data, "\n") {
		if inMacro {
			if line == "" {
				inMacro = false
			}
			continue
		}
		f := strings.Fields(line)
		i := 0
		for ; i < len(f)-1; i += 2 {
			switch f[i] {
			case "machine":
				e = Entry{Machine: f[i+1]}
			case "login":
				e.Login = f[i+1]
			case "password":
				e.Password = f[i+1]
			case "macdef":
				inMacro = true
			}
			if e.Machine != "" && e.Login != "" && e.Password != "" {
				l.entries = append(l.entries, e)
				e = Entry{}
			}
		}
		if l.rules.DefaultEndsParsing && i < len(f) && f[i] == "default" {
			break
		}
	}
}

// parseTokens follows Python's netrc module: tokens separated by white
// space, "quoted" tokens, backslash escapes, # comments, and macdef bodies
// skipped up to a blank line. Tokens it does not know are skipped, where
// Python raises NetrcParseError.
func (l *Lookup) parseTokens(text string) {
	i := 0
	next := func() (string, bool) {
		for {
			for i < len(text) && strings.IndexByte(" \t\r\n", text[i]) >= 0 {
				i++
			}
			if i >= len(text) {
				return "", false
			}
			if text[i] != '#' {
				break
			}
			for i < len(text) && text[i] != '\n' {
				i++
			}
		}
		var b strings.Builder
		if text[i] == '"' {
			i++
			for i < len(text) && text[i] != '"' {
				if text[i] == '\\' && i+1 < len(text) {
					i++
				}
				b.WriteByte(text[i])
				i++
			}
			i++
			return b.String(), true
		}
		for i < len(text) && strings.IndexByte(" \t\r\n", text[i]) < 0 {
			if text[i] == '\\' && i+1 < len(text) {
				i++
			}
			b.WriteByte(text[i])
			i++
		}
		return b.String(), true
	}
	var (
		host               string
		isDefault, inEntry bool
		login, account     string
		password           string
	)
	flush := func() {
		if !inEntry {
			return
		}
		if login == "" && l.rules.AccountAsLogin {
			login = account
		}
		e := Entry{Machine: host, Login: login, Password: password}
		if !isDefault {
			l.entries = append(l.entries, e)
		} else if l.rules.UseDefault {
			l.def = &e
		}
		inEntry, isDefault, host, login, account, password = false, false, "", "", "", ""
	}
	for {
		tok, ok := next()
		if !ok {
			break
		}
		switch tok {
		case "machine":
			flush()
			host, _ = next()
			inEntry = true
		case "default":
			flush()
			if l.rules.DefaultEndsParsing {
				return
			}
			isDefault, inEntry = true, true
		case "login", "user":
			login, _ = next()
		case "account":
			account, _ = next()
		case "password":
			password, _ = next()
		case "macdef":
			flush()
			next()
			// The body runs to the first empty line.
			if end := strings.Index(text[i:], "\n\n"); end >= 0 {
				i += end + 2
			} else {
				i = len(text)
			}
		}
	}
	flush()
}
