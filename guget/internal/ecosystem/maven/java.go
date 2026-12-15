package maven

import (
	"context"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// A JVM project builds for one Java release: the bytecode level its
// classes target, which is also the Java a Gradle consumer asks a library
// variant to run on (org.gradle.jvm.version). guget reads it from the
// build files as written, so that u passes over a library version that
// needs a newer Java (javacheck.go). A form guget cannot read, such as a
// variable, a catalog accessor, or a convention plugin, leaves the release
// unknown, and then nothing is checked.

// javaRelease reads a Java release as Maven and Gradle write it: "17",
// "1.8" (Java 8), JavaVersion.VERSION_1_8, JvmTarget.JVM_17. It is 0 when
// text is none of these.
func javaRelease(text string) int {
	text = strings.TrimSpace(text)
	if at := strings.LastIndexAny(text, "."); at >= 0 && !isDigit(text[0]) {
		// A constant: JavaVersion.VERSION_17, JvmTarget.JVM_1_8.
		text = text[at+1:]
	}
	for _, prefix := range []string{"VERSION_", "JVM_"} {
		if rest, ok := strings.CutPrefix(text, prefix); ok {
			text = strings.ReplaceAll(rest, "_", ".")
			break
		}
	}
	text = strings.TrimSuffix(text, ".0")
	if rest, ok := strings.CutPrefix(text, "1."); ok {
		text = rest // 1.8 is Java 8
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 || n > 99 {
		return 0
	}
	return n
}

// javaPlatform is a Java release as Project.Platforms holds it: the
// number, which model.PlatformLabel shows as "java 17".
func javaPlatform(release int) []string {
	if release == 0 {
		return nil
	}
	return []string{strconv.Itoa(release)}
}

// projectJava is the Java release project builds for, from its
// Platforms; 0 when unknown.
func projectJava(project ecosystem.Project) int {
	if project.Ecosystem != ecosystem.Maven || len(project.Platforms) != 1 {
		return 0
	}
	n, err := strconv.Atoi(project.Platforms[0])
	if err != nil {
		return 0
	}
	return n
}

// compilerSettings pairs each maven-compiler-plugin parameter with the
// user property that is its default, in the order they decide the release:
// release (javac --release) wins over target, and target defaults to
// source.
var compilerSettings = [][2]string{
	{"release", "maven.compiler.release"},
	{"target", "maven.compiler.target"},
	{"source", "maven.compiler.source"},
}

// javaRelease is the Java release p compiles for: the maven-compiler-
// plugin's <release>, else maven.compiler.release, else its <target> or
// maven.compiler.target, else its <source> or maven.compiler.source,
// read through p and the parents the workspace holds, with properties
// interpolated. The plugin's configuration in <plugins> or
// <pluginManagement> wins over the property, as it does in Maven. 0 when
// none is set or the value does not read as a release. Load reads no
// parent from a repository; Assess does (remoteJavaRelease).
func (s *pomSet) javaRelease(p *pomFile) int {
	for _, setting := range compilerSettings {
		text, ok := s.compilerParam(p, setting[0])
		if !ok {
			r, found := s.property(p, setting[1])
			if !found || strings.TrimSpace(r.value) == "" {
				continue
			}
			text = r.value
		}
		return javaRelease(s.interpolate(p, text))
	}
	return 0
}

// compilerParam is the maven-compiler-plugin's configuration element name,
// from p or the nearest ancestor that configures it: in <build><plugins>,
// then in <build><pluginManagement>. ok is false when none sets it to
// anything.
func (s *pomSet) compilerParam(p *pomFile, name string) (string, bool) {
	for _, q := range s.chain(p) {
		build := q.root.child("build")
		for _, plugins := range []*xmlNode{build.child("plugins"), build.path("pluginManagement", "plugins")} {
			for _, plugin := range plugins.all("plugin") {
				if strings.TrimSpace(plugin.childText("artifactId")) != "maven-compiler-plugin" {
					continue
				}
				if group := strings.TrimSpace(plugin.childText("groupId")); group != "" && group != "org.apache.maven.plugins" {
					continue
				}
				if text := strings.TrimSpace(plugin.path("configuration").childText(name)); text != "" {
					return text, true
				}
			}
		}
	}
	return "", false
}

// javaSetting is one way a Gradle script sets the Java release, in the
// order they decide it.
type javaSetting int

const (
	// options.release of a JavaCompile task (javac --release).
	settingRelease javaSetting = iota
	// targetCompatibility, of java { } or Android's compileOptions { }.
	settingTarget
	// sourceCompatibility, which targetCompatibility defaults to.
	settingSource
	// A toolchain's languageVersion, or Kotlin's jvmToolchain(N), which
	// both default to.
	settingToolchain
	// Kotlin's jvmTarget, which the Kotlin plugin requires to match the
	// Java target.
	settingJvmTarget
	settingCount
)

// javaFound is what a script sets one javaSetting to: the releases it
// reads, and whether any assignment was not a literal.
type javaFound struct {
	seen       bool
	releases   []int
	unreadable bool
}

type javaFinds [settingCount]javaFound

// javaSettingOf names the setting a property chain assigns, or
// settingCount for none: options.release, java.targetCompatibility,
// languageVersion, jvmToolchain, compilerOptions.jvmTarget.
func javaSettingOf(chain string) javaSetting {
	last := chain[strings.LastIndex(chain, ".")+1:]
	switch last {
	case "release":
		if strings.HasSuffix(chain, "options.release") {
			return settingRelease
		}
	case "targetCompatibility":
		return settingTarget
	case "sourceCompatibility":
		return settingSource
	case "languageVersion", "jvmToolchain":
		return settingToolchain
	case "jvmTarget":
		return settingJvmTarget
	}
	return settingCount
}

// javaFinds reads every literal Java setting of the script at a token
// that keep accepts.
func (s *script) javaFinds(keep func(i int) bool) javaFinds {
	var out javaFinds
	if s == nil {
		return out
	}
	for i := 0; i < len(s.toks); i++ {
		if s.toks[i].kind != tIdent || (i > 0 && s.isPunct(i-1, ".")) || !keep(i) {
			continue
		}
		chain, j := s.identChain(i)
		call := false
		for _, suffix := range []string{".set", ".value"} {
			if trimmed, ok := strings.CutSuffix(chain, suffix); ok {
				chain, call = trimmed, true
				break
			}
		}
		setting := javaSettingOf(chain)
		if setting == settingCount {
			continue
		}
		if strings.HasSuffix(chain, "languageVersion") && !strings.Contains(chain, "toolchain.") &&
			!s.underBlock(i, "toolchain") && !s.underBlock(i, "jvmToolchain") {
			continue // Kotlin's languageVersion is the Kotlin language's
		}
		var at int
		switch {
		case !call && s.isPunct(j, "=") && !s.isPunct(j+1, "="):
			at = j + 1
		case s.isPunct(j, "("):
			at = j + 1
		case !call && j < len(s.toks) && s.toks[j].kind != tNL && s.toks[j].kind != tPunct:
			// Groovy's call without parentheses: sourceCompatibility 1.8.
			at = j
		default:
			continue // read, not set
		}
		if setting == settingToolchain && chain == "jvmToolchain" && s.isPunct(j, "(") && s.isPunct(s.skipNL(j+1), "{") {
			continue // jvmToolchain { languageVersion... }: read inside
		}
		release, readable := s.javaValue(at)
		f := &out[setting]
		f.seen = true
		if !readable {
			f.unreadable = true
		} else {
			f.releases = append(f.releases, release)
		}
		i = j - 1
	}
	return out
}

// javaValue reads the literal release at token i: 17, 1.8, "17",
// JavaVersion.VERSION_17, JvmTarget.JVM_17, JavaLanguageVersion.of(17),
// JavaVersion.toVersion("17"), possibly with .toString() after it.
// readable is false for anything else, such as a variable.
func (s *script) javaValue(i int) (release int, readable bool) {
	i = s.skipNL(i)
	if i >= len(s.toks) {
		return 0, false
	}
	t := s.toks[i]
	switch t.kind {
	case tNum:
		r := javaRelease(t.text)
		return r, r != 0
	case tStr:
		if t.interp {
			return 0, false
		}
		r := javaRelease(t.text)
		return r, r != 0
	case tIdent:
		chain, j := s.identChain(i)
		chain = strings.TrimSuffix(chain, ".toString")
		switch {
		case strings.HasSuffix(chain, "JavaLanguageVersion.of"), strings.HasSuffix(chain, "JavaVersion.toVersion"):
			if s.isPunct(j, "(") && s.isPunct(j+2, ")") {
				return s.javaValue(j + 1)
			}
			return 0, false
		case strings.HasPrefix(chain, "JavaVersion.VERSION_"), strings.HasPrefix(chain, "JvmTarget.JVM_"),
			strings.HasPrefix(chain, "VERSION_"), strings.HasPrefix(chain, "JVM_"):
			r := javaRelease(chain)
			return r, r != 0
		}
	}
	return 0, false
}

// release is the Java release the settings decide: the first setting, in
// order, that the scripts set, when every value it is set to reads (the
// lowest of them, should they differ). 0 when none is set, or the deciding
// one is not a literal.
func (f javaFinds) release() int {
	for _, found := range f {
		if !found.seen {
			continue
		}
		if found.unreadable || len(found.releases) == 0 {
			return 0
		}
		lowest := found.releases[0]
		for _, r := range found.releases[1:] {
			lowest = min(lowest, r)
		}
		return lowest
	}
	return 0
}

// gradleJavaRelease is the Java release gp builds for, read from its own
// script (less its subprojects { } blocks, which configure other
// projects) and, for a setting it does not make, from the root script's
// allprojects { } block, and its subprojects { } block for a project
// other than the root. Those blocks run before the project's own script,
// so its assignments win. 0 when unknown.
func gradleJavaRelease(b *gradleBuild, gp *gradleProject) int {
	own := gp.script.javaFinds(func(i int) bool { return !gp.script.underBlock(i, "subprojects") })
	if gp.path != ":" && b.rootScript != nil && b.rootScript != gp.script {
		root := b.rootScript
		shared := root.javaFinds(func(i int) bool {
			return root.underBlock(i, "allprojects") || root.underBlock(i, "subprojects")
		})
		for k := range own {
			if !own[k].seen {
				own[k] = shared[k]
			}
		}
	}
	return own.release()
}

// parentRelease is what Load keeps of a Maven project whose Java release
// its workspace POMs do not decide, though its parent chain leaves the
// workspace: Spring Boot's spring-boot-starter-parent sets
// maven.compiler.release from java.version. Assess reads the parents from
// the repository (remoteJavaRelease).
type parentRelease struct {
	// chain is the project's POM and the ancestors the workspace holds,
	// child first; the last one's parent is in a repository.
	chain []*pomFile
}

// parentReleaseOf is what Assess needs to read p's Java release through
// its parents in a repository, or nil when the workspace decides it or
// p's chain does not leave the workspace.
func (s *pomSet) parentReleaseOf(p *pomFile) *parentRelease {
	if s.javaRelease(p) != 0 {
		return nil
	}
	chain := s.chain(p)
	top := chain[len(chain)-1].parent
	if top == nil || top.groupID == "" || top.artifactID == "" || !isPlainVersion(top.version) {
		return nil
	}
	return &parentRelease{chain: chain}
}

func (a *Adapter) setParentRelease(manifest string, pr *parentRelease) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if pr == nil {
		delete(a.parentReleases, manifest)
		return
	}
	a.parentReleases[manifest] = pr
}

// remoteJavaRelease is project's Java release read through its parent
// POMs in a repository, as Load reads it through the workspace's: 0 when
// Load found none to read, or they do not decide it either. The first
// parent comes from the repository that lists it, which Assess asks
// anyway (lookup shares the answer), and its own parents from that
// repository alone, with the project's credentials.
func (a *Adapter) remoteJavaRelease(ctx context.Context, project ecosystem.Project) int {
	a.mu.Lock()
	pr := a.parentReleases[project.Manifest]
	a.mu.Unlock()
	if pr == nil || project.Ecosystem != ecosystem.Maven {
		return 0
	}
	top := pr.chain[len(pr.chain)-1]
	parent := ecosystem.Dependency{Name: top.parent.groupID + ":" + top.parent.artifactID, Kind: "parent", Role: ecosystem.RoleParent}
	repos := a.reposFor(parent, project, false)
	if len(repos) == 0 {
		return 0
	}
	ctx = withProxy(ctx, a.proxyFor(project))
	creds := a.credsFor(project)
	found, err := a.lookup(ctx, top.parent.groupID, top.parent.artifactID, repos, creds)
	if err != nil {
		return 0
	}
	set := newPomSet("")
	set.remote = true // parents by coordinates, never on disk
	for _, f := range pr.chain {
		set.files[f.path] = f
		set.byCoord[f.group()+":"+f.artifactID] = f
	}
	a.addParents(ctx, set, []string{found.repoOf(top.parent.version)}, creds, top, maxRemotePOMs)
	return set.javaRelease(pr.chain[0])
}
