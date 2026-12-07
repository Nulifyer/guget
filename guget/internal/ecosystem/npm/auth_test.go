package npm

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestExpandNpmrcFollowsNpm(t *testing.T) {
	env := envMap(map[string]string{"SET": "v"})
	for _, tc := range []struct {
		in, want   string
		unresolved bool
	}{
		{"${SET}", "v", false},
		{"a-${SET}-b", "a-v-b", false},
		{"${UNSET}", "${UNSET}", true}, // left as written
		{"${UNSET?}", "", false},       // the ? modifier makes it empty
		{"${SET?}", "v", false},
		{`\${SET}`, "${SET}", false}, // an escaped reference is text
		{`\\${SET}`, `\v`, false},    // two backslashes make one
		{"${A?B}", "${A?B}", false},  // not a reference
		{"$SET", "$SET", false},
		{"${", "${", false},
	} {
		got, unresolved := expandNpmrc(tc.in, env)
		if got != tc.want || unresolved != tc.unresolved {
			t.Errorf("expandNpmrc(%q) = %q, %v; want %q, %v", tc.in, got, unresolved, tc.want, tc.unresolved)
		}
	}
}

// An unset ${VAR} leaves no credential: the registry is not sent a
// placeholder, and it does not show as signed in.
func TestNpmrcUnsetVariableIsNoCredential(t *testing.T) {
	for _, tc := range []struct {
		line, want string
	}{
		{"//npm.corp.example/:_authToken=${CORP_TOKEN}", ""},
		{"//npm.corp.example/:_authToken=${CORP_TOKEN?}", ""},
		{"//npm.corp.example/:_auth=${CORP_AUTH}", ""},
		{"//npm.corp.example/:username=me\n//npm.corp.example/:_password=${CORP_PASS}", ""},
		{"//npm.corp.example/:_authToken=${SET_TOKEN}", "Bearer set"},
	} {
		a, p := toolProject(t, "npm", map[string]string{
			"package.json": `{"name":"p"}`,
			".npmrc":       "registry=https://npm.corp.example/\n" + tc.line + "\n",
		})
		a.client.env = envMap(map[string]string{"SET_TOKEN": "set"})
		a.client.resetConfig()
		cfg := a.client.projectConfig(p)
		if got := cfg.authorization("https://npm.corp.example/"); got != tc.want {
			t.Errorf("%q: authorization = %q, want %q", tc.line, got, tc.want)
		}
		if got := a.Registries(p)[0]; got.Authenticated != (tc.want != "") {
			t.Errorf("%q: registry = %+v", tc.line, got)
		}
	}
}

// username and _password pair up in either order and across files, and
// _authToken wins over both, as getCredentialsByURI chooses.
func TestNpmrcPasswordIndependentOfOrder(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	pass := "c2VjcmV0" // "secret"
	writeFiles(t, home, map[string]string{
		".npmrc": "//split.example/:username=me\n",
	})
	writeFiles(t, root, map[string]string{
		".npmrc": "//before.example/:_password=" + pass + "\n//before.example/:username=me\n" +
			"//split.example/:_password=" + pass + "\n" +
			"//both.example/:_auth=bWU6b3RoZXI=\n//both.example/:_authToken=tok\n",
	})
	cfg := newRegistryClient(Options{Home: home, Env: envMap(nil)}).config(root, flavorNPM)
	for registry, want := range map[string]string{
		"https://before.example/": basicAuth("me", "secret"),
		"https://split.example/":  basicAuth("me", "secret"),
		"https://both.example/":   "Bearer tok",
	} {
		if got := cfg.authorization(registry); got != want {
			t.Errorf("%s: authorization = %q, want %q", registry, got, want)
		}
	}
}

// npm reads $PREFIX/etc/npmrc below the user and project files. pnpm 11 does
// not read it, and neither does bun.
func TestNpmGlobalNpmrc(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the default prefix is the node folder itself on Windows; covered by the explicit settings below")
	}
	prefix, home, root := t.TempDir(), t.TempDir(), t.TempDir()
	// npm takes the prefix from node's real path, and macOS's temp dir is
	// reached through /var -> /private/var.
	prefix, err := filepath.EvalSymlinks(prefix)
	if err != nil {
		t.Fatal(err)
	}
	writeFiles(t, prefix, map[string]string{
		"bin/node":   "",
		"etc/npmrc":  "registry=https://global.example/\n@g:registry=https://g.example/\n//global.example/:_authToken=${GLOBAL_TOKEN}\n",
		"alt/npmrc":  "registry=https://alt.example/\n",
		"pfx/npmrc":  "",
		"other/node": "",
	})
	writeFiles(t, root, map[string]string{"package.json": `{"name":"p"}`})
	env := map[string]string{"PATH": filepath.Join(prefix, "bin"), "GLOBAL_TOKEN": "g"}
	c := newRegistryClient(Options{Home: home, Env: envMap(env)})
	cfg := c.config(root, flavorNPM)
	if cfg.registry != "https://global.example/" || cfg.registryFor("@g/x") != "https://g.example/" || cfg.authorization(cfg.registry) != "Bearer g" {
		t.Errorf("global npmrc not applied: %+v", cfg)
	}
	if inputs := c.configInputs(root, flavorNPM); !containsString(inputs, filepath.Join(prefix, "etc", "npmrc")) {
		t.Errorf("inputs %q lack the global npmrc", inputs)
	}
	for _, flavor := range []string{flavorBun, flavorPnpm11, flavorYarn} {
		if got := c.config(root, flavor).registry; got != DefaultRegistry {
			t.Errorf("%s read npm's global npmrc: registry %s", flavor, got)
		}
	}
	// pnpm 10 still reads it.
	if got := c.config(root, flavorPnpm).registry; got != "https://global.example/" {
		t.Errorf("pnpm 10 registry = %s", got)
	}

	// The user .npmrc wins over it.
	writeFiles(t, home, map[string]string{".npmrc": "registry=https://user.example/\n"})
	c = newRegistryClient(Options{Home: home, Env: envMap(env)})
	if got := c.config(root, flavorNPM); got.registry != "https://user.example/" || got.registryFor("@g/x") != "https://g.example/" {
		t.Errorf("user over global: %+v", got)
	}

	// globalconfig and prefix name another file.
	env["npm_config_globalconfig"] = filepath.Join(prefix, "alt", "npmrc")
	c = newRegistryClient(Options{Home: t.TempDir(), Env: envMap(env)})
	if got := c.config(root, flavorNPM).registry; got != "https://alt.example/" {
		t.Errorf("globalconfig: registry = %s", got)
	}
	delete(env, "npm_config_globalconfig")
	writeFiles(t, root, map[string]string{".npmrc": "prefix=" + filepath.Join(prefix, "alt") + "\n"})
	if err := os.Rename(filepath.Join(prefix, "alt", "npmrc"), filepath.Join(prefix, "alt", "etc-npmrc")); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, prefix, map[string]string{"alt/etc/npmrc": "registry=https://prefixed.example/\n"})
	c = newRegistryClient(Options{Home: t.TempDir(), Env: envMap(env)})
	if got := c.config(root, flavorNPM).registry; got != "https://prefixed.example/" {
		t.Errorf("prefix from the project .npmrc: registry = %s", got)
	}
}
