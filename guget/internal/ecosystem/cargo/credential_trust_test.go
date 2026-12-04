package cargo

import (
	"context"
	"github.com/nulifyer/guget/internal/ecosystem"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
	"github.com/nulifyer/guget/internal/toml"
)

// writeUserCargoConfig writes the user's $CARGO_HOME/config.toml.
func writeUserCargoConfig(t *testing.T, a *Adapter, config string) {
	t.Helper()
	path := filepath.Join(a.cargoHome(), "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
}

// A cloned repository's .cargo/config.toml must not make guget run a
// program: opening a project never runs code from it. cargo:token, which
// runs nothing, still works from a project file.
func TestProjectConfigCannotRunProviderPrograms(t *testing.T) {
	exe := testBinary(t)
	cases := map[string]func(marker string) (user, project string){
		"token-from-stdout": func(string) (string, string) {
			return "", "[registries.corp]\ncredential-provider = " + tomlArray("cargo:token-from-stdout", exe, "--guget-fake-token", "env") + "\n"
		},
		"plugin": func(marker string) (string, string) {
			return "", "[registries.corp]\ncredential-provider = " + tomlArray(exe, "ok", marker) + "\n"
		},
		"global": func(marker string) (string, string) {
			return "", "[registry]\nglobal-credential-providers = [" + toml.Quote(exe+" ok "+marker) + "]\n"
		},
		// The user names the alias; the project defines what it runs.
		"alias": func(marker string) (string, string) {
			return "credential-provider = \"vault\"\n", "[credential-alias]\nvault = " + tomlArray(exe, "ok", marker) + "\n"
		},
	}
	for name, configs := range cases {
		t.Run(name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "ran")
			userExtra, project := configs(marker)
			index, srv := privateRegistry(t)
			a := newTestAdapter(t, Options{OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
			writeUserCargoConfig(t, a, "[registries.corp]\nindex = \"sparse+"+srv.URL+"/\"\n"+userExtra)
			root := writeTree(t, map[string]string{"Cargo.toml": corpManifest, "Cargo.lock": "version = 4\n", ".cargo/config.toml": project})
			projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
			got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
			if !strings.Contains(got.Err, "a project file") || !strings.Contains(got.Err, filepath.Join(root, ".cargo", "config.toml")) {
				t.Errorf("assessment = %+v, want a refusal naming the project file", got)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the provider program ran")
			}
			if auth := index.auth[indexPath("corp-a")]; auth != "" {
				t.Errorf("Authorization = %q", auth)
			}
		})
	}

	// ~/.cargo links to CARGO_HOME and the project is under home, so the
	// walk reaches the user's config through the link first. It is still
	// the user's own file.
	t.Run("user config through a symlink", func(t *testing.T) {
		index, srv := privateRegistry(t)
		home, real := t.TempDir(), t.TempDir()
		if err := os.Symlink(real, filepath.Join(home, ".cargo")); err != nil {
			t.Skip("cannot create symlinks:", err)
		}
		env := map[string]string{"CARGO_HOME": real}
		a := newTestAdapter(t, Options{Home: home, Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
		writeUserCargoConfig(t, a, "[registries.corp]\nindex = \"sparse+"+srv.URL+"/\"\ncredential-provider = "+tomlArray("cargo:token-from-stdout", exe, "--guget-fake-token", "env")+"\n")
		root := filepath.Join(home, "src", "app")
		writeTreeAt(t, root, map[string]string{"Cargo.toml": corpManifest, "Cargo.lock": "version = 4\n"})
		projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
		got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
		if got.Err != "" || !strings.HasPrefix(index.auth[indexPath("corp-a")], "Bearer ") {
			t.Errorf("assessment = %+v, Authorization %q", got, index.auth[indexPath("corp-a")])
		}
	})

	t.Run("cargo:token", func(t *testing.T) {
		index, srv := privateRegistry(t)
		env := map[string]string{"CARGO_REGISTRIES_CORP_TOKEN": "Bearer s3cret"}
		a := newTestAdapter(t, Options{Env: func(k string) string { return env[k] }, OSV: osv.New(osv.Options{API: fakeOSV(t, nil, false).URL})})
		project := "[registries.corp]\nindex = \"sparse+" + srv.URL + "/\"\ncredential-provider = \"cargo:token\"\n"
		root := writeTree(t, map[string]string{"Cargo.toml": corpManifest, "Cargo.lock": "version = 4\n", ".cargo/config.toml": project})
		projects, _ := a.Load(root, []string{filepath.Join(root, "Cargo.toml")})
		got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
		if got.Err != "" || index.auth[indexPath("corp-a")] != "Bearer s3cret" {
			t.Errorf("assessment = %+v, Authorization %q", got, index.auth[indexPath("corp-a")])
		}
	})
}
