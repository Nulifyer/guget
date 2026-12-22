package pypi

import (
	"context"
	"slices"
	"strings"
	"testing"
)

const (
	uvLockHead = "version = 1\nrequires-python = \">=3.10\"\n\n"
	uvFrom     = "source = { registry = \"https://pypi.org/simple\" }\n"
	uvDeps     = "[[package]]\nname = \"idna\"\nversion = \"3.0\"\n" + uvFrom +
		"\n[[package]]\nname = \"requests\"\nversion = \"2.0\"\n" + uvFrom + "dependencies = [\n    { name = \"idna\" },\n]\n"
)

func uvApp(deps, declared string) string {
	return uvLockHead + "[[package]]\nname = \"app\"\nversion = \"1.0\"\nsource = { virtual = \".\" }\ndependencies = [\n" + deps + "]\n\n[package.metadata]\nrequires-dist = [\n" + declared + "]\n\n" + uvDeps
}

func appToml(deps string) string {
	return "[project]\nname = \"app\"\nversion = \"1.0\"\nrequires-python = \">=3.10\"\ndependencies = [" + deps + "]\n"
}

// TestLockOutdated: what each edit since the last lock leaves the lockfile
// without, and what is no difference.
func TestLockOutdated(t *testing.T) {
	uv := uvApp("    { name = \"idna\" },\n    { name = \"requests\" },\n", "    { name = \"idna\", specifier = \">=2\" },\n    { name = \"requests\", specifier = \">=2\" },\n")
	compiled := "#    pip-compile requirements.in\nidna==3.0\n    # via\n    #   -r requirements.in\n    #   requests\nrequests==2.0\n    # via -r requirements.in\n"
	tests := map[string]struct {
		manifest, text string
		lockfile, lock string
		want           string
	}{
		"uv fits":            {"pyproject.toml", appToml(`"idna>=2", "requests>=2"`), "uv.lock", uv, ""},
		"uv spelled apart":   {"pyproject.toml", appToml(`"Requests >= 2", "idna >= 2 ; python_version >= '3.8'"`), "uv.lock", uv, ""},
		"uv added":           {"pyproject.toml", appToml(`"idna>=2", "requests>=2", "rich"`), "uv.lock", uv, "it lacks rich"},
		"uv removed":         {"pyproject.toml", appToml(`"idna>=2"`), "uv.lock", uv, "it still has requests"},
		"uv moved":           {"pyproject.toml", appToml(`"idna>=2", "requests>=3"`), "uv.lock", uv, "it has requests 2.0, not >=3"},
		"uv from git":        {"pyproject.toml", appToml(`"idna>=2", "requests"`) + "[tool.uv.sources]\nrequests = { git = \"https://git.test/requests\" }\n", "uv.lock", uv, "it has requests from an index"},
		"uv extra":           {"pyproject.toml", appToml(`"idna>=2", "requests[socks]>=2"`), "uv.lock", uv, "it has requests without socks"},
		"pip-compile fits":   {"requirements.in", "requests>=2\nidna\n", "requirements.txt", compiled, ""},
		"pip-compile adds":   {"requirements.in", "requests>=2\nidna\nrich\n", "requirements.txt", compiled, "it lacks rich"},
		"pip-compile moved":  {"requirements.in", "requests>=3\nidna\n", "requirements.txt", compiled, "it has requests 2.0, not >=3"},
		"pip-compile no use": {"requirements.in", "requests>=2\n", "requirements.txt", compiled, "it still has idna"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, p := loadManaged(t, map[string]string{tc.manifest: tc.text, tc.lockfile: tc.lock}, tc.manifest)
			want := tc.want
			if want != "" {
				want = tc.lockfile + " is out of date: " + want
			}
			if p.LockOutdated != want {
				t.Errorf("got %q, want %q", p.LockOutdated, want)
			}
		})
	}
}

