package npm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// denoNV is a package at a version, without the peers deno names it with.
type denoNV struct{ name, version string }

func (nv denoNV) String() string { return nv.name + "@" + nv.version }

func compareDenoNV(a, b denoNV) int {
	if c := cmp.Compare(a.name, b.name); c != 0 {
		return c
	}
	av, _ := parseDenoVersion(a.version)
	bv, _ := parseDenoVersion(b.version)
	return cmp.Or(av.compare(bv), cmp.Compare(a.version, b.version))
}

type denoEntryKind int

const (
	denoDep denoEntryKind = iota
	denoPeer
	denoOptionalPeer
)

// denoEntry is one dependency of a published package.
type denoEntry struct {
	kind denoEntryKind
	key  string // the package's name for it
	name string // the package it is
	req  *denoReq
	// dep is the range of a peer that the package lists as a dependency
	// too.
	dep *denoReq
}

// asked is the range deno holds the version to.
func (e *denoEntry) asked() *denoReq {
	if e.dep != nil {
		return e.dep
	}
	return e.req
}

// denoDoc is a package's document.
type denoDoc struct {
	*packument
	allowed  func(string) bool // whether the release-age gate lets a version be taken
	versions map[string]denoVersion
	picks    map[string]string // by range, for the ones asked for
}

// denoRegistry reads packages from the registry for deno's resolution, each
// once.
type denoRegistry struct {
	fetch *lockFetcher
	docs  map[string]*denoDoc
	errs  map[string]error
	deps  map[denoNV][]denoEntry
}

func (r *denoRegistry) load(ctx context.Context, names []string) error {
	var need []string
	seen := map[string]bool{}
	for _, n := range names {
		if r.docs[n] == nil && r.errs[n] == nil && !seen[n] {
			seen[n] = true
			need = append(need, n)
		}
	}
	var mu sync.Mutex
	reg := r.fetch.reg
	return parallel(ctx, need, func(name string) error {
		doc, err := func() (*denoDoc, error) {
			if err := validatePackageName(name); err != nil {
				return nil, err
			}
			gate := reg.cfg.gateFor(name)
			doc, err := reg.c.packument(ctx, reg.cfg, reg.cfg.registryFor(name), name, gate != nil)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", name, err)
			}
			d := &denoDoc{packument: doc, allowed: gateFilter(doc, name, gate, timeNow()), versions: map[string]denoVersion{}, picks: map[string]string{}}
			for v := range doc.Versions {
				if parsed, ok := parseDenoVersion(v); ok {
					d.versions[v] = parsed
				}
			}
			return d, nil
		}()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			r.errs[name] = err
		} else {
			r.docs[name] = doc
		}
		return nil
	})
}

// doc is a package's document, asked for before.
func (r *denoRegistry) doc(name string) (*denoDoc, error) {
	if d := r.docs[name]; d != nil {
		return d, nil
	}
	if err := r.errs[name]; err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%s was not asked for", name)
}

// missing reports a package the registry does not have.
func (r *denoRegistry) missing(name string) bool {
	var fe *fetch.Error
	return errors.As(r.errs[name], &fe) && fe.StatusCode == http.StatusNotFound
}

// tagged is the version of a dist-tag, unless the release-age gate holds
// it back.
func (d *denoDoc) tagged(tag string) (string, bool) {
	v := d.DistTags[tag]
	_, ok := d.versions[v]
	return v, ok && d.allowed(v)
}

// satisfies reports whether req allows version.
func (d *denoDoc) satisfies(req *denoReq, version denoVersion) (bool, error) {
	if req.tag == "" {
		return req.allows(version), nil
	}
	v, ok := d.tagged(req.tag)
	if !ok {
		return false, fmt.Errorf("%s has no version tagged %s", d.Name, req.tag)
	}
	return d.versions[v].compare(version) == 0, nil
}

