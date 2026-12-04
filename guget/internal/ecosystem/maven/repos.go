package maven

import (
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// repoRef is one repository a build declares. A well-known repository
// (mavenCentral(), google(), gradlePluginPortal()) has an id and no URL;
// Maven repositories have the <id> the POM gives them.
type repoRef struct {
	id  string
	url string
	// content is a Gradle content filter, one rule per line: the rule name
	// and its arguments separated by NUL. Empty accepts every artifact.
	content string
}

func appendRule(content string, args []string) string {
	rule := strings.Join(args, "\x00")
	if content == "" {
		return rule
	}
	return content + "\n" + rule
}

// ruleRegexps caches compiled content-filter patterns.
var ruleRegexps sync.Map // string -> *regexp.Regexp (nil when invalid)

// fullMatch matches like Java's String.matches, which Gradle uses: the
// whole string. A pattern RE2 cannot compile matches nothing.
func fullMatch(pattern, s string) bool {
	v, ok := ruleRegexps.Load(pattern)
	if !ok {
		re, err := regexp.Compile("^(?:" + pattern + ")$")
		if err != nil {
			re = nil
		}
		v, _ = ruleRegexps.LoadOrStore(pattern, re)
	}
	re := v.(*regexp.Regexp)
	return re != nil && re.MatchString(s)
}

// accepts reports whether the repository's content filter lets Gradle ask
// it for group:artifact: it matches an include rule, when there are any,
// and no exclude rule.
func (r repoRef) accepts(group, artifact string) bool {
	if r.content == "" {
		return true
	}
	hasInclude, included := false, false
	for _, line := range strings.Split(r.content, "\n") {
		args := strings.Split(line, "\x00")
		name, args := args[0], args[1:]
		var match bool
		switch strings.TrimPrefix(strings.TrimPrefix(name, "include"), "exclude") {
		case "Group":
			match = group == args[0]
		case "GroupByRegex":
			match = fullMatch(args[0], group)
		case "GroupAndSubgroups":
			match = group == args[0] || strings.HasPrefix(group, args[0]+".")
		case "Module":
			match = group == args[0] && artifact == args[1]
		case "ModuleByRegex":
			match = fullMatch(args[0], group) && fullMatch(args[1], artifact)
		}
		if strings.HasPrefix(name, "exclude") {
			if match {
				return false
			}
			continue
		}
		hasInclude = true
		included = included || match
	}
	return !hasInclude || included
}

// Ids of the well-known repositories.
const (
	idCentral = "central"
	idGoogle  = "google"
	idPortal  = "gradlePluginPortal"
	// idMavenLocal is ~/.m2/repository, which guget does not read.
	idMavenLocal = "mavenLocal"
)

// projectRepos is what a project declares, in declaration order: where its
// libraries come from, and where its plugins come from (Gradle's
// pluginManagement repositories, Maven's pluginRepositories).
type projectRepos struct {
	libs    []repoRef
	plugins []repoRef
	// script are the repositories of Gradle's buildscript blocks, the only
	// ones Gradle asks for the build script's classpath dependencies.
	script []repoRef
	// from is the file that declares each repository, the first one when
	// several do.
	from map[repoRef]string
}

// declaredIn records that path declares r, unless an earlier file did.
func (pr *projectRepos) declaredIn(r repoRef, path string) {
	if pr.from == nil {
		pr.from = map[repoRef]string{}
	}
	if _, ok := pr.from[r]; !ok {
		pr.from[r] = path
	}
}

func appendRef(refs []repoRef, r repoRef) []repoRef {
	for _, existing := range refs {
		if existing == r {
			return refs
		}
	}
	return append(refs, r)
}

// appendRepo adds r to refs as Maven merges repositories: by id, the one
// already there winning.
func appendRepo(refs []repoRef, r repoRef) []repoRef {
	for _, existing := range refs {
		if existing == r || (r.id != "" && existing.id == r.id) {
			return refs
		}
	}
	return append(refs, r)
}

func (a *Adapter) setRepos(manifest string, repos projectRepos) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.repos[manifest] = repos
}

// urlOf is a repository's base URL: its own, or the well-known one.
func (a *Adapter) urlOf(r repoRef) string {
	if r.url != "" {
		return r.url
	}
	switch r.id {
	case idCentral:
		return a.central
	case idGoogle:
		return a.google
	case idPortal:
		return a.portal
	}
	return ""
}

// reposFor lists the repositories the build itself would ask for dep, in
// the order it asks them, and no others: asking a repository the build
// does not use would tell it the name of a possibly private artifact.
//
// Gradle asks exactly the repositories declared, as loadGradle chose them
// (the project's, or the settings' dependencyResolutionManagement, by
// repositoriesMode, with exclusiveContent filters); plugins come from
// pluginManagement's repositories, or the Plugin Portal when none are
// declared, and buildscript classpath dependencies from the buildscript
// block's repositories. Maven asks the declared repositories (active
// profiles' first), then Central, which every POM inherits from the super
// POM; mirrors in settings.xml replace the repositories they mirror.
func (a *Adapter) reposFor(dep ecosystem.Dependency, project ecosystem.Project, plugin bool) []string {
	refs := a.declaredFor(dep, project, plugin)
	maven := project.Tool == "maven"
	var mirrors []mirror
	switch {
	case maven:
		overridesCentral := false
		for _, r := range refs {
			overridesCentral = overridesCentral || (r.id == idCentral && r.url != "")
		}
		if !overridesCentral {
			refs = append(refs, repoRef{id: idCentral})
		}
		mirrors = a.mavenMirrors()
	case plugin && len(refs) == 0:
		refs = []repoRef{{id: idPortal}}
	}
	group, artifact, _ := artifactOf(dep)
	var out []string
	for _, r := range refs {
		u := a.urlOf(r)
		if u == "" || !r.accepts(group, artifact) {
			continue
		}
		if m := matchMirror(mirrors, r.id, u); m != nil {
			u = m.url
		}
		out = appendUnique(out, u)
	}
	return out
}

