// Package maven is guget's adapter for the JVM ecosystem: Maven projects
// (pom.xml) and Gradle builds (Groovy and Kotlin DSL scripts, version
// catalogs, gradle.properties, dependency lockfiles), covering Java, Kotlin,
// and Android. It reads POMs and build scripts statically, without running
// Maven or Gradle, and asks Maven repositories for maven-metadata.xml over
// HTTP. Declarations it cannot pin to one literal are listed read-only with
// the reason.
package maven

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

// Public repositories.
const (
	DefaultCentral      = "https://repo1.maven.org/maven2/"
	DefaultGoogle       = "https://dl.google.com/dl/android/maven2/"
	DefaultPluginPortal = "https://plugins.gradle.org/m2/"
	// DefaultSearch is Maven Central's search API. It searches Central
	// alone; private repositories are never searched through it.
	DefaultSearch = "https://search.maven.org/solrsearch/select"
)

// Options configures an Adapter. The zero value uses the public
// repositories and OSV.
type Options struct {
	// HTTP performs repository requests; nil uses a default client.
	HTTP ecosystem.HTTPDoer
	// Central, Google, and PluginPortal override the repository base URLs.
	Central, Google, PluginPortal string
	// OSV answers advisory queries; nil uses the public API over HTTP.
	OSV *osv.Client
	// MavenSettings is the user settings.xml whose mirrors and servers
	// Maven projects use; empty means the -s that MAVEN_ARGS passes, else
	// ~/.m2/settings.xml.
	MavenSettings string
	// MavenGlobalSettings is the global settings.xml; empty means the -gs
	// that MAVEN_ARGS passes, else conf/settings.xml of $MAVEN_HOME or of
	// the mvn on PATH.
	MavenGlobalSettings string
	// MavenSettingsSecurity is the settings-security.xml holding the master
	// password of encrypted settings.xml passwords; empty means the
	// -Dsettings.security that MAVEN_ARGS or MAVEN_OPTS passes, else
	// ~/.m2/settings-security.xml.
	MavenSettingsSecurity string
	// GradleUserHome is the directory whose gradle.properties Gradle builds
	// read; empty means $GRADLE_USER_HOME, else ~/.gradle.
	GradleUserHome string
	// Search overrides Maven Central's search API URL.
	Search string
}

// Adapter implements ecosystem.Adapter for Maven and Gradle projects.
type Adapter struct {
	fetch                   *fetch.Client
	central, google, portal string
	osv                     *osv.Client
	settingsXML             string
	globalSettingsXML       string
	securityXML             string
	gradleUserHome          string
	search                  string
	// meta holds each repository's answer for each artifact, by request.
	meta *fetch.Cache[metaResult]
	// poms holds POMs fetched by URL; a published POM does not change.
	poms *fetch.Cache[[]byte]
	// jars holds the Java each jar read needs, by URL (jarJava).
	jars *fetch.Cache[int]

	mirrorsOnce sync.Once
	settings    *settingsData

	mu sync.Mutex
	// creds holds, for each manifest, the credential of each repository URL
	// its project asks with one.
	creds  map[string]map[string]*credential
	repos  map[string]projectRepos // manifest -> declared repositories
	gradle map[string]gradleRef
	// gradleInputs holds what each Gradle project declares, for its tree.
	gradleInputs map[gradleRef]*gradleGraphInput
	// aggregators maps a module POM to the innermost POM listing it in
	// <modules>.
	aggregators map[string]string
	// maybePrivate holds the names Load found declared by a project that
	// also asks a non-public repository; answered holds the repository that
	// answered for a name in Assess, or "" once a non-public one has.
	maybePrivate map[string]bool
	answered     map[string]string
	// proxies holds, for each manifest, how its project reaches
	// repositories; absent means directly (or as the environment says).
	proxies map[string]*proxyConfig
	// removed holds, for each manifest, the coordinates RemoveDependency
	// took out, so refreshCommands can update just their locks.
	removed map[string][]string
	// parentReleases holds, for each Maven manifest whose Java release
	// its workspace POMs leave unknown, the chain to read it through its
	// parents in a repository.
	parentReleases map[string]*parentRelease
	// locks holds, for each Gradle manifest, its dependency lockfiles that
	// exist: gradle.lockfile, buildscript-gradle.lockfile, and for the root
	// project, settings-gradle.lockfile.
	locks map[string][]string
}

type gradleRef struct{ dir, path string }

func New(opts Options) *Adapter {
	a := &Adapter{
		fetch:   fetch.New(fetch.Options{HTTP: originBound(opts.HTTP), MaxInFlightPerHost: maxInFlight}),
		central: withSlash(opts.Central), google: withSlash(opts.Google), portal: withSlash(opts.PluginPortal),
		osv: opts.OSV, settingsXML: opts.MavenSettings, globalSettingsXML: opts.MavenGlobalSettings, securityXML: opts.MavenSettingsSecurity,
		gradleUserHome: opts.GradleUserHome, search: opts.Search, creds: map[string]map[string]*credential{},
		meta: fetch.NewCache[metaResult](metadataTTL), poms: fetch.NewCache[[]byte](pomTTL), jars: fetch.NewCache[int](pomTTL), repos: map[string]projectRepos{}, gradle: map[string]gradleRef{}, gradleInputs: map[gradleRef]*gradleGraphInput{}, aggregators: map[string]string{},
		maybePrivate: map[string]bool{}, answered: map[string]string{},
		proxies: map[string]*proxyConfig{}, removed: map[string][]string{}, parentReleases: map[string]*parentRelease{}, locks: map[string][]string{},
	}
	if a.central == "" {
		a.central = DefaultCentral
	}
	if a.google == "" {
		a.google = DefaultGoogle
	}
	if a.portal == "" {
		a.portal = DefaultPluginPortal
	}
	if a.search == "" {
		a.search = DefaultSearch
	}
	if a.osv == nil {
		a.osv = osv.New(osv.Options{HTTP: opts.HTTP})
	}
	return a
}

