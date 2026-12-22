package arbor

import (
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// specKind is what npm-package-arg makes of a dependency spec.
type specKind int

const (
	specRange specKind = iota // a version or range, "*" included
	specTag                   // a dist-tag
	specDirectory
	specFile // a tarball on disk
	specGit
	specRemote // a tarball URL
)

// parsedSpec is a dependency spec: its kind, the registry package it
// names (an alias's target, else the dependency's name), and the range or
// tag.
type parsedSpec struct {
	kind  specKind
	name  string
	fetch string
	alias bool
}

var (
	gitPrefix  = regexp.MustCompile(`^(git\+|git://|github:|gitlab:|bitbucket:|gist:)`)
	shorthand  = regexp.MustCompile(`^[^@/\s:]+/[^/\s:]+(#.*)?$`)
	urlPrefix  = regexp.MustCompile(`^https?://`)
	filePrefix = regexp.MustCompile(`^(file:|link:|\.|~/|/|\\|[a-zA-Z]:)`)
	tarballExt = regexp.MustCompile(`\.(tgz|tar\.gz|tar)$`)
)

func parseSpec(name, spec string) parsedSpec {
	key := specKey{name, spec}
	if v, ok := parsedSpecs.Load(key); ok {
		return v.(parsedSpec)
	}
	p := readSpec(name, spec)
	parsedSpecs.Store(key, p)
	return p
}

type specKey struct{ name, spec string }

// parsedSpecs are the specs a build reads, which it reads again on every
// check of an edge.
var parsedSpecs sync.Map

func readSpec(name, spec string) parsedSpec {
	spec = strings.TrimSpace(spec)
	if rest, ok := strings.CutPrefix(spec, "npm:"); ok {
		target, rng := rest, ""
		if i := strings.LastIndex(rest, "@"); i > 0 {
			target, rng = rest[:i], rest[i+1:]
		}
		p := parseSpec(target, rng)
		if p.kind == specRange || p.kind == specTag {
			p.alias = true
			return p
		}
		return parsedSpec{kind: specRemote, name: target, fetch: spec}
	}
	switch {
	case spec == "":
		return parsedSpec{kind: specRange, name: name, fetch: "*"}
	case filePrefix.MatchString(spec):
		if tarballExt.MatchString(spec) {
			return parsedSpec{kind: specFile, name: name, fetch: spec}
		}
		return parsedSpec{kind: specDirectory, name: name, fetch: spec}
	case gitPrefix.MatchString(spec), shorthand.MatchString(spec) && !strings.Contains(spec, " "):
		return parsedSpec{kind: specGit, name: name, fetch: spec}
	case urlPrefix.MatchString(spec):
		if strings.Contains(spec, ".git") || strings.Contains(spec, "#") {
			return parsedSpec{kind: specGit, name: name, fetch: spec}
		}
		return parsedSpec{kind: specRemote, name: name, fetch: spec}
	}
	if _, err := looseRange(spec); err == nil {
		return parsedSpec{kind: specRange, name: name, fetch: spec}
	}
	if url.PathEscape(spec) == spec {
		return parsedSpec{kind: specTag, name: name, fetch: spec}
	}
	return parsedSpec{kind: specRemote, name: name, fetch: spec}
}

// registrySpec reports whether a spec resolves from a registry.
func (p parsedSpec) registry() bool { return p.kind == specRange || p.kind == specTag }

// depValid is Arborist's depValid: whether child meets spec, asked by
// requestor. An alias (npm:name@range) is met by its range alone: npm
// does not compare the package's name.
func depValid(child *Node, spec string, requestor *Node) bool {
	p := parseSpec(child.Name, spec)
	switch p.kind {
	case specRange:
		if p.fetch == "*" {
			return true
		}
		v, err := npmsemver.Parse(child.Version())
		if err != nil {
			return false
		}
		r, err := looseRange(p.fetch)
		return err == nil && r.Satisfies(v)
	case specTag:
		return strings.HasPrefix(child.Resolved, "https://") || strings.HasPrefix(child.Resolved, "http://")
	case specDirectory:
		if !child.Link || child.Target == nil {
			return false
		}
		dir := strings.TrimPrefix(strings.TrimPrefix(p.fetch, "file:"), "link:")
		base := requestor.Location()
		want := path.Clean(path.Join(base, dir))
		return child.Target.Location() == want
	}
	// Git, tarball, and remote specs: what the lockfile resolved stands.
	return true
}

type parsedRange struct {
	r   npmsemver.Range
	err error
}

// The ranges a build parses, which it asks for again on every check.
var looseRanges, strictRanges sync.Map

// looseRange is npmsemver.ParseRangeLoose, remembered.
func looseRange(s string) (npmsemver.Range, error) {
	return cachedRange(&looseRanges, s, npmsemver.ParseRangeLoose)
}

// strictRange is npmsemver.ParseRange, remembered.
func strictRange(s string) (npmsemver.Range, error) {
	return cachedRange(&strictRanges, s, npmsemver.ParseRange)
}

func cachedRange(m *sync.Map, s string, parse func(string) (npmsemver.Range, error)) (npmsemver.Range, error) {
	if v, ok := m.Load(s); ok {
		p := v.(parsedRange)
		return p.r, p.err
	}
	r, err := parse(s)
	m.Store(s, parsedRange{r, err})
	return r, err
}
