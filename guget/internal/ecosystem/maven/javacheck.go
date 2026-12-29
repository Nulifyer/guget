package maven

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/updates"
)

// A library version built with Gradle publishes Gradle Module Metadata (a
// .module file beside its POM) whose variants name the Java they need in
// the org.gradle.jvm.version attribute: Gradle refuses a variant that
// needs a newer Java than the consumer's release. guget reads it for the
// versions u considers, so that u passes over one the project's Java
// release cannot use, as it does for target frameworks, engines.node,
// requires-python, rust-version, and the go line. A version with no
// .module, or none that names a Java version, is judged by its jar's
// classes instead (jarjava.go). One whose jar cannot tell either is not
// checked: u offers it, as npm's u offers a version with no engines field.

// maxJavaProbes bounds the versions read for one dependency.
const maxJavaProbes = 24

// javaNeed is what one version's metadata says about Java.
type javaNeed struct {
	// java is the lowest Java a JVM consumer's variant needs, else the
	// Java its jar's classes were compiled for; 0 when the version is not
	// checked (neither tells).
	java int
	// failed is set when the .module or the jar could not be fetched: the
	// version is then Unchecked, which u does not offer.
	failed bool
}

// javaProbe is what Assess learns about one artifact's Java needs, each
// version's from the repository that lists it.
type javaProbe struct {
	from  listing
	cred  func(repo string) *credential
	group string
	art   string

	mu    sync.Mutex
	needs map[string]javaNeed
	// unchecked holds, for each Java release, the versions a probe passed
	// over between two that need a newer Java: Unchecked, never fetched.
	unchecked map[int]map[string]bool
}

func newJavaProbe(from listing, cred func(repo string) *credential, group, artifact string) *javaProbe {
	return &javaProbe{from: from, cred: cred, group: group, art: artifact, needs: map[string]javaNeed{}, unchecked: map[int]map[string]bool{}}
}

// javaChecked reports whether dep's versions are judged against the
// project's Java release: a library the project builds or runs with.
// Plugins, annotation processors, BOMs, and parent POMs run on the build's
// JDK or carry no code, so their Java needs are not the release's.
func javaChecked(dep ecosystem.Dependency) bool {
	if !strings.Contains(dep.Name, ":") {
		return false // a Gradle plugin
	}
	switch dep.Role {
	case ecosystem.RoleBuild, ecosystem.RolePlatform, ecosystem.RoleParent:
		return false
	}
	return true
}

// need is version's Java need, fetching its .module once, and its jar
// when the .module does not tell.
func (p *javaProbe) need(ctx context.Context, a *Adapter, version string) javaNeed {
	p.mu.Lock()
	n, ok := p.needs[version]
	p.mu.Unlock()
	if ok {
		return n
	}
	g := gav{p.group, p.art, version}
	repo := p.from.repoOf(version)
	cred := p.cred(repo)
	java, err := a.moduleJava(ctx, repo, cred, g)
	if err == nil && java == 0 {
		// No .module, or none naming a Java version: the jar's classes
		// say which Java they were compiled for.
		java, err = a.jarJava(ctx, repo, cred, g)
	}
	n = javaNeed{java: java, failed: err != nil}
	if ctx.Err() != nil {
		return n // not kept: the next Assess asks again
	}
	p.mu.Lock()
	p.needs[version] = n
	p.mu.Unlock()
	return n
}

// moduleJava is the Java g needs, from its .module in repo: the lowest
// org.gradle.jvm.version of the variants a JVM consumer would take
// (javaVariants). For Kotlin Multiplatform, whose root module points its
// JVM variants at another module (available-at), that module is read
// instead. 0 when it has no .module or no such variant names a version.
func (a *Adapter) moduleJava(ctx context.Context, repo string, cred *credential, g gav) (int, error) {
	f, err := a.moduleFile(ctx, repo, cred, g)
	if err != nil || f == nil {
		return 0, err
	}
	java, elsewhere := javaVariants(f)
	if java == 0 && elsewhere != nil && (elsewhere.Group != g.group || elsewhere.Module != g.artifact) {
		f, err = a.moduleFile(ctx, repo, cred, gav{elsewhere.Group, elsewhere.Module, elsewhere.Version})
		if err != nil || f == nil {
			return 0, err
		}
		java, _ = javaVariants(f)
	}
	return java, nil
}

