package maven

import (
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var (
	_ ecosystem.Adapter  = (*Adapter)(nil)
	_ ecosystem.Restorer = (*Adapter)(nil)
)

func (a *Adapter) Info() ecosystem.Info {
	return ecosystem.Info{
		DisplayName: "Maven/Gradle",
		Manifests: []string{"pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
			"libs.versions.toml", "gradle.properties", "gradle.lockfile"},
		Registries: map[string]string{
			"repo1.maven.org": "central", "repo.maven.apache.org": "central",
			"dl.google.com": "google", "maven.google.com": "google",
			"plugins.gradle.org": "gradle",
		},
		// Specs are exact versions, and the Versions Maven Plugin and
		// Gradle's version updates move them across majors.
		UpdatePastSpec: true,
	}
}

// mavenRole is what a POM declaration is for, by its kind (the scope for
// dependencies).
func mavenRole(kind string) ecosystem.Role {
	switch kind {
	case "parent":
		return ecosystem.RoleParent
	case "managed":
		return ecosystem.RoleManaged
	case "import":
		return ecosystem.RolePlatform
	case "plugin", "extension":
		return ecosystem.RoleBuild
	case "test":
		return ecosystem.RoleDev
	case "provided", "system":
		return ecosystem.RoleCompile
	}
	return ecosystem.RoleRuntime
}

// gradleRole is what a Gradle declaration is for, by its configuration.
// Test variants come first: kspTest and testCompileOnly are for tests.
func gradleRole(kind string) ecosystem.Role {
	switch kind {
	case "plugin", "classpath", "lintChecks", "lintPublish":
		return ecosystem.RoleBuild
	case "platform":
		return ecosystem.RolePlatform
	case "developmentOnly":
		return ecosystem.RoleDev
	case "compileOnly", "compileOnlyApi", "provided":
		return ecosystem.RoleCompile
	}
	switch {
	case strings.HasPrefix(kind, "test") || strings.Contains(kind, "Test"):
		return ecosystem.RoleDev
	case strings.HasPrefix(kind, "kapt") || strings.HasPrefix(kind, "ksp") ||
		kind == "annotationProcessor" || strings.HasSuffix(kind, "AnnotationProcessor"):
		return ecosystem.RoleBuild
	case strings.HasSuffix(kind, "CompileOnly"):
		return ecosystem.RoleCompile
	}
	return ecosystem.RoleRuntime
}

// notePrivate records the names Load found in projects that also ask a
// repository other than the public ones: until Assess sees a public
// repository answer for them, they may be private and get no public link.
func (a *Adapter) notePrivate(projects []ecosystem.Project) {
	found := map[string]bool{}
	for _, p := range projects {
		for _, dep := range p.Dependencies {
			if dep.Source == "" {
				continue
			}
			_, _, plugin := artifactOf(dep)
			repos := a.reposFor(dep, p, plugin)
			// No repository found statically: they come from somewhere
			// guget does not read, which may be private.
			private := found[dep.Name] || len(repos) == 0
			for _, repo := range repos {
				private = private || !a.public(repo)
			}
			found[dep.Name] = private
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for name, private := range found {
		a.maybePrivate[name] = private
	}
}

// noteAnswered records which repository answered for name. A non-public
// answer sticks: the name may belong to a private artifact.
func (a *Adapter) noteAnswered(name, repo string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if prev, ok := a.answered[name]; ok && prev == "" {
		return
	}
	if !a.public(repo) {
		repo = ""
	}
	a.answered[name] = repo
}

// PackageURL links a dependency to its page on Maven Central, Google's
// Maven repository, or the Gradle Plugin Portal, only when it is known to
// come from there: a public repository answered for it in Assess, or its
// project asks no other repository.
func (a *Adapter) PackageURL(dep ecosystem.Dependency) string {
	if dep.Source == "" {
		return ""
	}
	a.mu.Lock()
	repo, assessed := a.answered[dep.Name]
	private := a.maybePrivate[dep.Name]
	a.mu.Unlock()
	switch {
	case !assessed && private:
		return ""
	case !assessed:
		repo = dep.Source
	}
	group, artifact, plugin := artifactOf(dep)
	switch {
	case repo == "" || !a.public(repo):
		return ""
	case plugin && repo == a.portal:
		return "https://plugins.gradle.org/plugin/" + url.PathEscape(dep.Name)
	case repo == a.central:
		return "https://central.sonatype.com/artifact/" + url.PathEscape(group) + "/" + url.PathEscape(artifact)
	case repo == a.google:
		return "https://maven.google.com/web/index.html#" + group + ":" + artifact
	}
	return ""
}

// Restore plans each requested project's RefreshCommands; workspace
// members that share a lockfile share one step.
func (a *Adapter) Restore(req ecosystem.RestoreRequest) []ecosystem.RestoreStep {
	return ecosystem.RestoreLockfiles(req, a.RefreshCommands)
}

// RefreshCommands regenerate a Gradle project's dependency locks
// (gradle.lockfile, buildscript-gradle.lockfile, settings-gradle.lockfile):
// for the coordinates guget changed or removed (--update-locks leaves every
// other locked version alone, and lets the removed ones drop out), or every
// lock when nothing is listed as changed. A changed plugin needs no lock
// update, since Gradle locks configurations' dependencies, not plugin ids,
// unless the build locks its buildscript classpath, which holds the
// plugin's implementation: then the locks are rewritten with --write-locks.
//
// When the build verifies dependencies (gradle/verification-metadata.xml),
// the same run adds the new artifacts' entries with
// --write-verification-metadata and the checksum kinds the file already
// uses, as Gradle's bootstrapping instructions do
// (https://docs.gradle.org/current/userguide/dependency_verification.html);
// a build without locks runs it with the help task. Maven has no lockfile.
func (a *Adapter) RefreshCommands(project ecosystem.Project, changed []int) ([]ecosystem.Command, bool) {
	if project.Tool != "gradle" {
		return nil, false
	}
	ref := a.gradleTarget(project)
	locks := a.locksOf(project)
	verify := verificationKinds(filepath.Join(ref.dir, "gradle", "verification-metadata.xml"))
	if len(locks) == 0 && verify == "" {
		return nil, false
	}
	argv := gradleCommand(ref.dir, runtime.GOOS)
	var lockArgs []string
	if len(locks) > 0 {
		coords := lockCoordinates(project, changed)
		for _, name := range a.pendingRemovals(project, locks) {
			coords = appendUnique(coords, name)
		}
		pluginChanged := false
		for _, i := range changed {
			if i >= 0 && i < len(project.Dependencies) {
				d := project.Dependencies[i]
				pluginChanged = pluginChanged || (d.Source != "" && !strings.Contains(d.Name, ":"))
			}
		}
		scriptLocked := slices.ContainsFunc(locks, func(p string) bool { return filepath.Base(p) != "gradle.lockfile" })
		switch {
		case pluginChanged && scriptLocked:
			lockArgs = []string{"--write-locks"}
		case len(coords) > 0:
			lockArgs = []string{"--update-locks", strings.Join(coords, ",")}
		case len(changed) > 0:
		default:
			lockArgs = []string{"--write-locks"}
		}
	}
	switch {
	case lockArgs != nil:
		task := "dependencies"
		if ref.path != ":" {
			task = ref.path + ":dependencies"
		}
		argv = append(append(argv, task), lockArgs...)
	case verify != "":
		argv = append(argv, "help")
	default:
		return nil, false
	}
	if verify != "" {
		argv = append(argv, "--write-verification-metadata", verify)
	}
	return []ecosystem.Command{{Dir: ref.dir, Argv: argv}}, true
}

// verificationKinds are the kinds of verification metadata the file at path
// holds, as --write-verification-metadata names them ("pgp,sha256"), or ""
// when there is no such file. A file with no entries yet gets sha256.
func verificationKinds(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	root, err := parseXML(data)
	if err != nil {
		return "sha256"
	}
	var kinds []string
	if strings.EqualFold(strings.TrimSpace(root.path("configuration", "verify-signatures").textOrEmpty()), "true") {
		kinds = append(kinds, "pgp")
	}
	found := map[string]bool{}
	var walk func(n *xmlNode)
	walk = func(n *xmlNode) {
		if n == nil {
			return
		}
		for _, c := range n.children {
			switch c.name {
			case "md5", "sha1", "sha256", "sha512":
				found[c.name] = true
			}
			walk(c)
		}
	}
	walk(root.child("components"))
	for _, k := range []string{"sha512", "sha256", "sha1", "md5"} {
		if found[k] {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 || (len(kinds) == 1 && kinds[0] == "pgp") {
		kinds = append(kinds, "sha256")
	}
	return strings.Join(kinds, ",")
}

func (a *Adapter) setLocks(manifest string, locks []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(locks) == 0 {
		delete(a.locks, manifest)
		return
	}
	a.locks[manifest] = locks
}

// locksOf are the dependency lockfiles of a Gradle project, as Load found
// them, or its Lockfile.
func (a *Adapter) locksOf(project ecosystem.Project) []string {
	a.mu.Lock()
	locks, ok := a.locks[project.Manifest]
	a.mu.Unlock()
	if !ok && project.Lockfile != "" {
		return []string{project.Lockfile}
	}
	return locks
}

// noteRemoved records that RemoveDependency took name out of manifest.
func (a *Adapter) noteRemoved(manifest, name string) {
	if !strings.Contains(name, ":") {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removed[manifest] = appendUnique(a.removed[manifest], name)
}

// pendingRemovals are the coordinates removed from project that it no
// longer declares and one of its lockfiles still locks. The others are
// forgotten.
func (a *Adapter) pendingRemovals(project ecosystem.Project, locks []string) []string {
	a.mu.Lock()
	names := a.removed[project.Manifest]
	a.mu.Unlock()
	if len(names) == 0 {
		return nil
	}
	locked := map[string]bool{}
	for _, path := range locks {
		if data, err := os.ReadFile(path); err == nil {
			for name := range parseLockfile(data) {
				locked[name] = true
			}
		}
	}
	var out []string
	for _, name := range names {
		declared := slices.ContainsFunc(project.Dependencies, func(d ecosystem.Dependency) bool { return d.Name == name })
		if !declared && locked[name] {
			out = append(out, name)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(out) == 0 {
		delete(a.removed, project.Manifest)
	} else {
		a.removed[project.Manifest] = out
	}
	return out
}

// lockCoordinates are the group:artifact coordinates whose locks the
// changed dependencies affect: each one, and every other declaration
// sharing its version entry (a catalog version or a property moves them
// all). Plugins are left out: their lock entries are the implementation
// artifacts, which the plugin id does not name. So are modules and plugins
// built in this workspace.
func lockCoordinates(project ecosystem.Project, changed []int) []string {
	type entry struct{ owner, ref string }
	shared := map[entry]bool{}
	pick := map[int]bool{}
	for _, i := range changed {
		if i < 0 || i >= len(project.Dependencies) {
			continue
		}
		pick[i] = true
		if d := project.Dependencies[i]; d.VersionRef != "" {
			shared[entry{d.VersionOwner, d.VersionRef}] = true
		}
	}
	var out []string
	for i, d := range project.Dependencies {
		if !pick[i] && (d.VersionRef == "" || !shared[entry{d.VersionOwner, d.VersionRef}]) {
			continue
		}
		if d.Source == "" || !strings.Contains(d.Name, ":") {
			continue
		}
		out = appendUnique(out, d.Name)
	}
	return out
}
