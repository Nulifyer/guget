package maven

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// pomFile is one parsed pom.xml.
type pomFile struct {
	path       string
	data       []byte
	root       *xmlNode
	groupID    string
	artifactID string
	version    string
	parent     *pomParent
	props      map[string]*xmlNode
}

type pomParent struct {
	groupID, artifactID, version string
	relativePath                 string
	hasRelativePath              bool
}

func parsePOM(path string, data []byte) (*pomFile, error) {
	root, err := parseXML(data)
	if err != nil {
		return nil, err
	}
	if root.name != "project" {
		return nil, fmt.Errorf("root element is <%s>, not <project>", root.name)
	}
	p := &pomFile{
		path: path, data: data, root: root,
		groupID: root.childText("groupId"), artifactID: root.childText("artifactId"), version: root.childText("version"),
		props: map[string]*xmlNode{},
	}
	if parent := root.child("parent"); parent != nil {
		p.parent = &pomParent{groupID: parent.childText("groupId"), artifactID: parent.childText("artifactId"), version: parent.childText("version")}
		if rel := parent.child("relativePath"); rel != nil {
			p.parent.relativePath, p.parent.hasRelativePath = rel.text, true
		}
	}
	if props := root.child("properties"); props != nil {
		for _, prop := range props.children {
			p.props[prop.name] = prop
		}
	}
	return p, nil
}

func (p *pomFile) group() string {
	if p.groupID == "" && p.parent != nil {
		return p.parent.groupID
	}
	return p.groupID
}

func (p *pomFile) effectiveVersion() string {
	if p.version == "" && p.parent != nil {
		return p.parent.version
	}
	return p.version
}

// modules lists the module directories or files the POM aggregates,
// including those of its profiles.
func (p *pomFile) modules() []string {
	var out []string
	for _, m := range p.root.child("modules").all("module") {
		out = append(out, m.text)
	}
	for _, profile := range p.root.child("profiles").all("profile") {
		for _, m := range profile.child("modules").all("module") {
			out = append(out, m.text)
		}
	}
	return out
}

// pomSet reads POMs on demand and resolves parents among them.
type pomSet struct {
	root    string // parents outside root are not read; "" means no bound
	files   map[string]*pomFile
	errs    map[string]error
	byCoord map[string]*pomFile // groupId:artifactId -> POM, for the workspace
	// remote is set for POMs fetched from a repository: parents are found
	// by coordinates alone, never on disk.
	remote bool
	// read reads a POM's bytes; nil reads the file system.
	read func(string) ([]byte, error)
}

func newPomSet(root string) *pomSet {
	return &pomSet{root: root, files: map[string]*pomFile{}, errs: map[string]error{}, byCoord: map[string]*pomFile{}}
}

func (s *pomSet) load(path string) (*pomFile, error) {
	if p, ok := s.files[path]; ok {
		return p, nil
	}
	if err, ok := s.errs[path]; ok {
		return nil, err
	}
	read := s.read
	if read == nil {
		read = os.ReadFile
	}
	data, err := read(path)
	var p *pomFile
	if err == nil {
		p, err = parsePOM(path, data)
	}
	if err != nil {
		s.errs[path] = err
		return nil, err
	}
	s.files[path] = p
	return p, nil
}

