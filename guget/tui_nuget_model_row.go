package main

import (
	"errors"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/updates"
)

// This file is a temporary converter from a NuGet packageRow to model.Row,
// so the detail panel's shared sections (tui_detail.go) read NuGet rows the
// way they read every other ecosystem's. It fills only what those sections
// read. It goes away when NuGet loads through its adapter into the shared
// workspace (design/wave2.md §5, step 9g).

// nugetDetailAdapter gives converted rows NuGet's Info and Versioning. It
// never loads, assesses, or edits anything.
var nugetDetailAdapter = nuget.New(nuget.Options{})

// nugetModelRow is row as model.Row. In a project, its one reference is the
// selected project's declaration; in All Projects, every project's
// declaration of the package.
func (m *App) nugetModelRow(row packageRow) model.Row {
	var refs []model.Ref
	var dep ecosystem.Dependency
	if sel := m.selectedProject(); sel != nil {
		dep = nugetDependency(sel, row.ref)
		dep.Notes = nugetReferenceNotes(sel, row.ref)
		refs = []model.Ref{nugetModelRef(sel, dep)}
	} else {
		refs = m.nugetDeclarationRefs(row.ref.Name)
		// The merged row's own declaration names the package at its
		// newest version, as the list's row does.
		dep = ecosystem.Dependency{Name: row.ref.Name, Kind: "PackageReference", Spec: row.ref.Version.String(), EffectiveSpec: row.ref.Version.String()}
	}
	if len(refs) == 0 {
		refs = []model.Ref{nugetModelRef(&ParsedProject{}, dep)}
	}

	mr := model.Row{
		Ecosystem: ecosystem.NuGet,
		Name:      row.ref.Name,
		Refs:      refs,
		Dep:       dep,
		Source:    row.source,
		Newest:    row.ref.Version.String(),
		Diverged:  row.diverged,
	}
	current := row.effectiveVersion()
	if current.IsValid() {
		mr.Current = current.String()
	}

	switch {
	case row.loading:
		mr.State = model.Loading
	case errors.Is(row.err, errNoCommonVersion):
		mr.State = model.NoCommonVersion
	case row.err != nil:
		mr.State = model.Failed
		mr.Problem = row.err.Error()
	}
	if row.deprecation != nil && row.deprecation.PackageDeprecation != nil {
		mr.Deprecated = row.deprecation.Message
	}
	for _, install := range row.unusable {
		mr.Unusable = append(mr.Unusable, model.Unusable{Version: install.version, Project: install.project})
	}

	mr.Offer = nugetOffer(row)
	if c := mr.Offer.Candidate; c != "" && !row.olderThanInUse(row.latestCompatible) {
		mr.Target = c
	}
	mr.Update = mr.Offer.Update
	// A NuGet reference names one version, so only target frameworks hold
	// a newer version back from u: the one a writes is the skipped one.
	mr.Stable = mr.Offer.Skipped
	return mr
}

// nugetOffer is row's assessment as updates.Choose's result.
func nugetOffer(row packageRow) updates.Offer {
	var o updates.Offer
	current := row.effectiveVersion()
	change := func(to SemVer) ecosystem.Change {
		if !current.IsValid() {
			return ecosystem.ChangeUnknown
		}
		return ecosystem.UpdateType(nugetversion.Versioning{}, current.String(), to.String())
	}
	if row.latestCompatible != nil {
		o.Candidate = row.latestCompatible.SemVer.String()
	}
	if row.updateTarget != nil {
		o.Update = row.updateTarget.SemVer.String()
		o.UpdateChange = change(row.updateTarget.SemVer)
	}
	if row.latestStable != nil {
		o.Latest = row.latestStable.SemVer.String()
		if !current.IsValid() || row.latestStable.SemVer.IsNewerThan(current) {
			o.LatestUpdate = o.Latest
			o.LatestChange = change(row.latestStable.SemVer)
		}
	}
	if skipped := row.skippedStable(); skipped != nil {
		o.Skipped = skipped.SemVer.String()
		o.LatestCompat = ecosystem.Incompatible
	}
	return o
}

// nugetDeclarationRefs is every project's declaration of the package
// named name, in project order. Names compare as NuGet compares IDs.
func (m *App) nugetDeclarationRefs(name string) []model.Ref {
	var refs []model.Ref
	for _, p := range m.ctx.ParsedProjects {
		for ref := range p.Packages {
			if strings.EqualFold(ref.Name, name) {
				refs = append(refs, nugetModelRef(p, nugetDependency(p, ref)))
			}
		}
	}
	return refs
}

// nugetModelRef is p's declaration dep as a model reference.
func nugetModelRef(p *ParsedProject, dep ecosystem.Dependency) model.Ref {
	return model.Ref{Project: &model.Project{
		Project: ecosystem.Project{
			Ecosystem:    ecosystem.NuGet,
			Manifest:     p.FilePath,
			Name:         p.FileName,
			Tool:         "dotnet",
			Dependencies: []ecosystem.Dependency{dep},
		},
		Adapter: nugetDetailAdapter,
	}}
}

// nugetDependency is ref, declared in p, as the adapter describes a
// PackageReference: the request as written, the file that sets the
// version, and an exact pin.
func nugetDependency(p *ParsedProject, ref PackageReference) ecosystem.Dependency {
	requested := ref.Requested
	if requested == "" {
		requested = ref.Version.String()
	}
	dep := ecosystem.Dependency{
		Name:          ref.Name,
		Kind:          "PackageReference",
		Spec:          requested,
		EffectiveSpec: requested,
		Pinned:        ref.Locked,
		VersionOwner:  p.SourceFileForPackage(ref.Name),
	}
	if ref.Global {
		dep.Kind = "GlobalPackageReference"
	}
	return dep
}

// nugetReferenceNotes names what restore does differently with ref in p: a
// GlobalPackageReference, which every project importing its file gets with
// PrivateAssets=All, or explicit PrivateAssets.
//
// The adapter's own notes (nuget.Adapter.reference) word these differently
// and add more; these keep the TUI's wording until step 9g reconciles them.
func nugetReferenceNotes(p *ParsedProject, ref PackageReference) []ecosystem.Note {
	if ref.Global {
		owner := filepath.Base(p.SourceFileForPackage(ref.Name))
		return []ecosystem.Note{{Label: "Global reference", Text: "Every project importing " + owner + " gets it, with PrivateAssets=All."}}
	}
	if ref.PrivateAssets != "" {
		return []ecosystem.Note{{Label: "Private assets", Text: ref.PrivateAssets}}
	}
	return nil
}
