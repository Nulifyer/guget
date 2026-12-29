package msbuild

import (
	"slices"
	"strings"
)

// FrameworkUse is a package reference as the evaluation for one target
// framework declares it. A project with one evaluation for all its
// frameworks has one use per package, for its framework (or "").
type FrameworkUse struct {
	Framework string
	Package
}

// VersionSite is a place where a package's version is written, with the
// target frameworks whose restore reads it.
type VersionSite struct {
	Site
	// Frameworks are the target frameworks whose evaluation takes the
	// version from here, or nil when one evaluation serves every framework
	// of the project.
	Frameworks []string
}

// PackageVersions is where one package's version is written for a project.
type PackageVersions struct {
	// Sites are every place restore may take the version from: one for a
	// version written once, more for declarations under conditions, per
	// framework, or repeated. Editing all of them moves the package.
	Sites []VersionSite
	// Unwritten says why some possible version is not written in any file,
	// so editing files cannot set it: it is computed by an expression, or
	// taken from a property no file defines.
	Unwritten string
	// Undecided says why the version cannot be told, whatever framework
	// reads it (Package.Undecided).
	Undecided string
}

// evaluationFrameworks returns the frameworks restore evaluates the project
// for separately, as NuGet's restore and MSBuild's inner builds do: those of
// TargetFrameworks, also when it names only one. A project with a
// TargetFramework alone is evaluated once, with nil.
func evaluationFrameworks(evaluation *Evaluation) []string {
	text, known, set := evaluation.Property("TargetFrameworks")
	switch {
	case set && known:
		return splitList(text)
	case set:
		// Assigned under a condition: every framework any assignment
		// names may be one restore uses.
		return evaluation.TargetFrameworks()
	}
	return nil
}

// onlyFramework is outer, a project's evaluation, or, when its
// TargetFrameworks names one framework, the evaluation for that one: the
// only one restore and build take packages from.
func onlyFramework(outer *Evaluation, options Options) (*Evaluation, error) {
	frameworks := evaluationFrameworks(outer)
	if len(frameworks) != 1 {
		return outer, nil
	}
	return evaluateFor(outer.ProjectPath, options, frameworks[0])
}

// evaluateFor evaluates the project at path with TargetFramework set as a
// global property, the way NuGet's restore does.
func evaluateFor(path string, options Options, framework string) (*Evaluation, error) {
	global := map[string]string{"TargetFramework": framework}
	for name, value := range options.GlobalProperties {
		if !strings.EqualFold(name, "TargetFramework") {
			global[name] = value
		}
	}
	options.GlobalProperties = global
	return Evaluate(path, options)
}

// frameworkUses evaluates the project once for each of several frameworks
// restore evaluates separately (evaluateFor), and returns every package each
// evaluation declares. With one framework the base evaluation's packages
// are the uses, for that framework (onlyFramework).
func frameworkUses(base *Evaluation, options Options) ([]FrameworkUse, []*Evaluation, error) {
	frameworks := evaluationFrameworks(base)
	if len(frameworks) < 2 {
		framework := ""
		if list := base.TargetFrameworks(); len(list) == 1 {
			framework = list[0]
		}
		uses := make([]FrameworkUse, 0, len(base.References))
		for _, pkg := range base.References {
			uses = append(uses, FrameworkUse{Framework: framework, Package: pkg})
		}
		return uses, nil, nil
	}
	var uses []FrameworkUse
	var evaluations []*Evaluation
	for _, framework := range frameworks {
		evaluation, err := evaluateFor(base.ProjectPath, options, framework)
		if err != nil {
			return nil, nil, err
		}
		evaluations = append(evaluations, evaluation)
		for _, pkg := range evaluation.References {
			uses = append(uses, FrameworkUse{Framework: framework, Package: pkg})
		}
	}
	return uses, evaluations, nil
}

