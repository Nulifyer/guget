package arbor

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// Registry is where the builder gets packages: the versions a package
// has, then the full manifest of the one it picks.
type Registry interface {
	// Packument lists name's versions with its dist-tags.
	Packument(ctx context.Context, name string) (*Packument, error)
	// Manifest is the full manifest of name at version, as the
	// registry's full document lists it under versions.
	Manifest(ctx context.Context, name, version string) (*Object, error)
}

// Packument is what picking a version needs of a package document.
type Packument struct {
	DistTags map[string]string
	Versions []PackumentVersion
}

// PackumentVersion is one published version.
type PackumentVersion struct {
	Version    string
	Deprecated bool
	// Hidden marks a version a release-age gate holds back: npm's before
	// setting leaves it out.
	Hidden bool
}

// pick is npm-pick-manifest's choice for spec (a range or tag) among
// doc's versions: the latest dist-tag when the range allows it and it is
// not deprecated, else the newest version the range allows, a deprecated
// one only when nothing else fits. npm also passes over versions whose
// engines rule out the Node.js it runs on; guget runs none, so it does
// not.
func pick(doc *Packument, p parsedSpec) (string, bool) {
	if p.kind == specTag {
		v, ok := doc.DistTags[p.fetch]
		if !ok {
			return "", false
		}
		for _, pv := range doc.Versions {
			if pv.Version == v && !pv.Hidden {
				return v, true
			}
		}
		// A tag on a version the gate holds back falls to the newest
		// version up to it, as pick-manifest does with before.
		return pick(doc, parsedSpec{kind: specRange, name: p.name, fetch: "<=" + v})
	}
	r, err := looseRange(p.fetch)
	if err != nil {
		return "", false
	}
	fits := func(pv PackumentVersion) bool {
		if pv.Hidden {
			return false
		}
		v, err := npmsemver.Parse(pv.Version)
		return err == nil && r.Satisfies(v)
	}
	if latest := doc.DistTags["latest"]; latest != "" {
		for _, pv := range doc.Versions {
			if pv.Version == latest && !pv.Deprecated && (p.fetch == "*" || fits(pv)) && !pv.Hidden {
				return latest, true
			}
		}
	}
	best, bestLive := "", ""
	for _, pv := range doc.Versions {
		if !fits(pv) {
			continue
		}
		if best == "" || versionCompare(pv.Version, best) > 0 {
			best = pv.Version
		}
		if !pv.Deprecated && (bestLive == "" || versionCompare(pv.Version, bestLive) > 0) {
			bestLive = pv.Version
		}
	}
	if bestLive != "" {
		return bestLive, true
	}
	return best, best != ""
}

// normalize is the part of @npmcli/package-json's normalize that npm
// applies to a manifest before the lockfile reads it: the
// bundledDependencies typo, bundleDependencies true or false, an optional
// dependency listed again under dependencies, a funding URL string, and
// bin in its object form.
func normalize(pkg *Object) {
	if pkg.Has("bundledDependencies") {
		if !pkg.Has("bundleDependencies") {
			pkg.Set("bundleDependencies", pkg.Get("bundledDependencies"))
		}
		pkg.Delete("bundledDependencies")
	}
	switch bd := pkg.Get("bundleDependencies").(type) {
	case bool:
		if bd {
			keys := []any{}
			for _, k := range pkg.Obj("dependencies").Keys() {
				keys = append(keys, k)
			}
			pkg.Set("bundleDependencies", keys)
		} else {
			pkg.Set("bundleDependencies", []any{})
		}
	case *Object:
		keys := []any{}
		for _, k := range bd.Keys() {
			keys = append(keys, k)
		}
		pkg.Set("bundleDependencies", keys)
	case []any:
	case nil:
		pkg.Delete("bundleDependencies")
	default:
		pkg.Delete("bundleDependencies")
	}
	if deps, opt := pkg.Obj("dependencies"), pkg.Obj("optionalDependencies"); deps != nil && opt != nil {
		for _, name := range opt.Keys() {
			deps.Delete(name)
		}
		if deps.Len() == 0 {
			pkg.Delete("dependencies")
		}
	}
	if scripts, ok := pkg.Get("scripts").(*Object); ok {
		for _, k := range append([]string(nil), scripts.Keys()...) {
			if _, ok := scripts.Get(k).(string); !ok {
				scripts.Delete(k)
			}
		}
	} else if pkg.Has("scripts") {
		pkg.Delete("scripts")
	}
	if f, ok := pkg.Get("funding").(string); ok && f != "" {
		o := NewObject()
		o.Set("url", f)
		pkg.Set("funding", o)
	}
	normalizeBin(pkg)
}

// normalizeBin is npm-normalize-package-bin.
func normalizeBin(pkg *Object) {
	var bins *Object
	switch b := pkg.Get("bin").(type) {
	case string:
		name := pkg.String("name")
		if name == "" || b == "" {
			pkg.Delete("bin")
			return
		}
		bins = NewObject()
		bins.Set(name, b)
	case []any:
		bins = NewObject()
		for _, x := range b {
			if s, ok := x.(string); ok {
				bins.Set(path.Base(s), s)
			}
		}
	case *Object:
		bins = b
	default:
		pkg.Delete("bin")
		return
	}
	clean := NewObject()
	for _, k := range bins.Keys() {
		target, ok := bins.Get(k).(string)
		if !ok {
			continue
		}
		base := strings.TrimPrefix(path.Join("/", path.Base(strings.NewReplacer(`\`, "/", ":", "/").Replace(k))), "/")
		t := strings.TrimPrefix(path.Join("/", strings.ReplaceAll(target, `\`, "/")), "/")
		if base == "" || t == "" {
			continue
		}
		clean.Set(base, t)
	}
	if clean.Len() == 0 {
		pkg.Delete("bin")
		return
	}
	pkg.Set("bin", clean)
}

// distOf is the tarball URL and integrity of a registry manifest: its
// dist.integrity, or the sha1 of dist.shasum for an old publish.
func distOf(mani *Object) (resolved, integrity string, err error) {
	dist := mani.Obj("dist")
	resolved = dist.String("tarball")
	integrity = dist.String("integrity")
	if integrity == "" && dist.String("shasum") != "" {
		sum, err := hex.DecodeString(dist.String("shasum"))
		if err != nil {
			return "", "", fmt.Errorf("unreadable shasum %q", dist.String("shasum"))
		}
		integrity = "sha1-" + base64.StdEncoding.EncodeToString(sum)
	}
	if resolved == "" {
		return "", "", fmt.Errorf("the registry gives no tarball")
	}
	return resolved, integrity, nil
}

// PickVersion is npm-pick-manifest's choice for rng, a version range or a
// dist-tag, among doc's versions.
func PickVersion(doc *Packument, rng string) (string, bool) {
	kind := specTag
	if _, err := looseRange(rng); err == nil {
		kind = specRange
	}
	return pick(doc, parsedSpec{kind: kind, fetch: rng})
}
