package cargo

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
)

// lsCrate is one version a lockfile scenario's registry publishes,
// written "name version [late] [yanked] [links=x] [rust=1.70]": a late
// version is published only after the scenario's first lockfile is
// written.
type lsCrate struct {
	name, vers, links, rust string
	late, yanked            bool
	// yankedLate is yanked once the late versions are out.
	yankedLate bool
	deps       []lsDep
	features   map[string][]string
}

// lsDep is "name req [opt] [nodef] [dev|build] [target=X] [feat=a,b]
// [pkg=real] [reg=alt]".
type lsDep struct {
	name, req, kind, target, pkg, registry string
	optional, noDefault                    bool
	features                               []string
}

func crate(spec string, deps ...string) lsCrate {
	f := strings.Fields(spec)
	c := lsCrate{name: f[0], vers: f[1]}
	for _, w := range f[2:] {
		switch {
		case w == "late":
			c.late = true
		case w == "yanked":
			c.yanked = true
		case w == "yankedlate":
			c.yankedLate = true
		case strings.HasPrefix(w, "links="):
			c.links = strings.TrimPrefix(w, "links=")
		case strings.HasPrefix(w, "rust="):
			c.rust = strings.TrimPrefix(w, "rust=")
		default:
			panic("crate spec " + spec)
		}
	}
	for _, d := range deps {
		c.deps = append(c.deps, parseLsDep(d))
	}
	return c
}

func (c lsCrate) with(features map[string][]string) lsCrate {
	c.features = features
	return c
}

func parseLsDep(spec string) lsDep {
	f := strings.Fields(spec)
	d := lsDep{name: f[0], req: f[1]}
	for _, w := range f[2:] {
		switch {
		case w == "opt":
			d.optional = true
		case w == "nodef":
			d.noDefault = true
		case w == "dev" || w == "build":
			d.kind = w
		case strings.HasPrefix(w, "target="):
			d.target = strings.TrimPrefix(w, "target=")
		case strings.HasPrefix(w, "feat="):
			d.features = strings.Split(strings.TrimPrefix(w, "feat="), ",")
		case strings.HasPrefix(w, "pkg="):
			d.pkg = strings.TrimPrefix(w, "pkg=")
		case strings.HasPrefix(w, "reg="):
			d.registry = strings.TrimPrefix(w, "reg=")
		default:
			panic("dep spec " + spec)
		}
	}
	return d
}

// lsRegistry serves scenario crates as sparse indexes: crates.io's
// replacement at /, the alternate registry at /alt/. Late versions show
// once late is set.
type lsRegistry struct {
	base       string
	main, alt  []lsCrate
	late       atomic.Bool
	srv        *http.Server
	requests   atomic.Int64
	altPrefix  string
	cratesBase string
}

func serveLsRegistry(t *testing.T, main, alt []lsCrate) *lsRegistry {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &lsRegistry{base: "http://" + ln.Addr().String() + "/", main: main, alt: alt}
	r.srv = &http.Server{Handler: http.HandlerFunc(r.serve)}
	go r.srv.Serve(ln)
	t.Cleanup(func() { r.srv.Close() })
	return r
}

// altIndex is the alternate registry's index URL as Cargo's
// configuration names it.
func (r *lsRegistry) altIndex() string { return "sparse+" + r.base + "alt/" }

func (r *lsRegistry) serve(w http.ResponseWriter, req *http.Request) {
	r.requests.Add(1)
	path := strings.TrimPrefix(req.URL.Path, "/")
	crates, base := r.main, r.base
	if rest, ok := strings.CutPrefix(path, "alt/"); ok {
		path, crates, base = rest, r.alt, r.base+"alt/"
	}
	if path == "config.json" {
		json.NewEncoder(w).Encode(map[string]string{"dl": base + "dl/{crate}/{version}", "api": base})
		return
	}
	var b strings.Builder
	for _, c := range crates {
		if indexPath(c.name) != path || c.late && !r.late.Load() {
			continue
		}
		b.Write(r.line(c))
		b.WriteByte('\n')
	}
	if b.Len() == 0 {
		http.NotFound(w, req)
		return
	}
	w.Write([]byte(b.String()))
}

func lsChecksum(name, vers string) string {
	sum := sha256.Sum256([]byte(name + " " + vers))
	return hex.EncodeToString(sum[:])
}

func (r *lsRegistry) line(c lsCrate) []byte {
	deps := []map[string]any{}
	for _, d := range c.deps {
		kind := d.kind
		if kind == "" {
			kind = "normal"
		}
		entry := map[string]any{"name": d.name, "req": d.req, "features": append([]string{}, d.features...), "optional": d.optional,
			"default_features": !d.noDefault, "target": nil, "kind": kind}
		if d.target != "" {
			entry["target"] = d.target
		}
		if d.pkg != "" {
			entry["name"], entry["package"] = d.pkg, d.name
			entry["name"] = d.name
			entry["package"] = d.pkg
		}
		switch d.registry {
		case "":
		case "crates-io":
			entry["registry"] = "https://github.com/rust-lang/crates.io-index"
		case "alt":
			entry["registry"] = r.altIndex()
		}
		deps = append(deps, entry)
	}
	features := map[string][]string{}
	features2 := map[string][]string{}
	names := make([]string, 0, len(c.features))
	for k := range c.features {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := c.features[k]
		modern := false
		for _, s := range v {
			if strings.HasPrefix(s, "dep:") || strings.Contains(s, "?/") {
				modern = true
			}
		}
		if modern {
			features2[k] = v
		} else {
			features[k] = append([]string{}, v...)
		}
	}
	entry := map[string]any{"name": c.name, "vers": c.vers, "deps": deps, "cksum": lsChecksum(c.name, c.vers),
		"features": features, "yanked": c.yanked || c.yankedLate && r.late.Load()}
	if len(features2) > 0 {
		entry["features2"] = features2
		entry["v"] = 2
	}
	if c.links != "" {
		entry["links"] = c.links
	}
	if c.rust != "" {
		entry["rust_version"] = c.rust
	}
	line, _ := json.Marshal(entry)
	return line
}

// cargoConfig is the Cargo configuration that sends crates.io to the
// registry and names the alternate registry alt.
func (r *lsRegistry) cargoConfig() string {
	return "[source.crates-io]\nreplace-with = \"fake\"\n\n[source.fake]\nregistry = \"sparse+" + r.base + "\"\n\n" +
		"[registries.alt]\nindex = \"" + r.altIndex() + "\"\n\n[net]\nretry = 0\n"
}

// writeLockTree writes files under dir, with an empty src/lib.rs for every
// package so that Cargo accepts it.
func writeLockTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(name) == "Cargo.toml" && strings.Contains(body, "[package]") {
			lib := filepath.Join(filepath.Dir(path), "src", "lib.rs")
			os.MkdirAll(filepath.Dir(lib), 0o755)
			os.WriteFile(lib, nil, 0o644)
		}
	}
}

// registryPlaceholder stands for the registry's address in recorded
// lockfiles, which name the alternate registry by URL.
const registryPlaceholder = "http://REGISTRY/"