// javaVariants is the lowest org.gradle.jvm.version of f's variants that
// a standard JVM consumer can take: libraries (no other category), for the
// API or the runtime, for no Kotlin platform or the jvm one, and not for
// Android. 0 when none names one; elsewhere is then the module a JVM
// variant is available at, if any.
func javaVariants(f *gmmFile) (java int, elsewhere *gmmAvailableAt) {
	for _, v := range f.Variants {
		if category := attr(v.Attributes, "org.gradle.category"); category != "" && category != "library" {
			continue
		}
		if usage := attr(v.Attributes, "org.gradle.usage"); usage != "" && !strings.HasPrefix(usage, "java-api") && !strings.HasPrefix(usage, "java-runtime") {
			continue
		}
		platform := attr(v.Attributes, "org.jetbrains.kotlin.platform.type")
		if platform != "" && platform != "jvm" {
			continue
		}
		if env := attr(v.Attributes, "org.gradle.jvm.environment"); env != "" && env != "standard-jvm" {
			continue
		}
		n := jvmVersionAttr(v.Attributes["org.gradle.jvm.version"])
		if n == 0 {
			if v.AvailableAt != nil && platform == "jvm" && elsewhere == nil {
				elsewhere = v.AvailableAt
			}
			continue
		}
		if java == 0 || n < java {
			java = n
		}
	}
	if java != 0 {
		elsewhere = nil
	}
	return java, elsewhere
}

// jvmVersionAttr reads org.gradle.jvm.version, a JSON number (17) or, from
// some publishers, a string ("17").
func jvmVersionAttr(v any) int {
	switch x := v.(type) {
	case float64:
		if x >= 1 && x == float64(int(x)) {
			return int(x)
		}
	case string:
		return javaRelease(x)
	}
	return 0
}

// probe reads the Java needs of the versions u would take for dep on a
// project building for release, newest first, until one fits. list is the
// versions as Assess reports them, newest first.
//
// The versions newer than dep's are searched by halves: Java needs only
// grow from one version to the next, so the newest version that fits is
// found in a handful of reads, not one per version. The versions passed
// over between two that need a newer Java are not read; they are
// Unchecked, so u does not offer them. Then u's own choice, inside a hold
// and past it, and the latest stable version are read too when they were
// not, so that every
// version the offer names is checked.
func (p *javaProbe) probe(ctx context.Context, a *Adapter, list []ecosystem.PublishedVersion, dep ecosystem.Dependency, release int) {
	current := dep.Resolved
	if current == "" {
		current = Versioning{}.Floor(dep.EffectiveSpec)
	}
	following := current != "" && isPrerelease(current)
	var candidates []string
	for _, pv := range list {
		if pv.Unlisted || (pv.Prerelease && !following) || strings.HasSuffix(pv.Version, "-SNAPSHOT") {
			continue
		}
		if current != "" && compareVersions(pv.Version, current) <= 0 {
			break
		}
		candidates = append(candidates, pv.Version)
	}
	reads := 0
	fits := func(i int) bool {
		reads++
		n := p.need(ctx, a, candidates[i])
		return !n.failed && n.java <= release
	}
	if len(candidates) == 0 || ctx.Err() != nil {
		return
	}
	first := 0 // the newest candidate that fits; len(candidates) for none
	if !fits(0) {
		lo, hi := 1, len(candidates)
		for lo < hi && reads < maxJavaProbes && ctx.Err() == nil {
			mid := (lo + hi) / 2
			if fits(mid) {
				hi = mid
			} else {
				lo = mid + 1
			}
		}
		first = hi // when the reads ran out, what is left is unchecked
	}
	p.mu.Lock()
	skipped := p.unchecked[release]
	if skipped == nil {
		skipped = map[string]bool{}
		p.unchecked[release] = skipped
	}
	for _, v := range candidates[:min(first, len(candidates))] {
		if _, read := p.needs[v]; !read {
			skipped[v] = true
		}
	}
	p.mu.Unlock()
	// What the offer names: the search assumed Java needs only grow, and
	// a hold or a spec may keep u on a version it did not read.
	floor := updates.Floor{Version: current, Spec: dep.EffectiveSpec, Pinned: dep.Pinned, Held: dep.Held, Constraints: dep.Constraints}
	for reads < maxJavaProbes && ctx.Err() == nil {
		marked := p.withJava(list, release)
		o := updates.Choose(updates.Input{V: Versioning{}, Versions: marked, Floors: []updates.Floor{floor}, PastSpec: true}, updates.CompatibleStable)
		var unread []string
		for _, v := range []string{o.Update, o.Unheld, o.Latest} {
			if v == "" || slices.Contains(unread, v) {
				continue
			}
			p.mu.Lock()
			_, read := p.needs[v]
			p.mu.Unlock()
			if !read && (current == "" || compareVersions(v, current) > 0) {
				unread = append(unread, v)
			}
		}
		if len(unread) == 0 {
			return
		}
		for _, v := range unread {
			reads++
			p.need(ctx, a, v)
		}
	}
}

