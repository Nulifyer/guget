package cargo

import (
	"maps"
	"path/filepath"
	"testing"
	"time"
)

// TestLockOutdated: what each edit since the last build leaves the
// lockfile without, and what is no difference.
func TestLockOutdated(t *testing.T) {
	const source = "source = \"" + cratesIOSource + "\"\n"
	lock := "version = 4\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\n \"lib\",\n \"log\",\n \"rand 0.8.5\",\n \"tool\",\n]\n\n" +
		"[[package]]\nname = \"lib\"\nversion = \"0.1.0\"\ndependencies = [\n \"rand 0.7.3\",\n]\n\n" +
		"[[package]]\nname = \"log\"\nversion = \"0.4.1\"\n" + source +
		"\n[[package]]\nname = \"rand\"\nversion = \"0.7.3\"\n" + source +
		"\n[[package]]\nname = \"rand\"\nversion = \"0.8.5\"\n" + source +
		"\n[[package]]\nname = \"tool\"\nversion = \"1.0.0\"\nsource = \"git+https://git.test/x/tool.git?rev=ab%2Fc#0123456789abcdef0123456789abcdef01234567\"\n"
	app := func(deps string) string {
		return pkgToml("app", "0.2.0", "\n[workspace]\nmembers = [\"lib\"]\n\n[workspace.dependencies]\nlog = \"0.4\"\n\n[dependencies]\n"+deps)
	}
	const (
		rand = "rand = \"0.8\"\n"
		path = "lib = { path = \"lib\" }\n"
		log  = "log.workspace = true\n"
		tool = "tool = { git = \"https://git.test/X/tool\", rev = \"ab/c\" }\n"
	)
	tests := map[string]struct {
		app  string
		more map[string]string
		want string
	}{
		"fits":               {app: app(rand + path + log + tool)},
		"added":              {app: app(rand + path + log + tool + "serde = \"1\"\n"), want: "it lacks serde"},
		"removed":            {app: app(rand + path + tool), want: "it still has log"},
		"moved":              {app: app("rand = \"0.7\"\n" + path + log + tool), want: "it has rand 0.8.5, not 0.7"},
		"other commit":       {app: app(rand + path + log + "tool = { git = \"https://git.test/x/tool\", rev = \"d\" }\n"), want: "it has tool from elsewhere than https://git.test/x/tool?rev=d"},
		"git to registry":    {app: app(rand + path + log + "tool = \"1\"\n"), want: "it has tool from elsewhere than its registry"},
		"optional and tests": {app: app(rand + path + tool + "log = { version = \"0.4\", optional = true }\n[dev-dependencies]\nlog = \"0.4.1\"\n")},
		"linked package": {app: app(rand + path + log + tool), more: map[string]string{"lib/Cargo.toml": pkgToml("lib", "0.1.0", "\n[dependencies]\nrand = \"0.7\"\nserde = \"1\"\n")},
			want: "it lacks serde"},
		"patched": {app: app(rand + path + log + "tool = \"1\"\n\n[patch.crates-io]\ntool = { git = \"https://git.test/x/tool\" }\n")},
		"renamed": {app: app("r = { package = \"rand\", version = \"0.8\" }\n" + path + log + tool)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			a := newTestAdapter(t, Options{})
			files := map[string]string{"Cargo.toml": tc.app, "Cargo.lock": lock, "lib/Cargo.toml": pkgToml("lib", "0.1.0", "\n[dependencies]\nrand = \"0.7\"\n")}
			maps.Copy(files, tc.more)
			root, projects := loadTree(t, a, files)
			want := tc.want
			if want != "" {
				want = "Cargo.lock is out of date: " + want
			}
			if got := projectFor(t, projects, filepath.Join(root, "Cargo.toml")).LockOutdated; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestPublishedBefore(t *testing.T) {
	now := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	for age, want := range map[string]time.Time{"4 days": now.AddDate(0, 0, -4), "1 week": now.AddDate(0, 0, -7), "soon": {}, "x days": {}} {
		if got := publishedBefore(now, age); !got.Equal(want) {
			t.Errorf("%s: %v, want %v", age, got, want)
		}
	}
}