// pick is the version deno takes for req from the registry.
func (d *denoDoc) pick(req *denoReq) (string, error) {
	if v, ok := d.picks[req.key]; ok {
		return v, nil
	}
	newest := func(allows func(denoVersion) bool) string {
		best := ""
		for v, parsed := range d.versions {
			if !allows(parsed) || !d.allowed(v) {
				continue
			}
			if best == "" || cmp.Or(parsed.compare(d.versions[best]), cmp.Compare(v, best)) > 0 {
				best = v
			}
		}
		return best
	}
	upTo := func(tag string) string {
		top, ok := d.versions[d.DistTags[tag]]
		if !ok {
			return ""
		}
		req := denoReq{spans: []denoSpan{{end: atLeast(top)}}}
		return newest(req.allows)
	}
	every := req.tag == "" && len(req.spans) == 1 && !req.spans[0].start.set && !req.spans[0].end.set
	found := ""
	latest, hasLatest := d.versions[d.DistTags["latest"]]
	switch {
	case req.tag != "":
		v, ok := d.tagged(req.tag)
		if !ok {
			v = upTo(req.tag)
		}
		found = v
	case hasLatest && d.Name != "@types/node" && (every || req.allows(latest)):
		v, ok := d.tagged("latest")
		if !ok {
			if v = newest(req.allows); v == "" && every {
				v = upTo("latest")
			}
		}
		found = v
	default:
		found = newest(req.allows)
	}
	if found == "" {
		return "", fmt.Errorf("no version of %s matches %q", d.Name, req.raw)
	}
	d.picks[req.key] = found
	return found, nil
}

// entries are a version's dependencies. Its document is asked for already.
func (r *denoRegistry) entries(nv denoNV) ([]denoEntry, error) {
	if e, ok := r.deps[nv]; ok {
		return e, nil
	}
	doc, err := r.doc(nv.name)
	if err != nil {
		return nil, err
	}
	meta, ok := doc.Versions[nv.version]
	if !ok {
		return nil, refuse("%s is no longer in the registry", nv)
	}
	e, err := denoEntries(nv, meta)
	if err != nil {
		return nil, err
	}
	r.deps[nv] = e
	return e, nil
}

// denoEntries are a published version's dependencies in the order deno
// takes them: by package, and for one package by range from the last.
func denoEntries(nv denoNV, meta packumentVersion) ([]denoEntry, error) {
	parse := func(key, value string, kind denoEntryKind) (denoEntry, bool, error) {
		name, rng := key, value
		if rest, ok := strings.CutPrefix(value, "npm:"); ok {
			name, rng = rest, "*"
			if at := strings.LastIndex(rest, "@"); at > 0 {
				name, rng = rest[:at], rest[at+1:]
			}
		}
		if strings.HasPrefix(rng, "file:") || strings.HasPrefix(rng, "link:") {
			return denoEntry{}, false, nil // deno passes over it
		}
		req, ok := parseDenoReq(rng)
		if !ok || validatePackageName(name) != nil {
			return denoEntry{}, false, refuse("%s needs %s@%s, which guget does not resolve for deno", nv, key, value)
		}
		return denoEntry{kind: kind, key: key, name: name, req: req}, true, nil
	}
	deps := map[string]string{}
	maps.Copy(deps, meta.OptionalDependencies.strings())
	maps.Copy(deps, meta.Dependencies.strings())
	for _, field := range []json.RawMessage{meta.BundleDependencies, meta.BundledDependencies} {
		var bundled []string
		if json.Unmarshal(field, &bundled) == nil && len(bundled) > 0 {
			for _, n := range bundled {
				delete(deps, n)
			}
			break
		}
	}
	entries := map[string]denoEntry{}
	for key, value := range meta.PeerDependencies.strings() {
		kind := denoPeer
		if meta.PeerDependenciesMeta[key].Optional {
			kind = denoOptionalPeer
		}
		e, ok, err := parse(key, value, kind)
		if err != nil {
			return nil, err
		}
		if ok {
			entries[key] = e
		}
	}
	for key, value := range deps {
		e, ok, err := parse(key, value, denoDep)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if peer, both := entries[key]; both {
			peer.dep = e.req
			e = peer
		}
		entries[key] = e
	}
	out := make([]denoEntry, 0, len(entries))
	for _, key := range slices.Sorted(maps.Keys(entries)) {
		out = append(out, entries[key])
	}
	slices.SortStableFunc(out, func(a, b denoEntry) int {
		return cmp.Or(cmp.Compare(a.name, b.name), cmp.Compare(b.req.raw, a.req.raw))
	})
	return out, nil
}

// deprecated reports whether deno locks a version as deprecated: the
// registry has a text for it, an empty one too.
func (v packumentVersion) denoDeprecated() bool {
	var text *string
	return json.Unmarshal(v.Deprecated, &text) == nil && text != nil
}