// AssessAdd judges info's versions against the project's Java release as
// Assess does for a dependency the project has, reading the metadata of as
// few versions (probe). A kind whose Java needs are not the release's, such
// as an annotation processor or a BOM, is left unjudged (javaChecked).
func (a *Adapter) AssessAdd(ctx context.Context, project ecosystem.Project, name, kind string, info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	dep := ecosystem.Dependency{Name: name, Kind: kind, Role: mavenRole(kind)}
	if project.Tool == "gradle" {
		dep.Role = gradleRole(kind)
	}
	return a.assessJava(ctx, project, dep, info)
}

// assessJava is info's versions judged against the project's Java release for
// dep, from the metadata probe reads.
func (a *Adapter) assessJava(ctx context.Context, project ecosystem.Project, dep ecosystem.Dependency, info ecosystem.PackageInfo) []ecosystem.PublishedVersion {
	if !javaChecked(dep) || len(info.Versions) == 0 {
		return info.Versions
	}
	ctx = withProxy(ctx, a.proxyFor(project))
	release := projectJava(project)
	if release == 0 {
		release = a.remoteJavaRelease(ctx, project)
	}
	if release == 0 {
		return info.Versions
	}
	group, artifact, repos, err := a.packageRepos(project, dep.Name)
	if err != nil {
		return info.Versions
	}
	creds := a.credsFor(project)
	found, err := a.lookup(ctx, group, artifact, repos, creds)
	if err != nil {
		return info.Versions
	}
	java := newJavaProbe(found, func(repo string) *credential { return a.credIn(creds, repo) }, group, artifact)
	java.probe(ctx, a, keepFlavour(info.Versions, flavour(dep.Resolved)), dep, release)
	return java.withJava(info.Versions, release)
}

// withJava is list with each version's Compat judged against release, as
// far as the probes read: Incompatible, with the reason, for a version
// that needs a newer Java; Compatible for one that names a Java it fits;
// Unchecked for one whose .module or jar could not be fetched or that a
// probe passed over; CompatUnknown otherwise, which u offers. It returns
// list itself when nothing is marked.
func (p *javaProbe) withJava(list []ecosystem.PublishedVersion, release int) []ecosystem.PublishedVersion {
	p.mu.Lock()
	defer p.mu.Unlock()
	skipped := p.unchecked[release]
	var out []ecosystem.PublishedVersion
	for i, pv := range list {
		n, read := p.needs[pv.Version]
		compat, reason := ecosystem.CompatUnknown, ""
		switch {
		case read && n.failed:
			compat = ecosystem.Unchecked
		case read && n.java > release:
			compat = ecosystem.Incompatible
			reason = fmt.Sprintf("%s needs Java %d, but this project builds for Java %d.", pv.Version, n.java, release)
		case read && n.java > 0:
			compat = ecosystem.Compatible
		case !read && skipped[pv.Version]:
			compat = ecosystem.Unchecked
		}
		if compat == ecosystem.CompatUnknown {
			continue
		}
		if out == nil {
			out = slices.Clone(list)
		}
		out[i].Compat = compat
		if reason != "" && out[i].Reason == "" {
			out[i].Reason = reason
		}
	}
	if out == nil {
		return list
	}
	return out
}