func (s *pomSet) within(path string) bool {
	if s.root == "" {
		return true
	}
	rel, err := filepath.Rel(s.root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// parentPath is where p's <relativePath> (../pom.xml by default) points,
// or "" when it points nowhere Load reads.
func (s *pomSet) parentPath(p *pomFile) string {
	if p.parent == nil || s.remote {
		return ""
	}
	rel := "../pom.xml"
	if p.parent.hasRelativePath {
		rel = p.parent.relativePath
	}
	if rel == "" {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(p.path), filepath.FromSlash(rel))
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		candidate = filepath.Join(candidate, "pom.xml")
	}
	if candidate == p.path || !s.within(candidate) {
		return ""
	}
	return candidate
}

// parentOf finds p's parent POM: at <relativePath> (../pom.xml by default)
// when its coordinates match, else among the workspace's POMs.
func (s *pomSet) parentOf(p *pomFile) *pomFile {
	if p.parent == nil {
		return nil
	}
	if candidate := s.parentPath(p); candidate != "" {
		if q, err := s.load(candidate); err == nil && q.artifactID == p.parent.artifactID && q.group() == p.parent.groupID {
			return q
		}
	}
	if q := s.byCoord[p.parent.groupID+":"+p.parent.artifactID]; q != nil && q != p {
		return q
	}
	return nil
}

// chain is p followed by its ancestors that can be read.
func (s *pomSet) chain(p *pomFile) []*pomFile {
	out := []*pomFile{p}
	seen := map[*pomFile]bool{p: true}
	for q := s.parentOf(p); q != nil && !seen[q] && len(out) < 32; q = s.parentOf(q) {
		seen[q] = true
		out = append(out, q)
	}
	return out
}

type propResult struct {
	owner   *pomFile
	node    *xmlNode
	value   string
	builtin bool
}

// property looks name up the way Maven interpolates a model: built-in
// project properties, then <properties> of the POM and its ancestors.
func (s *pomSet) property(p *pomFile, name string) (propResult, bool) {
	switch name {
	case "project.version", "pom.version", "version":
		return propResult{value: p.effectiveVersion(), builtin: true}, true
	case "project.parent.version", "parent.version":
		if p.parent != nil {
			return propResult{value: p.parent.version, builtin: true}, true
		}
	case "project.groupId", "pom.groupId", "groupId":
		return propResult{value: p.group(), builtin: true}, true
	case "project.artifactId", "pom.artifactId", "artifactId":
		return propResult{value: p.artifactID, builtin: true}, true
	case "project.parent.groupId", "parent.groupId":
		if p.parent != nil {
			return propResult{value: p.parent.groupID, builtin: true}, true
		}
	}
	for _, q := range s.chain(p) {
		if node, ok := q.props[name]; ok {
			return propResult{owner: q, node: node, value: node.text}, true
		}
	}
	return propResult{}, false
}

var wholeProperty = regexp.MustCompile(`^\$\{([^${}]+)\}$`)
var anyProperty = regexp.MustCompile(`\$\{([^${}]+)\}`)

// interpolate replaces every ${name} it can resolve in s.
func (s *pomSet) interpolate(p *pomFile, text string) string {
	for range 10 {
		if !strings.Contains(text, "${") {
			return text
		}
		changed := false
		text = anyProperty.ReplaceAllStringFunc(text, func(m string) string {
			if r, ok := s.property(p, m[2:len(m)-1]); ok {
				changed = true
				return r.value
			}
			return m
		})
		if !changed {
			return text
		}
	}
	return text
}

// versionInfo is where a declared version comes from.
type versionInfo struct {
	effective string
	owner     *pomFile // the POM holding the literal
	node      *xmlNode // the element whose text is the literal
	reason    string   // why it cannot be edited; empty when it can
	ref       string   // the property holding the version, when one does
}

// resolveVersion follows raw, the text of a <version> element of p at node,
// through properties to the literal that defines it.
func (s *pomSet) resolveVersion(p *pomFile, raw string, node *xmlNode) versionInfo {
	if !strings.Contains(raw, "${") {
		return versionInfo{effective: raw, owner: p, node: node, reason: versionReason(raw)}
	}
	m := wholeProperty.FindStringSubmatch(raw)
	if m == nil {
		return versionInfo{effective: s.interpolate(p, raw), reason: "version is built from property expressions"}
	}
	// The property named last is the one whose literal holds the version.
	name := m[1]
	for range 10 {
		r, ok := s.property(p, name)
		switch {
		case !ok:
			return versionInfo{reason: "property ${" + name + "} is not defined in this workspace", ref: name}
		case r.builtin:
			return versionInfo{effective: s.interpolate(p, r.value), reason: "version comes from ${" + name + "}", ref: name}
		}
		if next := wholeProperty.FindStringSubmatch(r.value); next != nil {
			name = next[1]
			continue
		}
		if strings.Contains(r.value, "${") {
			return versionInfo{effective: s.interpolate(p, r.value), reason: "version is built from property expressions", ref: name}
		}
		return versionInfo{effective: r.value, owner: r.owner, node: r.node, reason: versionReason(r.value), ref: name}
	}
	return versionInfo{reason: "property ${" + name + "} refers to itself", ref: name}
}

// pomDecl is one dependency-like declaration of a POM.
type pomDecl struct {
	group, artifact string
	kind            string
	versionNode     *xmlNode
	raw             string
}

func (d pomDecl) name() string { return d.group + ":" + d.artifact }

const defaultPluginGroup = "org.apache.maven.plugins"

// decls lists p's parent, dependencies, managed dependencies, plugins, and
// build extensions, with group and artifact interpolated.
func (s *pomSet) decls(p *pomFile) []pomDecl {
	var out []pomDecl
	add := func(n *xmlNode, kind, defaultGroup string) {
		group := s.interpolate(p, n.childText("groupId"))
		if group == "" {
			group = defaultGroup
		}
		artifact := s.interpolate(p, n.childText("artifactId"))
		if group == "" || artifact == "" {
			return
		}
		v := n.child("version")
		d := pomDecl{group: group, artifact: artifact, kind: kind, versionNode: v}
		if v != nil {
			d.raw = v.text
		}
		out = append(out, d)
	}
	root := p.root
	if parent := root.child("parent"); parent != nil {
		add(parent, "parent", "")
	}
	for _, n := range root.path("dependencies").all("dependency") {
		scope := n.childText("scope")
		if scope == "" {
			scope = "compile"
		}
		add(n, scope, "")
	}
	for _, n := range root.path("dependencyManagement", "dependencies").all("dependency") {
		kind := "managed"
		if n.childText("scope") == "import" {
			kind = "import"
		}
		add(n, kind, "")
	}
	for _, n := range root.path("build", "plugins").all("plugin") {
		add(n, "plugin", defaultPluginGroup)
	}
	for _, n := range root.path("build", "pluginManagement", "plugins").all("plugin") {
		add(n, "plugin", defaultPluginGroup)
	}
	for _, n := range root.path("build", "extensions").all("extension") {
		add(n, "extension", "")
	}
	return out
}

// managedVersion finds the version that p's ancestry manages for a
// declaration without one, and describes who manages it.
func (s *pomSet) managedVersion(p *pomFile, d pomDecl) (versionInfo, string) {
	plugin := d.kind == "plugin"
	var managers []string // BOMs, then the ancestor outside the workspace
	chain := s.chain(p)
	for _, q := range chain {
		for _, m := range s.decls(q) {
			if m.kind == "import" && !plugin {
				managers = appendUnique(managers, m.artifact)
			}
			managed := (plugin && m.kind == "plugin" && m.raw != "") || (!plugin && m.kind == "managed")
			if !managed || m.name() != d.name() || m.raw == "" {
				continue
			}
			info := s.resolveVersion(p, m.raw, m.versionNode)
			if !strings.Contains(m.raw, "${") {
				info.owner = q // the literal sits in the managing POM
			}
			who := q.artifactID
			if q == p {
				who = "dependencyManagement"
				if plugin {
					who = "pluginManagement"
				}
			}
			return info, "version managed by " + who
		}
	}
	if last := chain[len(chain)-1]; last.parent != nil {
		managers = appendUnique(managers, last.parent.artifactID)
	}
	switch {
	case len(managers) > 0:
		return versionInfo{}, "version managed by " + strings.Join(managers, " or ")
	case plugin:
		return versionInfo{}, "version chosen by Maven"
	}
	return versionInfo{}, "no version declared"
}

// activeProfiles are q's profiles Maven activates: those named by the
// active profile ids (settings.xml <activeProfiles> and -P), else those
// active by default, less those -P deactivates. Activation by JDK, OS,
// property, or file is not evaluated.
func activeProfiles(q *pomFile, active, inactive []string) []*xmlNode {
	var named, byDefault []*xmlNode
	for _, prof := range q.root.child("profiles").all("profile") {
		id := strings.TrimSpace(prof.childText("id"))
		switch {
		case slices.Contains(inactive, id):
		case slices.Contains(active, id):
			named = append(named, prof)
		case strings.EqualFold(strings.TrimSpace(prof.path("activation", "activeByDefault").textOrEmpty()), "true"):
			byDefault = append(byDefault, prof)
		}
	}
	if len(named) > 0 {
		return named
	}
	return byDefault
}

// declaredRepoRef is a repository and the file declaring it.
type declaredRepoRef struct {
	ref  repoRef
	from string
}

// injectRepos puts a profile's repositories before those already there,
// replacing any with the same id, as Maven's profile injection does
// (MavenModelMerger, source dominant).
func injectRepos(profile, model []declaredRepoRef) []declaredRepoRef {
	out := slices.Clone(profile)
	for _, r := range model {
		if !slices.ContainsFunc(out, func(x declaredRepoRef) bool { return x.ref.id != "" && x.ref.id == r.ref.id }) {
			out = append(out, r)
		}
	}
	return out
}

// repositories lists the http(s) repositories p and its ancestors declare,
// in Maven's order, with their ids and without credentials: <repositories>
// serve dependencies, <pluginRepositories> serve plugins and extensions.
// For each POM, its active profiles' repositories come before its own, and
// for p itself the active settings.xml profiles' come before those
// (DefaultModelBuilder injects them last, each in front). A child's
// repository wins over an ancestor's with the same id.
func (s *pomSet) repositories(p *pomFile, external []settingsProfile, active, inactive []string) projectRepos {
	var out projectRepos
	read := func(q *pomFile, n *xmlNode, list, item string) []declaredRepoRef {
		var refs []declaredRepoRef
		for _, repo := range n.child(list).all(item) {
			if u := cleanRepoURL(s.interpolate(q, repo.childText("url"))); u != "" {
				refs = append(refs, declaredRepoRef{repoRef{id: strings.TrimSpace(repo.childText("id")), url: u}, q.path})
			}
		}
		return refs
	}
	for _, q := range s.chain(p) {
		libs := read(q, q.root, "repositories", "repository")
		plugins := read(q, q.root, "pluginRepositories", "pluginRepository")
		for _, prof := range activeProfiles(q, active, inactive) {
			libs = injectRepos(read(q, prof, "repositories", "repository"), libs)
			plugins = injectRepos(read(q, prof, "pluginRepositories", "pluginRepository"), plugins)
		}
		if q == p {
			for _, ext := range external {
				var el, ep []declaredRepoRef
				for _, r := range ext.libs {
					el = append(el, declaredRepoRef{r, ext.from})
				}
				for _, r := range ext.plugins {
					ep = append(ep, declaredRepoRef{r, ext.from})
				}
				libs, plugins = injectRepos(el, libs), injectRepos(ep, plugins)
			}
		}
		for _, r := range libs {
			out.libs = appendRepo(out.libs, r.ref)
			out.declaredIn(r.ref, r.from)
		}
		for _, r := range plugins {
			out.plugins = appendRepo(out.plugins, r.ref)
			out.declaredIn(r.ref, r.from)
		}
	}
	return out
}

func (a *Adapter) loadMaven(root string, files []string, warnings *[]string) []ecosystem.Project {
	set := newPomSet(root)
	aggregator := map[string]string{} // module POM -> innermost aggregator POM
	var queue []string
	for _, f := range files {
		if filepath.Base(f) == "pom.xml" {
			queue = append(queue, f)
		}
	}
	sort.Strings(queue)
	seen := map[string]bool{}
	var order []string
	for len(queue) > 0 {
		path := queue[0]
		queue = queue[1:]
		if seen[path] {
			continue
		}
		seen[path] = true
		p, err := set.load(path)
		if err != nil {
			*warnings = append(*warnings, ecosystem.UnreadableWarning(path, err))
			continue
		}
		order = append(order, path)
		dir := filepath.Dir(path)
		for _, m := range p.modules() {
			child := filepath.Join(dir, filepath.FromSlash(m))
			if !strings.HasSuffix(strings.ToLower(child), ".xml") {
				child = filepath.Join(child, "pom.xml")
			}
			if !set.within(child) || child == path {
				continue
			}
			if _, err := os.Stat(child); err != nil {
				*warnings = append(*warnings, fmt.Sprintf("%s: module %s has no POM at %s", path, m, child))
				continue
			}
			if prev, ok := aggregator[child]; !ok || len(filepath.Dir(path)) > len(filepath.Dir(prev)) {
				aggregator[child] = path
			}
			queue = append(queue, child)
		}
	}
	sort.Strings(order)
	a.mu.Lock()
	for module, agg := range aggregator {
		a.aggregators[module] = agg
	}
	a.mu.Unlock()
	for _, path := range order {
		p := set.files[path]
		if p.artifactID != "" {
			set.byCoord[p.group()+":"+p.artifactID] = p
		}
	}

	// The settings.xml profiles and -P options apply to every project.
	settings := a.mavenSettings()
	argActive, argInactive := mavenArgsProfiles(os.Getenv("MAVEN_ARGS"))
	external := activeSettingsProfiles(settings, argActive, argInactive)
	active := append(slices.Clone(settings.activeProfiles), argActive...)
	proxies := a.mavenProxies()
	warn := warnOnce(warnings)
	if len(order) > 0 {
		for _, problem := range settings.problems {
			warn(problem)
		}
	}
	var projects []ecosystem.Project
	for _, path := range order {
		p := set.files[path]
		project := ecosystem.Project{
			Ecosystem: ecosystem.Maven, Manifest: path, Name: set.interpolate(p, p.artifactID), Tool: "maven",
			WorkspaceRoot: aggregator[path], Dependencies: []ecosystem.Dependency{},
			Platforms: javaPlatform(set.javaRelease(p)),
		}
		if project.Name == "" {
			project.Name = filepath.Base(filepath.Dir(path))
		}
		for _, d := range set.decls(p) {
			project.Dependencies = append(project.Dependencies, a.pomDependency(set, p, d))
		}
		project.Inputs = a.pomInputs(set, p, aggregator)
		a.setParentRelease(path, set.parentReleaseOf(p))
		repos := set.repositories(p, external, active, argInactive)
		a.setRepos(path, repos)
		a.setCreds(path, a.mavenCredentials(repos, warn))
		a.setProxy(path, proxies)
		projects = append(projects, project)
	}
	return projects
}

func (a *Adapter) pomDependency(set *pomSet, p *pomFile, d pomDecl) ecosystem.Dependency {
	dep := ecosystem.Dependency{Name: d.name(), Kind: d.kind, Role: mavenRole(d.kind), Spec: d.raw, VersionOwner: p.path}
	if module := set.byCoord[d.name()]; module != nil && module != p {
		if m := wholeProperty.FindStringSubmatch(d.raw); m != nil {
			dep.Via, dep.VersionRef = ecosystem.ViaProperty, m[1]
		}
		dep.EffectiveSpec = set.interpolate(p, d.raw)
		dep.Resolved = set.interpolate(module, module.effectiveVersion())
		dep.Edit.Reason = "module in this build"
		return dep
	}
	// Central, which every POM inherits; Assess reports a declared
	// repository that answers instead.
	dep.Source = a.central
	var info versionInfo
	if d.raw == "" {
		var who string
		info, who = set.managedVersion(p, d)
		info.reason = who
	} else {
		info = set.resolveVersion(p, d.raw, d.versionNode)
	}
	dep.EffectiveSpec = info.effective
	if info.ref != "" {
		dep.Via, dep.VersionRef = ecosystem.ViaProperty, info.ref
	}
	if dep.EffectiveSpec == "" && d.raw != "" && !strings.Contains(d.raw, "${") {
		dep.EffectiveSpec = d.raw
	}
	if info.owner != nil {
		dep.VersionOwner = info.owner.path
	}
	dep.Resolved = Versioning{}.Floor(dep.EffectiveSpec)
	dep.Pinned = pinnedSpec(dep.EffectiveSpec)
	dep.Held = !dep.Pinned && heldSpec(dep.EffectiveSpec)
	if info.reason != "" {
		dep.Edit.Reason = info.reason
	} else {
		dep.Edit.Supported = true
	}
	return dep
}

// pomInputs are the files whose change alters what Load reports for p: the
// POM, its ancestors (or where a missing parent would be), the aggregators
// that list it as a module, the settings.xml files whose mirrors, servers,
// profiles, and proxies apply, and settings-security.xml.
func (a *Adapter) pomInputs(set *pomSet, p *pomFile, aggregator map[string]string) []string {
	chain := set.chain(p)
	var out []string
	for _, q := range chain {
		out = appendUnique(out, q.path)
	}
	if path := set.parentPath(chain[len(chain)-1]); path != "" {
		out = appendUnique(out, path)
	}
	for agg := aggregator[p.path]; agg != "" && !slices.Contains(out, agg); agg = aggregator[agg] {
		out = append(out, agg)
	}
	for _, path := range []string{a.mavenSettingsPath(), a.mavenGlobalSettingsPath(), a.mavenSecurityPath()} {
		if path != "" {
			out = appendUnique(out, path)
		}
	}
	return out
}

func appendUnique(values []string, v string) []string {
	for _, existing := range values {
		if existing == v {
			return values
		}
	}
	return append(values, v)
}