// asRestored is pkg, a reference of a multi-target project's evaluation
// without a TargetFramework, with what uses, the evaluations restore runs,
// say of it: the first one's restore error, or none, and where that evaluation
// found no version, the first version a framework reads.
func asRestored(pkg Package, uses []FrameworkUse) Package {
	problem, declared := "", false
	for _, use := range uses {
		if !strings.EqualFold(use.ID, pkg.ID) {
			continue
		}
		declared = true
		if problem == "" {
			problem = use.Problem
		}
		if pkg.VersionSource == VersionNone && use.VersionSource != VersionNone {
			pkg.Version, pkg.VersionKnown, pkg.VersionOwner, pkg.VersionSource = use.Version, use.VersionKnown, use.VersionOwner, use.VersionSource
			pkg.Conditional = pkg.Conditional || use.Conditional
		}
	}
	if declared {
		pkg.Problem = problem
	}
	return pkg
}

// packageVersions gathers, from every framework's uses, where each
// package's version is written, by lowercase package ID. separate says the
// uses come from one evaluation per framework, so each site records the
// frameworks it serves.
func packageVersions(uses []FrameworkUse, separate bool) map[string]PackageVersions {
	out := make(map[string]PackageVersions)
	for _, use := range uses {
		if use.Implicit {
			continue
		}
		key := strings.ToLower(use.ID)
		versions, known := out[key]
		if !known || use.Undecided == "" {
			versions.Undecided = use.Undecided
		}
		if versions.Unwritten == "" {
			versions.Unwritten = use.Unwritten
		}
		for _, site := range use.Sites {
			at := slices.IndexFunc(versions.Sites, func(s VersionSite) bool { return s.Key() == site.Key() })
			if at < 0 {
				versions.Sites = append(versions.Sites, VersionSite{Site: site})
				at = len(versions.Sites) - 1
			}
			if separate && !slices.Contains(versions.Sites[at].Frameworks, use.Framework) {
				versions.Sites[at].Frameworks = append(versions.Sites[at].Frameworks, use.Framework)
			}
		}
		out[key] = versions
	}
	return out
}

// fileVersions is where the version of each package that the file at path
// declares itself is written (a central PackageVersion, a
// GlobalPackageReference, or a PackageReference in a shared .props file),
// by lowercase package ID, as static evaluation of the file alone finds
// it: its own text, or a property it or its imports define. A package the
// projects' frameworks read from other places than the file alone does, such
// as entries under a TargetFramework condition, has the places each framework
// reads. Files are read through read (see Options.ReadFile).
func fileVersions(path string, read func(string) ([]byte, error), frameworks []string) (map[string]PackageVersions, error) {
	uses, err := fileUses(path, Options{ReadFile: read}, "")
	if err != nil {
		return nil, err
	}
	out := packageVersions(uses, false)
	uses = nil
	for _, framework := range frameworks {
		own, err := fileUses(path, Options{ReadFile: read, GlobalProperties: map[string]string{"TargetFramework": framework}}, framework)
		if err != nil {
			return nil, err
		}
		uses = append(uses, own...)
	}
	for key, versions := range packageVersions(uses, true) {
		alone := out[key].Sites
		if len(alone) != len(versions.Sites) || slices.ContainsFunc(versions.Sites, func(s VersionSite) bool {
			return !slices.ContainsFunc(alone, func(a VersionSite) bool { return a.Key() == s.Key() })
		}) {
			out[key] = versions
		}
	}
	return out, nil
}

// fileUses are the packages the file at path declares itself, evaluated with
// options for framework, with where each version is written.
func fileUses(path string, options Options, framework string) ([]FrameworkUse, error) {
	e, err := runEvaluation(path, options)
	if err != nil {
		return nil, err
	}
	var uses []FrameworkUse
	for _, kind := range []string{typeReference, typeVersion, typeGlobal} {
		for _, it := range e.lists[kind] {
			var written origin
			open := false
			for _, name := range []string{"versionoverride", "version"} {
				if m := it.meta[name]; m != nil {
					written = written.union(m.origin)
					open = open || strings.Contains(m.Text, "$(")
				}
			}
			if it.file != e.projectPath && !slices.ContainsFunc(written.sites, func(s Site) bool { return s.File == e.projectPath }) {
				continue // declared in an import, not by the file itself
			}
			if !open {
				written.undecided = ""
			}
			uses = append(uses, FrameworkUse{Framework: framework, Package: Package{ID: it.id, Sites: written.sites, Unwritten: written.why, Undecided: written.undecided}})
		}
	}
	return uses, nil
}
