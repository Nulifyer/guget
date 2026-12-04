package maven

import (
	"net/url"
	"runtime"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var (
	_ ecosystem.Adapter           = (*Adapter)(nil)
	_ ecosystem.LockfileRefresher = (*Adapter)(nil)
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

// RefreshCommands regenerate a Gradle project's gradle.lockfile: for the
// coordinates guget changed (--update-locks leaves every other locked
// version alone), or the whole lockfile when nothing is listed as changed.
// When every change is a plugin or a module built in this workspace there
// is nothing to update: Gradle's dependency locks record configurations'
// dependencies, not plugin versions, and --write-locks would re-resolve
// every dynamic version. Maven has no lockfile.
func (a *Adapter) RefreshCommands(project ecosystem.Project, changed []int) ([]ecosystem.Command, bool) {
	if project.Tool != "gradle" || project.Lockfile == "" {
		return nil, false
	}
	ref := a.gradleTarget(project)
	task := "dependencies"
	if ref.path != ":" {
		task = ref.path + ":dependencies"
	}
	argv := append(gradleCommand(ref.dir, runtime.GOOS), task)
	coords := lockCoordinates(project, changed)
	switch {
	case len(coords) > 0:
		argv = append(argv, "--update-locks", strings.Join(coords, ","))
	case len(changed) > 0:
		return nil, false
	default:
		argv = append(argv, "--write-locks")
	}
	return []ecosystem.Command{{Dir: ref.dir, Argv: argv}}, true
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