// declaredFor are the repositories project declares for dep's kind, in
// order: plugin repositories for plugins (and Maven extensions), Gradle's
// buildscript repositories for classpath dependencies, library
// repositories otherwise.
func (a *Adapter) declaredFor(dep ecosystem.Dependency, project ecosystem.Project, plugin bool) []repoRef {
	a.mu.Lock()
	pr := a.repos[project.Manifest]
	a.mu.Unlock()
	maven := project.Tool == "maven"
	switch {
	case plugin || (maven && (dep.Kind == "plugin" || dep.Kind == "extension")):
		return slices.Clone(pr.plugins)
	case !maven && dep.Kind == "classpath":
		return slices.Clone(pr.script)
	}
	return slices.Clone(pr.libs)
}

// noRepository says why reposFor found nowhere to ask for dep.
func (a *Adapter) noRepository(dep ecosystem.Dependency, project ecosystem.Project, plugin bool) string {
	for _, r := range a.declaredFor(dep, project, plugin) {
		if a.urlOf(r) != "" {
			group, _, _ := artifactOf(dep)
			return "no repository this build declares accepts " + group
		}
	}
	return "this build declares no repositories"
}

// mirror is a <mirror> of Maven's settings.xml.
type mirror struct {
	id, url, mirrorOf string
	// from is the settings.xml that declares it.
	from string
}

// mavenMirrors is the mirrors of the user's and the global settings.xml,
// the user's first, as Maven merges them.
func (a *Adapter) mavenMirrors() []mirror { return a.mavenSettings().mirrors }

// mavenSettings reads the user's and the global settings.xml once.
func (a *Adapter) mavenSettings() *settingsData {
	a.mirrorsOnce.Do(func() {
		a.settings = readSettings(a.mavenSettingsPath(), a.mavenGlobalSettingsPath(), a.mavenSecurityPath())
	})
	return a.settings
}

// mavenSettingsPath is the user settings.xml Maven projects use: the one in
// Options, else the -s or --settings that MAVEN_ARGS passes, else
// ~/.m2/settings.xml.
func (a *Adapter) mavenSettingsPath() string {
	if a.settingsXML != "" {
		return a.settingsXML
	}
	if path := mavenArgsFile(os.Getenv("MAVEN_ARGS"), "-s", "--settings"); path != "" {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".m2", "settings.xml")
}

// mavenGlobalSettingsPath is the global settings.xml: the one in Options,
// else the -gs or --global-settings that MAVEN_ARGS passes, else
// conf/settings.xml of $MAVEN_HOME or of the Maven on PATH.
func (a *Adapter) mavenGlobalSettingsPath() string {
	if a.globalSettingsXML != "" {
		return a.globalSettingsXML
	}
	if path := mavenArgsFile(os.Getenv("MAVEN_ARGS"), "-gs", "--global-settings"); path != "" {
		return path
	}
	if home := os.Getenv("MAVEN_HOME"); home != "" {
		return filepath.Join(home, "conf", "settings.xml")
	}
	mvn, err := exec.LookPath("mvn")
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(mvn); err == nil {
		mvn = resolved
	}
	return filepath.Join(filepath.Dir(filepath.Dir(mvn)), "conf", "settings.xml")
}

// mavenArgsFile is the file a short or long option names in args, as
// "-s path", "--settings path", or "--settings=path".
func mavenArgsFile(args, short, long string) string {
	fields := strings.Fields(args)
	for i, f := range fields {
		switch {
		case (f == short || f == long) && i+1 < len(fields):
			return absPath(fields[i+1])
		case strings.HasPrefix(f, long+"="):
			return absPath(strings.TrimPrefix(f, long+"="))
		}
	}
	return ""
}

func absPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// matchMirror picks the mirror for a repository as Maven does: a mirror
// naming the repository's id wins over a pattern (*, external:*,
// external:http:*), and !id in a list excludes the repository.
func matchMirror(mirrors []mirror, id, repoURL string) *mirror {
	for i := range mirrors {
		for _, tok := range strings.Split(mirrors[i].mirrorOf, ",") {
			if id != "" && strings.TrimSpace(tok) == id {
				return &mirrors[i]
			}
		}
	}
	for i := range mirrors {
		if mirrorMatches(mirrors[i].mirrorOf, id, repoURL) {
			return &mirrors[i]
		}
	}
	return nil
}

func mirrorMatches(mirrorOf, id, repoURL string) bool {
	matched := false
	for _, tok := range strings.Split(mirrorOf, ",") {
		tok = strings.TrimSpace(tok)
		switch {
		case strings.HasPrefix(tok, "!"):
			if tok[1:] == id {
				return false
			}
		case tok == "*":
			matched = true
		case tok == "external:*":
			matched = matched || external(repoURL)
		case tok == "external:http:*":
			matched = matched || (external(repoURL) && strings.HasPrefix(repoURL, "http:"))
		case id != "" && tok == id:
			matched = true
		}
	}
	return matched
}

// external is Maven's test for a repository not on this machine.
func external(repoURL string) bool {
	u, err := url.Parse(repoURL)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return u.Scheme != "file" && host != "localhost" && host != "127.0.0.1"
}