func withSlash(s string) string {
	if s != "" && !strings.HasSuffix(s, "/") {
		return s + "/"
	}
	return s
}

func (a *Adapter) ID() ecosystem.ID { return ecosystem.Maven }

func (a *Adapter) Versioning() ecosystem.Versioning { return Versioning{} }

func (a *Adapter) Wants(name string) bool {
	switch name {
	case "pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
		"libs.versions.toml", "gradle.properties", "gradle.lockfile":
		return true
	}
	return false
}

// Load reads Maven projects from pom.xml files (following <modules>) and
// Gradle projects from settings and build scripts (following include).
// Catalogs, gradle.properties, and lockfiles are read next to the build
// that uses them, so the walk handing them over is not required.
func (a *Adapter) Load(root string, files []string) ([]ecosystem.Project, []string) {
	var warnings []string
	projects := a.loadMaven(root, files, &warnings)
	projects = append(projects, a.loadGradle(root, files, &warnings)...)
	if projects == nil {
		projects = []ecosystem.Project{}
	}
	a.notePrivate(projects)
	return projects, warnings
}

func (a *Adapter) setGradleProject(manifest, dir, path string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gradle[manifest] = gradleRef{dir: dir, path: path}
}

// gradleManifest is the build script of the project at path in project's build,
// or the root's for one without its own, or "".
func (a *Adapter) gradleManifest(project ecosystem.Project, path string) string {
	dir := a.gradleTarget(project).dir
	a.mu.Lock()
	defer a.mu.Unlock()
	if in := a.gradleInputs[gradleRef{dir: dir, path: path}]; in != nil && in.bare {
		path = ":"
	}
	for manifest, ref := range a.gradle {
		if ref == (gradleRef{dir: dir, path: path}) {
			return manifest
		}
	}
	return ""
}

// googleGroups are the group prefixes Google's Maven repository hosts.
var googleGroups = []string{
	"androidx", "android.arch", "com.android", "com.google.android", "com.google.firebase",
	"com.google.gms", "com.google.mlkit", "com.google.ar", "com.google.testing.platform",
}

func isGoogleGroup(group string) bool {
	for _, prefix := range googleGroups {
		if group == prefix || strings.HasPrefix(group, prefix+".") {
			return true
		}
	}
	return false
}

// repoFor is the repository a library is looked up in first.
func (a *Adapter) repoFor(group string) string {
	if isGoogleGroup(group) {
		return a.google
	}
	return a.central
}

// pluginRepoFor is where a Gradle plugin's marker artifact is looked up
// first: the Plugin Portal, or Google's repository for the Android plugins.
func (a *Adapter) pluginRepoFor(id string) string {
	if isGoogleGroup(id) {
		return a.google
	}
	return a.portal
}

// cleanRepoURL keeps http(s) repository URLs, without credentials, ending
// in a slash.
func cleanRepoURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery, u.Fragment = "", ""
	return withSlash(u.String())
}

// gradleTarget is the build directory and Gradle project path of a Gradle
// project: as Load recorded them, or worked out from its manifest.
func (a *Adapter) gradleTarget(project ecosystem.Project) gradleRef {
	a.mu.Lock()
	ref, ok := a.gradle[project.Manifest]
	a.mu.Unlock()
	if !ok {
		ref.dir = filepath.Dir(project.Manifest)
		ref.path = ":"
		if project.WorkspaceRoot != "" {
			ref.dir = filepath.Dir(project.WorkspaceRoot)
			rel, _ := filepath.Rel(ref.dir, filepath.Dir(project.Manifest))
			ref.path = ":" + strings.ReplaceAll(filepath.ToSlash(rel), "/", ":")
		}
	}
	return ref
}

// gradleCommand is the build's wrapper when it has one, else gradle from
// PATH. The wrapper is named by absolute path: a bare gradlew.bat would be
// looked up on PATH, not in the build directory. A wrapper that lost its
// executable bit (checked out on Windows, unzipped) runs through sh.
func gradleCommand(dir, goos string) []string {
	if goos == "windows" {
		if bat := filepath.Join(dir, "gradlew.bat"); fileExists(bat) {
			return []string{bat}
		}
		return []string{"gradle"}
	}
	wrapper := filepath.Join(dir, "gradlew")
	info, err := os.Stat(wrapper)
	switch {
	case err != nil || info.IsDir():
		return []string{"gradle"}
	case info.Mode().Perm()&0o111 == 0:
		return []string{"sh", wrapper}
	}
	return []string{wrapper}
}