// TestGraphOffline: with no index to ask, a current lockfile is still read,
// one that lacks a package gives a graph with that package left open, and
// one nothing of fits any more is shown as it was, saying so.
func TestGraphOffline(t *testing.T) {
	uv := uvApp("    { name = \"requests\" },\n", "    { name = \"requests\", specifier = \">=2\" },\n")
	tests := map[string]struct {
		deps, lock           string
		want                 []string
		outdated, incomplete string
		fails                bool
	}{
		"current":     {deps: `"requests>=2"`, lock: uv, want: []string{"*requests 2.0", "idna 3.0"}},
		"added":       {deps: `"requests>=2", "rich"`, lock: uv, want: []string{"*requests 2.0", "*rich ", "idna 3.0"}, incomplete: "rich: "},
		"all moved":   {deps: `"requests>=3"`, lock: uv, want: []string{"*requests 2.0", "idna 3.0"}, outdated: "uv.lock is out of date: it has requests 2.0, not >=3; guget cannot resolve it: "},
		"no lockfile": {deps: `"requests"`, fails: true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"pyproject.toml": appToml(tc.deps)}
			if tc.lock != "" {
				files["uv.lock"] = tc.lock
			}
			g, err := loadGraph(t, files, "pyproject.toml")
			if tc.fails {
				if err == nil {
					t.Fatalf("got %v", g.Nodes)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if nodes, _ := flatGraph(g); !slices.Equal(nodes, tc.want) {
				t.Errorf("got  %q\nwant %q", nodes, tc.want)
			}
			if !strings.HasPrefix(g.Outdated, tc.outdated) || (tc.outdated == "") != (g.Outdated == "") {
				t.Errorf("outdated %q", g.Outdated)
			}
			if !strings.HasPrefix(g.Incomplete, tc.incomplete) || (tc.incomplete == "") != (g.Incomplete == "") {
				t.Errorf("incomplete %q", g.Incomplete)
			}
		})
	}
}

// TestEstimateSettlesConflicts: what moves when packages disagree on
// another, and what is left alone.
func TestEstimateSettlesConflicts(t *testing.T) {
	old := func(v string, requires ...string) release { return release{version: v, requires: requires} }
	base := map[string][]release{
		"shared": {old("1.0"), old("2.0"), old("3.0")},
		"free":   {old("1.0", "shared"), old("1.5", "shared<3"), old("2.0", "shared>=3")},
		"fixed":  {old("1.0", "shared<3")},
		// parent's newest pins a child that needs shared 3.
		"parent": {old("1.0", "child==1.0"), old("2.0", "child==2.0")},
		"child":  {old("1.0", "shared"), old("2.0", "shared>=3")},
		// modern needs legacy on old Pythons only.
		"modern": {old("1.0", "legacy; python_version < '3.12'", "shared>=3")},
		"legacy": {old("1.0")},
		// circle asks for the project itself.
		"circle": {old("1.0", "app>=99")},
		"app":    {old("99.0", "legacy")},
	}
	tests := map[string]struct {
		deps       string
		want       []string
		incomplete string
	}{
		"the later one moves":           {deps: `"fixed", "free"`, want: []string{"*fixed 1.0", "*free 1.5", "shared 2.0"}},
		"what asks for it moves":        {deps: `"fixed", "parent"`, want: []string{"*fixed 1.0", "*parent 1.0", "child 1.0", "shared 2.0"}},
		"the project's own is kept":     {deps: `"free==2.0", "fixed"`, want: []string{"*fixed 1.0", "*free 2.0", "shared "}, incomplete: "shared: no version of shared on "},
		"only where it is used":         {deps: `"modern; python_version >= '3.12'"`, want: []string{"*modern 1.0", "shared 3.0"}},
		"the project is not downloaded": {deps: `"circle"`, want: []string{"*circle 1.0"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			a, p, _ := assessed(t, context.Background(), newWheelIndex(t, base), nil, map[string]string{"pyproject.toml": appToml(tc.deps)})
			g, err := a.Graph(context.Background(), p)
			if err != nil {
				t.Fatal(err)
			}
			if nodes, _ := flatGraph(g); !slices.Equal(nodes, tc.want) {
				t.Errorf("got  %q\nwant %q", nodes, tc.want)
			}
			if !strings.HasPrefix(g.Incomplete, tc.incomplete) || (tc.incomplete == "") != (g.Incomplete == "") {
				t.Errorf("incomplete %q", g.Incomplete)
			}
		})
	}
}
