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
}

// evaluationFrameworks returns the frameworks restore evaluates the project
// for separately: those of a TargetFrameworks list of more than one, as
// NuGet's restore and MSBuild's inner builds do. A project with one
// framework is evaluated once, with nil.
func evaluationFrameworks(evaluation *Evaluation) []string {
	text, known, set := evaluation.Property("TargetFrameworks")
	var frameworks []string
	switch {
	case set && known:
		frameworks = splitList(text)
	case set:
		// Assigned under a condition: every framework any assignment
		// names may be one restore uses.
		frameworks = evaluation.TargetFrameworks()
	}
	if len(frameworks) < 2 {
		return nil
	}
	return frameworks
}

// frameworkUses evaluates the project once for each framework restore
// evaluates separately, with TargetFramework set as a global property the
// way NuGet's restore does, and returns every package each evaluation
// declares. Without separate frameworks the base evaluation's packages are
// the uses, for the project's framework.
func frameworkUses(base *Evaluation, options Options) ([]FrameworkUse, []*Evaluation, error) {
	frameworks := evaluationFrameworks(base)
	if frameworks == nil {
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
		inner := options
		inner.GlobalProperties = map[string]string{"TargetFramework": framework}
		for name, value := range options.GlobalProperties {
			if !strings.EqualFold(name, "TargetFramework") {
				inner.GlobalProperties[name] = value
			}
		}
		evaluation, err := Evaluate(base.ProjectPath, inner)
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
		versions := out[key]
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
// it: its own text, or a property it or its imports define. Files are read
// through read (see Options.ReadFile).
func fileVersions(path string, read func(string) ([]byte, error)) (map[string]PackageVersions, error) {
	e, err := runEvaluation(path, Options{ReadFile: read})
	if err != nil {
		return nil, err
	}
	out := make(map[string]PackageVersions)
	for _, kind := range []string{typeReference, typeVersion, typeGlobal} {
		for _, it := range e.lists[kind] {
			var written origin
			for _, name := range []string{"versionoverride", "version"} {
				if m := it.meta[name]; m != nil {
					written = written.union(m.origin)
				}
			}
			if it.file != e.projectPath && !slices.ContainsFunc(written.sites, func(s Site) bool { return s.File == e.projectPath }) {
				continue // declared in an import, not by the file itself
			}
			key := strings.ToLower(it.id)
			versions := out[key]
			if versions.Unwritten == "" {
				versions.Unwritten = written.why
			}
			for _, site := range written.sites {
				if !slices.ContainsFunc(versions.Sites, func(s VersionSite) bool { return s.Key() == site.Key() }) {
					versions.Sites = append(versions.Sites, VersionSite{Site: site})
				}
			}
			out[key] = versions
		}
	}
	return out, nil
}
