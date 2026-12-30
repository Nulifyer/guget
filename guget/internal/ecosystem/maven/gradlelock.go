package maven

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/toml"
)

// guget writes a Java project's gradle.lockfile itself after an edit, as
// Gradle's dependencies --update-locks with the changed modules would
// (gradleresolve.go), byte for byte, and refuses the builds whose
// resolution depends on what it does not read: plugins other than Gradle's
// own Java ones, build logic (buildSrc, included builds, script plugins,
// convention plugins), resolution rules, substitutions, exclusions and
// capabilities declared in the build, project dependencies, strict and
// rich versions. Before writing, it resolves the build as it was and
// requires that to give the lockfile as it is, or does so with the
// declarations at their locked versions, for a script edited since: a
// lock that build logic guget does not see added to is left to Gradle.
// buildscript-gradle.lockfile and settings-gradle.lockfile lock the
// build's plugins, which guget does not resolve: an edit that leaves the
// plugins and the buildscript classpath alone leaves them as they are.

var _ ecosystem.LockWriter = (*Adapter)(nil)

const (
	gradleLockfile      = "gradle.lockfile"
	buildscriptLockfile = "buildscript-gradle.lockfile"
	settingsLockfile    = "settings-gradle.lockfile"
)

// WritesLock reports whether guget writes lockfile: Gradle's dependency
// lockfiles.
func (a *Adapter) WritesLock(lockfile string) bool {
	switch filepath.Base(lockfile) {
	case gradleLockfile, buildscriptLockfile, settingsLockfile:
		return true
	}
	return false
}

// lockOwner is the manifest of the Gradle project Load found lockfile for.
func (a *Adapter) lockOwner(lockfile string) (string, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for manifest, locks := range a.locks {
		for _, l := range locks {
			if filepath.Clean(l) == filepath.Clean(lockfile) {
				return manifest, true
			}
		}
	}
	return "", false
}

