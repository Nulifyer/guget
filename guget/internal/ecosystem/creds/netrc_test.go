package creds

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestRulesFor reads the same kinds of file under the go command's rules
// and Python's, and checks what each gives for a host.
func TestRulesFor(t *testing.T) {
	type want struct {
		user, pass string
		ok         bool
	}
	none := want{}
	cases := []struct {
		name   string
		data   string
		host   string
		goCmd  want
		python want
	}{
		{
			name: "one line", data: "machine a.test login u password p\n", host: "a.test",
			goCmd: want{"u", "p", true}, python: want{"u", "p", true},
		},
		{
			name: "entry over several lines", data: "machine a.test\n  login u\n  password p\n", host: "a.test",
			goCmd: want{"u", "p", true}, python: want{"u", "p", true},
		},
		{
			// The go command reads pairs within a line, so a value on the
			// next line is lost; Python's tokens run across lines.
			name: "value on the next line", data: "machine a.test login\nu password p\n", host: "a.test",
			goCmd: none, python: want{"u", "p", true},
		},
		{
			name: "no password", data: "machine a.test login u\n", host: "a.test",
			goCmd: none, python: want{"u", "", true},
		},
		{
			name: "account as login", data: "machine a.test account acct password p\n", host: "a.test",
			goCmd: none, python: want{"acct", "p", true},
		},
		{
			name: "user is login", data: "machine a.test user u password p\n", host: "a.test",
			goCmd: none, python: want{"u", "p", true},
		},
		{
			name: "first or later entry wins", data: "machine a.test login first password 1\nmachine a.test login later password 2\n", host: "a.test",
			goCmd: want{"first", "1", true}, python: want{"later", "2", true},
		},
		{
			name: "default", data: "machine a.test login u password p\ndefault login anon password guest\n", host: "other.test",
			goCmd: none, python: want{"anon", "guest", true},
		},
		{
			// Python keeps reading after default; the go command stops at a
			// default left at the end of its line.
			name: "machine after default", data: "machine a.test login u password p\ndefault\nmachine b.test login v password q\n", host: "b.test",
			goCmd: none, python: want{"v", "q", true},
		},
		{
			// default with pairs after it on the same line does not stop
			// the go command, which reads it as a pair it ignores.
			name: "default with pairs on its line", data: "default login anon password guest\nmachine b.test login v password q\n", host: "b.test",
			goCmd: want{"v", "q", true}, python: want{"v", "q", true},
		},
		{
			name: "comment", data: "# machine a.test login x password y\nmachine a.test login u password p # trailing\n", host: "a.test",
			goCmd: want{"u", "p", true}, python: want{"u", "p", true},
		},
		{
			// The go command has no comments: "#" starts a pair.
			name: "comment line before entry", data: "# note\nmachine a.test login u password p\n", host: "a.test",
			goCmd: want{"u", "p", true}, python: want{"u", "p", true},
		},
		{
			name: "quoted password", data: `machine a.test login u password "with space\"quote"` + "\n", host: "a.test",
			goCmd: want{"u", `"with`, true}, python: want{"u", `with space"quote`, true},
		},
		{
			name: "backslash escape", data: `machine a.test login u password a\ b` + "\n", host: "a.test",
			goCmd: want{"u", `a\`, true}, python: want{"u", "a b", true},
		},
		{
			name: "macdef body skipped", data: "macdef init\n  machine evil.test login x password y\n\nmachine a.test login u password p\n", host: "evil.test",
			goCmd: none, python: none,
		},
		{
			name: "entry after macdef", data: "macdef init\n  cd /\n\nmachine a.test login u password p\n", host: "a.test",
			goCmd: want{"u", "p", true}, python: want{"u", "p", true},
		},
		{
			name: "host case", data: "machine A.Test login u password p\n", host: "a.test",
			goCmd: none, python: want{"u", "p", true},
		},
		{
			// The go command matches host and port; Python's tools match
			// the host name alone.
			name: "machine without port, host with port", data: "machine a.test login u password p\n", host: "a.test:8443",
			goCmd: none, python: want{"u", "p", true},
		},
		{
			name: "machine with port", data: "machine a.test:8443 login u password p\n", host: "a.test:8443",
			goCmd: want{"u", "p", true}, python: none,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, r := range []struct {
				name  string
				rules Rules
				want  want
			}{{"go", GoCommand, tc.goCmd}, {"python", Python, tc.python}} {
				user, pass, ok := r.rules.Parse([]byte(tc.data)).For(tc.host)
				if got := (want{user, pass, ok}); got != r.want {
					t.Errorf("%s: For(%q) = %+v, want %+v", r.name, tc.host, got, r.want)
				}
			}
		})
	}
}

// TestMachineSkipsDefault checks that Machine never gives the default entry,
// which pypi relies on for file hosts.
func TestMachineSkipsDefault(t *testing.T) {
	l := Python.Parse([]byte("default login anon password guest\n"))
	if _, _, ok := l.Machine("a.test"); ok {
		t.Error("Machine used the default entry")
	}
	if user, _, ok := l.For("a.test"); !ok || user != "anon" {
		t.Errorf("For = %q, %v", user, ok)
	}
	if _, _, ok := (Rules{}).Parse([]byte("default login anon password guest\n")).For("a.test"); ok {
		t.Error("For used a default entry the rules do not keep")
	}
}

// TestDefaultEndsParsing checks the option under the token syntax too.
func TestDefaultEndsParsing(t *testing.T) {
	r := Python
	r.DefaultEndsParsing = true
	l := r.Parse([]byte("machine a.test login u password p\ndefault login anon password guest\nmachine b.test login v password q\n"))
	want := []Entry{{"a.test", "u", "p"}}
	if got := l.Entries(); !reflect.DeepEqual(got, want) {
		t.Errorf("Entries = %v, want %v", got, want)
	}
	if _, _, ok := l.Default(); ok {
		t.Error("default entry kept after it ended parsing")
	}
}

func TestNetrcFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "netrc")
	if err := os.WriteFile(path, []byte("machine a.test login u password p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if user, _, ok := GoCommand.Netrc(path).For("a.test"); !ok || user != "u" {
		t.Errorf("Netrc(%q).For = %q, %v", path, user, ok)
	}
	for _, p := range []string{"", filepath.Join(dir, "missing"), dir} {
		if got := Python.Netrc(p).Entries(); len(got) != 0 {
			t.Errorf("Netrc(%q).Entries = %v", p, got)
		}
	}
}

// TestPath covers both tools' file choice: the go command passes "_netrc"
// on Windows, requests passes ".netrc", "_netrc".
func TestPath(t *testing.T) {
	cases := []struct {
		name          string
		netrc         string
		files         []string // exist in home
		names         []string
		want          string // relative to home, or absolute
		homeless, abs bool
	}{
		{name: "NETRC wins", netrc: "/n", files: []string{".netrc", "_netrc"}, names: []string{".netrc", "_netrc"}, want: "/n", abs: true},
		{name: "NETRC without home", netrc: "/n", homeless: true, want: "/n", abs: true},
		{name: "no home", homeless: true, want: ""},
		{name: "go unix", files: []string{"_netrc"}, want: ".netrc"},
		{name: "go windows prefers _netrc", files: []string{".netrc", "_netrc"}, names: []string{"_netrc"}, want: "_netrc"},
		{name: "go windows falls back", names: []string{"_netrc"}, want: ".netrc"},
		{name: "python .netrc first", files: []string{".netrc", "_netrc"}, names: []string{".netrc", "_netrc"}, want: ".netrc"},
		{name: "python _netrc when .netrc is missing", files: []string{"_netrc"}, names: []string{".netrc", "_netrc"}, want: "_netrc"},
		{name: "python neither", names: []string{".netrc", "_netrc"}, want: ".netrc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(home, f), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want := tc.want
			if want != "" && !tc.abs {
				want = filepath.Join(home, want)
			}
			if tc.homeless {
				home = ""
			}
			if got := Path(tc.netrc, home, tc.names...); got != want {
				t.Errorf("Path = %q, want %q", got, want)
			}
		})
	}
}