// WriteLock writes an existing Gradle lockfile after changes, with moves
// made. It never creates one.
func (a *Adapter) WriteLock(ctx context.Context, lockfile string, changes []edit.Change, moves []ecosystem.LockMove) (edit.Change, []string, bool, string, error) {
	base := filepath.Base(lockfile)
	if !a.WritesLock(lockfile) {
		return edit.Change{}, nil, false, base + " is written by its tool", nil
	}
	before, err := os.ReadFile(lockfile)
	if errors.Is(err, os.ErrNotExist) {
		return edit.Change{}, nil, false, "", nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	manifest, ok := a.lockOwner(lockfile)
	if !ok {
		return edit.Change{}, nil, false, "guget found no project for it", nil
	}
	read := func(path string) ([]byte, error) {
		for i := len(changes) - 1; i >= 0; i-- {
			if filepath.Clean(changes[i].Path) == filepath.Clean(path) && !changes[i].Delete {
				return changes[i].After, nil
			}
		}
		return os.ReadFile(path)
	}
	project := ecosystem.Project{Ecosystem: ecosystem.Maven, Manifest: manifest, Tool: "gradle", Lockfile: lockfile}
	after, held, err := a.writeGradleLock(ctx, project, lockfile, before, read, func(path string) ([]byte, error) { return edit.ReadBefore(changes, path) }, moves)
	if why, ok := refusalOf(err); ok {
		return edit.Change{}, nil, false, why, nil
	}
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	if string(after) == string(before) {
		return edit.Change{}, held, true, "", nil
	}
	change, err := edit.NewChange(lockfile, before, after)
	if err != nil {
		return edit.Change{}, nil, false, "", err
	}
	return change, held, true, "", nil
}

func (a *Adapter) writeGradleLock(ctx context.Context, project ecosystem.Project, lockfile string, before []byte, read, readOld func(string) ([]byte, error), moves []ecosystem.LockMove) ([]byte, []string, error) {
	ref := a.gradleTarget(project)
	oldIn, err := a.gradleLockInputs(project, ref, readOld)
	if err != nil {
		return nil, nil, err
	}
	newIn, err := a.gradleLockInputs(project, ref, read)
	if err != nil {
		return nil, nil, err
	}
	base := filepath.Base(lockfile)
	if !slices.Equal(oldIn.buildLogic, newIn.buildLogic) {
		if base != gradleLockfile || len(a.locksOf(project)) > 1 {
			return nil, nil, refuse("the edit changes plugins or the buildscript classpath, which %s locks", scriptLockOf(a.locksOf(project)))
		}
	}
	for _, m := range moves {
		if !strings.Contains(m.Name, ":") {
			return nil, nil, refuse("plugin %s moves", m.Name)
		}
	}
	if base != gradleLockfile {
		// The edit leaves the plugins and the classpath as they are.
		return before, nil, nil
	}
	lock, err := parseGradleLock(before)
	if err != nil {
		return nil, nil, err
	}
	gradleVersion, err := wrapperVersion(ref.dir)
	if err != nil {
		return nil, nil, err
	}
	confs := len(javaLockConfs)
	for _, c := range lock.confs {
		if _, ok := lockConfNamed(c); ok {
			continue
		}
		// Gradle 7 locks the signing plugin's signatures, which holds no
		// dependencies: one declared there is refused as a configuration
		// guget does not resolve.
		if c == signaturesConf && gradleCompare(gradleVersion, "8") < 0 && oldIn.signing && newIn.signing && len(lock.entries[c]) == 0 {
			confs++
			continue
		}
		return nil, nil, refuse("it locks %s, which guget does not resolve", c)
	}
	if newIn.lockAll && len(lock.confs) != confs {
		return nil, nil, refuse("it lacks configurations lockAllConfigurations locks")
	}
	update := map[string]bool{}
	for _, m := range moves {
		update[m.Name] = true
	}
	for _, key := range changedDecls(oldIn.decls, newIn.decls) {
		update[key] = true
	}
	ctx = withProxy(ctx, a.proxyFor(project))
	lr := a.newLockResolver(project, newIn.jvm, minJVMOf(gradleVersion))
	// The build as it was must give the lockfile as it is, or the build
	// with the declarations the lockfile was written for.
	behind := false
	if err := lr.gives(ctx, lock, oldIn.decls); err != nil {
		if _, ok := refusalOf(err); !ok {
			return nil, nil, err
		}
		decls := lockedDecls(lock, oldIn.decls)
		if len(changedDecls(oldIn.decls, decls)) == 0 || lr.gives(ctx, lock, decls) != nil {
			return nil, nil, err
		}
		behind = true
	}
	if oldIn.jvm != newIn.jvm {
		return nil, nil, refuse("the edit changes the Java version")
	}
	now, err := lr.resolveAll(ctx, lock, newIn.decls, update)
	if err != nil {
		return nil, nil, err
	}
	var held []string
	for _, m := range moves {
		got := newestLocked(lock.confs, now, m.Name)
		if got == "" || got == m.Version || m.Version == "" {
			continue
		}
		if m.Refresh || gradleCompare(got, m.Version) < 0 {
			return nil, nil, refuse("Gradle would lock %s at %s", m.Name, got)
		}
		does := "goes to"
		if lock.version(m.Name) == got {
			does = "stays at"
		}
		held = append(held, fmt.Sprintf("%s %s %s: another dependency asks for %s", m.Name, does, got, got))
	}
	if behind {
		if names := gaveWay(lock, now, update); len(names) > 0 {
			logging.Info("%s: old entries removed to resolve: %s", base, strings.Join(names, ", "))
		}
	}
	return formatGradleLock(gradleLockHeader(gradleVersion, ref.path), lock.confs, now), held, nil
}

// gives refuses unless decls, with lock's entries, resolve to lock.
func (lr *lockResolver) gives(ctx context.Context, lock *gradleLock, decls []lockDecl) error {
	was, err := lr.resolveAll(ctx, lock, decls, nil)
	if err != nil {
		return err
	}
	for _, c := range lock.confs {
		if diff := lockDiff(lock.entries[c], was[c]); diff != "" {
			return refuse("guget's resolution of %s differs from it (%s)", c, diff)
		}
	}
	return nil
}

// lockedDecls are decls as they were when Gradle wrote lock, as far as it
// shows: each at its locked version, without the dependencies it does not
// lock. A build script edited since then differs from it only there. A
// module lock holds that nothing brings in stays a difference: a removed
// declaration looks the same as one that build logic adds.
func lockedDecls(lock *gradleLock, decls []lockDecl) []lockDecl {
	var out []lockDecl
	for _, d := range decls {
		var confs []string
		for _, name := range lock.confs {
			if conf, ok := lockConfNamed(name); ok && slices.Contains(conf.from, d.conf) {
				confs = append(confs, name)
			}
		}
		v := newestLocked(confs, lock.entries, d.name)
		switch {
		case v == "" && len(confs) > 0 && !d.constraint:
			continue
		case v != "" && d.spec != "" && d.spec != v:
			d.spec, d.sel = v, gradleSelector{text: v, kind: selExact}
		}
		out = append(out, d)
	}
	return out
}

// gaveWay names the modules now holds at another version than lock, other
// than those of update.
func gaveWay(lock *gradleLock, now map[string]map[string]string, update map[string]bool) []string {
	names := map[string]string{}
	for _, c := range lock.confs {
		for key, v := range lock.entries[c] {
			if to, ok := now[c][key]; ok && to != v && !update[key] {
				names[key] = v
			}
		}
	}
	return sortedKeys(names)
}

// minJVMOf is the lowest Java the Gradle at version runs on.
func minJVMOf(version string) int {
	if gradleCompare(version, "9") < 0 {
		return 8
	}
	return 17
}

func scriptLockOf(locks []string) string {
	for _, l := range locks {
		if base := filepath.Base(l); base != gradleLockfile {
			return base
		}
	}
	return buildscriptLockfile
}

// resolveAll resolves each of lock's configurations from decls, with the
// lock's entries, except those of update, as required versions.
func (lr *lockResolver) resolveAll(ctx context.Context, lock *gradleLock, decls []lockDecl, update map[string]bool) (map[string]map[string]string, error) {
	out := make(map[string]map[string]string, len(lock.confs))
	errs := make([]error, len(lock.confs))
	results := make([]map[string]string, len(lock.confs))
	var wg sync.WaitGroup
	for i, name := range lock.confs {
		conf, ok := lockConfNamed(name)
		if !ok {
			results[i] = map[string]string{} // signatures
			continue
		}
		var roots []lockEdge
		for _, d := range decls {
			if slices.Contains(conf.from, d.conf) {
				roots = append(roots, lockEdge{key: d.name, sel: d.sel, platform: d.platform, constraint: d.constraint})
			}
		}
		for _, key := range sortedKeys(lock.entries[name]) {
			if !update[key] {
				roots = append(roots, lockEdge{key: key, sel: gradleSelector{text: lock.entries[name][key], kind: selExact}, constraint: true, fromLock: true})
			}
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = lr.resolveConf(ctx, conf, roots)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i := range errs {
		if why, ok := refusalOf(errs[i]); ok {
			return nil, refuse("%s", why)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	for i, name := range lock.confs {
		out[name] = results[i]
	}
	return out, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// lockDiff names the first difference between a lock's entries and a
// resolution, or "".
func lockDiff(locked, resolved map[string]string) string {
	for _, key := range sortedKeys(locked) {
		if v, ok := resolved[key]; !ok {
			return key + " is not in the graph"
		} else if v != locked[key] {
			return key + " resolves to " + v
		}
	}
	for _, key := range sortedKeys(resolved) {
		if _, ok := locked[key]; !ok {
			return key + ":" + resolved[key] + " is not locked"
		}
	}
	return ""
}

// gradleLock is a gradle.lockfile as Gradle reads it: each configuration's
// locked modules.
type gradleLock struct {
	confs   []string                     // sorted
	entries map[string]map[string]string // conf -> group:artifact -> version
}

// version is the newest version l locks module at, or "".
func (l *gradleLock) version(module string) string { return newestLocked(l.confs, l.entries, module) }

// newestLocked is the newest version entries, by configuration, have of
// module, or "".
func newestLocked(confs []string, entries map[string]map[string]string, module string) string {
	newest := ""
	for _, c := range confs {
		if v, ok := entries[c][module]; ok && (newest == "" || gradleCompare(v, newest) > 0) {
			newest = v
		}
	}
	return newest
}

// LockedVersion is the newest version data, the content of project's
// gradle.lockfile, holds of project.Dependencies[index], or "".
func (a *Adapter) LockedVersion(project ecosystem.Project, index int, _ string, data []byte) string {
	lock, err := parseGradleLock(data)
	if err != nil {
		return ""
	}
	return lock.version(project.Dependencies[index].Name)
}

// parseGradleLock reads a lockfile as Gradle's LockFileReaderWriter does:
// lines that are not empty and do not start with # are
// group:artifact:version=conf,conf, and empty=conf,conf lists the
// configurations that lock nothing.
func parseGradleLock(data []byte) (*gradleLock, error) {
	l := &gradleLock{entries: map[string]map[string]string{}}
	seen := map[string]bool{}
	addConf := func(c string) {
		if !seen[c] {
			seen[c] = true
			l.confs = append(l.confs, c)
			l.entries[c] = map[string]string{}
		}
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "empty="); ok {
			if rest != "" {
				for _, c := range strings.Split(rest, ",") {
					addConf(c)
				}
			}
			continue
		}
		coord, confs, ok := strings.Cut(line, "=")
		parts := strings.Split(coord, ":")
		if !ok || strings.Contains(confs, "=") || len(parts) != 3 || confs == "" {
			return nil, refuse("it has a line Gradle does not read: %q", line)
		}
		key := parts[0] + ":" + parts[1]
		for _, c := range strings.Split(confs, ",") {
			addConf(c)
			if v, dup := l.entries[c][key]; dup && v != parts[2] {
				return nil, refuse("it locks %s twice in %s", key, c)
			}
			l.entries[c][key] = parts[2]
		}
	}
	slices.SortFunc(l.confs, compareUTF16)
	return l, nil
}

// formatGradleLock writes a lockfile as Gradle's LockFileReaderWriter
// does: the header, each module once, sorted, with its configurations
// sorted, then empty= and the configurations that lock nothing; "\n"
// line ends on every system.
func formatGradleLock(header []string, confs []string, state map[string]map[string]string) []byte {
	byEntry := map[string][]string{}
	var empty []string
	for _, c := range confs {
		if len(state[c]) == 0 {
			empty = append(empty, c)
			continue
		}
		for key, v := range state[c] {
			entry := key + ":" + v
			byEntry[entry] = append(byEntry[entry], c)
		}
	}
	entries := make([]string, 0, len(byEntry))
	for e := range byEntry {
		entries = append(entries, e)
	}
	slices.SortFunc(entries, compareUTF16)
	var b strings.Builder
	for _, h := range header {
		b.WriteString(h + "\n")
	}
	for _, e := range entries {
		cs := byEntry[e]
		slices.SortFunc(cs, compareUTF16)
		b.WriteString(e + "=" + strings.Join(cs, ",") + "\n")
	}
	slices.SortFunc(empty, compareUTF16)
	b.WriteString("empty=" + strings.Join(empty, ",") + "\n")
	return []byte(b.String())
}

// gradleLockHeader is the header the Gradle at version writes for the
// project at path; 9.6 added the line saying how to regenerate it.
func gradleLockHeader(version, path string) []string {
	h := []string{
		"# This is a Gradle generated file for dependency locking.",
		"# Manual edits can break the build and are not advised.",
		"# This file is expected to be part of source control.",
	}
	if gradleCompare(version, "9.6") >= 0 {
		task := ":dependencies"
		if path != ":" {
			task = path + ":dependencies"
		}
		h = append(h, "# To regenerate this file, run: ./gradlew "+task+" --write-locks")
	}
	return h
}

var wrapperDistribution = regexp.MustCompile(`(?m)^\s*distributionUrl\s*[=:].*?gradle-([0-9][0-9A-Za-z.\-]*?)-(?:bin|all)\.zip\s*$`)

// wrapperVersion is the Gradle version the build's wrapper runs, which
// decides the lockfile's header. The writer covers Gradle 7.6 to 9, and
// refuses a build without a wrapper. Before 7.6, Gradle resolves differently
// (catalogs need a feature preview before 7.4, and options.release on
// compileJava reaches the test classpaths in 7.0).
func wrapperVersion(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "gradle", "wrapper", "gradle-wrapper.properties"))
	if err != nil {
		return "", refuse("the build has no Gradle wrapper naming its Gradle version")
	}
	m := wrapperDistribution.FindSubmatch(data)
	if m == nil {
		return "", refuse("gradle-wrapper.properties names no Gradle version")
	}
	v := string(m[1])
	switch {
	case strings.Contains(v, "-"):
		return "", refuse("Gradle %s is a pre-release", v)
	case gradleCompare(v, "7.6") < 0 || gradleCompare(v, "10") >= 0:
		return "", refuse("guget writes the lockfiles of Gradle 7.6 to 9, not %s", v)
	}
	return v, nil
}

// lockDecl is one dependency or constraint the project declares in a
// configuration the lock writer resolves.
type lockDecl struct {
	conf, name string
	spec       string
	sel        gradleSelector
	platform   bool
	constraint bool
}

func (d lockDecl) String() string {
	return fmt.Sprintf("%s %s %s %v %v", d.conf, d.name, d.spec, d.platform, d.constraint)
}

// changedDecls are the modules whose declarations differ between old and
// now: the modules Gradle's --update-locks would be given.
func changedDecls(old, now []lockDecl) []string {
	of := func(decls []lockDecl) map[string][]string {
		out := map[string][]string{}
		for _, d := range decls {
			out[d.name] = append(out[d.name], d.String())
		}
		for k := range out {
			slices.Sort(out[k])
		}
		return out
	}
	a, b := of(old), of(now)
	var out []string
	for k, v := range a {
		if !slices.Equal(v, b[k]) {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// lockInputs is what the lock writer reads of a project's build.
type lockInputs struct {
	decls []lockDecl
	// buildLogic lists the plugin and buildscript classpath declarations,
	// which the build's other lockfiles lock.
	buildLogic []string
	jvm        int
	lockAll    bool
	signing    bool
}

// signaturesConf is the signing plugin's configuration, which Gradle 7
// locks.
const signaturesConf = "signatures"

// corePlugins are the plugins the writer knows the configurations of:
// Gradle's Java plugins, plugins that add no dependencies, and the code
// quality plugins, which resolve only configurations of their own
// (checkstyle, pmd, jacocoAgent): a lockfile that locks those is refused
// as a configuration guget does not resolve.
var corePlugins = map[string]bool{
	"java": true, "java-library": true, "application": true, "maven-publish": true, "signing": true,
	"idea": true, "eclipse": true, "base": true, "checkstyle": true, "pmd": true, "jacoco": true,
	"org.gradle.java": true, "org.gradle.java-library": true, "org.gradle.application": true,
	"org.gradle.maven-publish": true, "org.gradle.signing": true, "org.gradle.idea": true, "org.gradle.eclipse": true,
	"org.gradle.checkstyle": true, "org.gradle.pmd": true, "org.gradle.jacoco": true,
}

// settingsPlugins are settings plugins that do not change dependency
// resolution.
var settingsPlugins = map[string]bool{
	"org.gradle.toolchains.foojay-resolver-convention": true, "org.gradle.toolchains.foojay-resolver": true,
	"com.gradle.develocity": true, "com.gradle.enterprise": true,
}

// resolutionRules are build-script calls that change dependency
// resolution in ways the writer does not model.
var resolutionRules = map[string]bool{
	"force": true, "eachDependency": true, "dependencySubstitution": true, "substitute": true, "componentSelection": true,
	"capabilitiesResolution": true, "failOnVersionConflict": true, "preferProjectModules": true, "useVersion": true,
	"useTarget": true, "failOnDynamicVersions": true, "failOnChangingVersions": true, "failOnNonReproducibleResolution": true,
	"ignoredDependencies": true, "lockFile": true, "extendsFrom": true, "requireCapability": true, "requireCapabilities": true,
	"capabilities": true, "attributesSchema": true, "withModule": true, "allVariants": true,
	"withVariant": true, "addVariant": true, "registerTransform": true, "artifactTypes": true, "testFixtures": true,
	"enforcedPlatform": true, "useJUnitJupiter": true, "useJUnit": true, "useTestNG": true, "useSpock": true,
	"useKotlinTest": true, "suites": true, "registerFeature": true,
	"replacedBy": true, "variantOf": true, "targetConfiguration": true,
}

// resolutionBlocks are calls that change resolution only inside a
// dependencies or configurations block: elsewhere (jar { manifest {
// attributes } }, from components.java) they mean something else.
var resolutionBlocks = map[string]bool{"attributes": true, "exclude": true, "components": true, "transitive": true, "isTransitive": true}

// gradleLockInputs reads project's build as read returns its files: the
// declarations of the configurations the writer resolves, refusing what it
// does not cover.
func (a *Adapter) gradleLockInputs(project ecosystem.Project, ref gradleRef, read func(string) ([]byte, error)) (*lockInputs, error) {
	readScript := func(path string) (*script, error) {
		data, err := read(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return lexScript(path, data), nil
	}
	readProps := func(path string) (*propsFile, error) {
		data, err := read(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return parseProperties(path, data), nil
	}
	if !isBuild(filepath.Base(project.Manifest)) {
		return nil, refuse("the project has no build script")
	}
	if fileExists(filepath.Join(ref.dir, "buildSrc")) {
		return nil, refuse("buildSrc adds build logic")
	}
	var settings *script
	for _, name := range []string{"settings.gradle.kts", "settings.gradle"} {
		if p := filepath.Join(ref.dir, name); fileExists(p) {
			s, err := readScript(p)
			if err != nil {
				return nil, err
			}
			settings = s
			break
		}
	}
	info := settingsInfo{catalogs: map[string]string{}}
	if settings != nil {
		info = settings.settings()
		if len(info.includeBuilds) > 0 {
			return nil, refuse("the build includes other builds")
		}
	}
	s, err := readScript(project.Manifest)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, refuse("%s is missing", filepath.Base(project.Manifest))
	}
	root := s
	if ref.path != ":" {
		if rootPath := buildFile(ref.dir); rootPath != "" {
			if root, err = readScript(rootPath); err != nil {
				return nil, err
			}
		} else {
			root = nil
		}
	}
	catalogs := map[string]*catalog{}
	for name, path := range catalogPaths(ref.dir, info.catalogs) {
		if !fileExists(path) {
			continue
		}
		data, err := read(path)
		if err != nil {
			return nil, err
		}
		doc, err := toml.Parse(data)
		if err != nil {
			return nil, refuse("%s: %v", filepath.Base(path), err)
		}
		catalogs[name] = buildCatalog(name, path, doc)
	}
	rootProps, err := readProps(filepath.Join(ref.dir, "gradle.properties"))
	if err != nil {
		return nil, err
	}
	props := rootProps
	if ref.path != ":" {
		if props, err = readProps(filepath.Join(filepath.Dir(project.Manifest), "gradle.properties")); err != nil {
			return nil, err
		}
	}
	b := &gradleBuild{dir: ref.dir, settings: settings, rootScript: root, catalogs: catalogs, rootProps: rootProps, localPlugins: map[string]string{}}
	gp := &gradleProject{path: ref.path, dir: filepath.Dir(project.Manifest), manifest: project.Manifest, script: s, props: props}
	in := &lockInputs{jvm: gradleJavaRelease(b, gp)}

	scripts := []*script{s}
	if root != nil && root != s {
		scripts = append(scripts, root)
	}
	locking := false
	for _, sc := range scripts {
		if err := checkScript(sc, sc == s); err != nil {
			return nil, err
		}
		if taskJavaSetting(sc) {
			return nil, refuse("%s sets the Java version of single tasks", filepath.Base(sc.path))
		}
		for _, t := range sc.toks {
			if t.kind != tIdent {
				continue
			}
			switch t.text {
			case "dependencyLocking", "activateDependencyLocking":
				locking = true
			case "lockAllConfigurations":
				locking, in.lockAll = true, true
			}
		}
	}
	if !locking {
		return nil, refuse("guget finds no dependencyLocking in the build scripts")
	}
	if len(s.projectDeps(func(int) bool { return true })) > 0 {
		return nil, refuse("the project depends on other projects of the build")
	}
	// Plugins: the project's, those the root script applies to every
	// project, and the settings'.
	plugins := append(s.appliedPlugins(), barePlugins(s)...)
	if root != nil && root != s {
		for _, id := range root.appliedPlugins() {
			plugins = append(plugins, id)
		}
	}
	java := false
	for _, id := range plugins {
		if !corePlugins[id] {
			return nil, refuse("plugin %s can change dependency resolution", id)
		}
		java = java || strings.TrimPrefix(id, "org.gradle.") == "java" || strings.TrimPrefix(id, "org.gradle.") == "java-library"
		in.signing = in.signing || strings.TrimPrefix(id, "org.gradle.") == "signing"
	}
	if settings != nil {
		for _, d := range settings.decls() {
			if d.plugin && !settingsPlugins[d.name] {
				return nil, refuse("settings plugin %s can change dependency resolution", d.name)
			}
			in.buildLogic = append(in.buildLogic, "settings "+d.name+" "+d.ver.text)
		}
		for _, id := range settings.appliedPlugins() {
			if !settingsPlugins[id] {
				return nil, refuse("settings plugin %s can change dependency resolution", id)
			}
		}
	}
	for _, d := range s.decls() {
		if !d.plugin && !s.underBlock(d.at, "buildscript") {
			continue
		}
		for _, dep := range a.gradleDependencies(b, gp, s, d) {
			if d.plugin && !corePlugins[dep.Name] {
				return nil, refuse("plugin %s can change dependency resolution", dep.Name)
			}
			in.buildLogic = append(in.buildLogic, dep.Kind+" "+dep.Name+" "+dep.EffectiveSpec)
		}
	}
	if !java {
		return nil, refuse("the project applies neither java nor java-library")
	}
	for _, d := range s.decls() {
		if d.plugin || s.underBlock(d.at, "buildscript") {
			continue
		}
		for _, outer := range []string{"allprojects", "subprojects", "configure", "project"} {
			if s.underBlock(d.at, outer) {
				return nil, refuse("%s declares dependencies in %s { }", filepath.Base(s.path), outer)
			}
		}
		if s.reach(d.at).others() {
			return nil, refuse("%s declares dependencies for other projects", filepath.Base(s.path))
		}
		conf := s.toks[d.at].text
		if !declaringConfs[conf] {
			return nil, refuse("configuration %s", conf)
		}
		if hasClosure(s, d.at) {
			return nil, refuse("a dependency in %s has a configuration block", conf)
		}
		constraint := s.inBlock(d.at, "constraints")
		for _, dep := range a.gradleDependencies(b, gp, s, d) {
			if dep.Pinned {
				return nil, refuse("%s has a strict version", dep.Name)
			}
			spec := dep.EffectiveSpec
			if r := dep.Edit.Reason; r != "" && spec != "" && !strings.HasPrefix(r, "version range") && !strings.HasPrefix(r, "dynamic version") {
				return nil, refuse("%s: %s", dep.Name, r)
			}
			sel := gradleSelector{kind: selExact}
			if spec != "" {
				var ok bool
				if sel, ok = parseGradleSelector(spec); !ok {
					return nil, refuse("%s asks for %q", dep.Name, spec)
				}
			} else if r := dep.Edit.Reason; r != "" && r != "no version declared" && r != "version managed by a platform or plugin" {
				return nil, refuse("%s: %s", dep.Name, r)
			}
			in.decls = append(in.decls, lockDecl{conf: conf, name: dep.Name, spec: spec, sel: sel, platform: d.kind == "platform", constraint: constraint})
		}
	}
	slices.Sort(in.buildLogic)
	return in, nil
}

// checkScript refuses a build script with build logic the writer does not
// read: resolution rules, script plugins, exclusions in dependencies or
// configurations, and, for the root script of another project, the
// dependencies it gives every project.
// taskJavaSetting reports whether s sets a Java version other than for
// the whole project (in java { } or at the top level): a compile task's
// own options.release or targetCompatibility sets the Java version of
// that source set's classpaths alone.
func taskJavaSetting(s *script) bool {
	for i := 0; i < len(s.toks); i++ {
		if s.toks[i].kind != tIdent || (i > 0 && s.isPunct(i-1, ".")) {
			continue
		}
		chain, _ := s.identChain(i)
		chain = strings.TrimSuffix(strings.TrimSuffix(chain, ".set"), ".value")
		switch javaSettingOf(chain) {
		case settingRelease, settingTarget, settingSource:
		default:
			continue
		}
		if head, _, ok := strings.Cut(chain, "."); ok && head != "java" && head != "options" {
			return true
		}
		if strings.HasPrefix(chain, "options.") {
			return true // a compile task's options
		}
		for b := s.toks[i].block; b >= 0; b = s.blocks[b].parent {
			if s.blocks[b].label != "java" {
				return true
			}
		}
	}
	return false
}

func checkScript(s *script, own bool) error {
	name := filepath.Base(s.path)
	for i, t := range s.toks {
		if t.kind != tIdent {
			continue
		}
		inResolution := s.underBlock(i, "dependencies") || s.underBlock(i, "configurations") ||
			(i >= 2 && s.isPunct(i-1, ".") && (s.isIdent(i-2, "dependencies") || s.isIdent(i-2, "configurations")))
		switch {
		case resolutionRules[t.text]:
			return refuse("%s uses %s", name, t.text)
		case resolutionBlocks[t.text] && inResolution:
			return refuse("%s uses %s", name, t.text)
		case t.text == "apply" && (s.isIdent(i+1, "from") || s.isPunct(i+1, "(") && s.isIdent(i+2, "from")):
			return refuse("%s applies a script plugin", name)
		case !own && t.text == "dependencies" && (s.underBlock(i, "allprojects") || s.underBlock(i, "subprojects")):
			return refuse("%s declares dependencies for every project", name)
		case !own && t.text == "dependencies" && s.isPunct(i+1, "{") && i+2 < len(s.toks) && s.reach(i+2).others():
			return refuse("%s declares dependencies for other projects", name)
		}
	}
	return nil
}

// barePlugins are the core plugins a Kotlin script applies by name in its
// plugins block: java, `java-library`.
func barePlugins(s *script) []string {
	var out []string
	for i, t := range s.toks {
		if t.kind != tIdent || !s.statementStart(i) || !s.inBlock(i, "plugins") {
			continue
		}
		if t.text == "id" || t.text == "kotlin" || t.text == "alias" || t.text == "apply" || t.text == "version" {
			continue
		}
		if j := i + 1; j < len(s.toks) && (s.toks[j].kind == tNL || s.isPunct(j, "}") || s.isPunct(j, ";")) {
			out = append(out, t.text)
		}
	}
	return out
}

// hasClosure reports whether the declaration starting at token at has a
// configuration block: implementation("g:a:v") { ... }.
func hasClosure(s *script, at int) bool {
	depth := 0
	for j := at + 1; j < len(s.toks); j++ {
		t := s.toks[j]
		switch {
		case t.kind == tNL && depth == 0:
			// A block may open on the next line after the call's
			// closing parenthesis.
			k := s.skipNL(j)
			return s.isPunct(k, "{") && s.isPunct(j-1, ")")
		case s.isPunct(j, "(") || s.isPunct(j, "["):
			depth++
		case s.isPunct(j, ")") || s.isPunct(j, "]"):
			depth--
		case s.isPunct(j, ";") && depth == 0, s.isPunct(j, "}") && depth == 0:
			return false
		case s.isPunct(j, "{") && depth == 0:
			return true
		}
	}
	return false
}
