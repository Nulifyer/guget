package msbuild

import (
	"path/filepath"
	"slices"
	"strings"
)

const (
	typeReference  = "packagereference"
	typeVersion    = "packageversion"
	typeGlobal     = "globalpackagereference"
	typeDownload   = "packagedownload"
	typeProjectRef = "projectreference"
	typeSuppress   = "nugetauditsuppress"
	typeFramework  = "frameworkreference"
	typePrune      = "prunepackagereference"
)

// packageItemType returns the lowercase item type when name is one the
// evaluator models. MSBuild item types are case-insensitive.
func packageItemType(name string) string {
	switch lower := strings.ToLower(name); lower {
	case typeReference, typeVersion, typeGlobal, typeDownload, typeProjectRef, typeSuppress, typeFramework, typePrune:
		return lower
	}
	return ""
}

type metadata struct {
	value
	owner       string // file that set this value
	conditional bool
	origin      origin // where the value may be written
}

type item struct {
	kind        string
	id          string
	file        string // file with the Include
	meta        map[string]*metadata
	conditional bool
	global      bool
}

func (i *item) metadata(name string) *metadata {
	if m, ok := i.meta[strings.ToLower(name)]; ok {
		return m
	}
	return &metadata{value: value{Known: true}}
}

// Attributes that are item operations rather than metadata.
var operationAttributes = map[string]bool{
	"include": true, "exclude": true, "update": true, "remove": true, "condition": true,
	"keepmetadata": true, "removemetadata": true, "keepduplicates": true,
	"matchonmetadata": true, "matchonmetadataoptions": true,
}

// evaluateItems is MSBuild's item pass: item elements in evaluation order,
// with conditions evaluated against the final property values.
func (e *evaluator) evaluateItems() {
	projectDir := filepath.Dir(e.projectPath)
	lists := map[string][]*item{}
	for _, element := range e.items {
		if element.marker {
			e.expandGlobalReferences(lists)
			continue
		}
		s := e.scope(element.file)
		s.items = lists
		groupCondition := s.evaluateCondition(element.group.attrValue("Condition"), projectDir)
		if groupCondition == isFalse {
			continue
		}
		for _, child := range element.group.children {
			kind := packageItemType(child.name)
			if kind == "" {
				continue
			}
			condition := groupCondition.and(s.evaluateCondition(child.attrValue("Condition"), projectDir))
			if condition == isFalse {
				continue
			}
			conditional := condition == unknown || element.uncertain
			if kind == typeSuppress {
				e.suppressionItem(lists, child, element.file, conditional)
				continue
			}
			if kind == typeFramework || kind == typePrune {
				e.namedItem(lists, kind, child, element.file, conditional)
				continue
			}
			// The items a condition might add, change or remove are marked
			// conditional, and so is every declaration they reach, so the
			// condition decides nothing for other packages. An item whose
			// identity is unknown is a gap where it is expanded.
			if conditional {
				e.reason("%s %s in %s is conditional", child.name, itemSpec(child), filepath.Base(element.file))
			}
			switch {
			case hasAttr(child, "Include"):
				e.includeItems(lists, kind, child, element.file, conditional)
			case hasAttr(child, "Update"):
				e.reason("%s Update in %s changes earlier items", child.name, filepath.Base(element.file))
				e.updateItems(lists, kind, child, element.file, conditional)
			case hasAttr(child, "Remove"):
				e.removeItems(lists, kind, child, element.file, conditional)
			}
		}
	}
	e.lists = lists
	e.finish(lists)
}

// suppressionItem applies a NuGetAuditSuppress Include or Remove. A
// suppression never changes a package declaration, so what static
// evaluation cannot decide about one is not a gap: an Include it cannot
// expand suppresses nothing, and one a condition or Remove leaves uncertain is
// kept as conditional, so the advisory is still reported.
func (e *evaluator) suppressionItem(lists map[string][]*item, element *node, file string, conditional bool) {
	attribute := "Include"
	if !hasAttr(element, attribute) {
		if !hasAttr(element, "Remove") {
			return
		}
		attribute = "Remove"
	}
	expanded := e.scope(file).expand(element.attrValue(attribute))
	if !expanded.Known {
		if attribute == "Remove" {
			for _, existing := range lists[typeSuppress] {
				existing.conditional = true
			}
		}
		return
	}
	for _, id := range splitList(expanded.Text) {
		if attribute == "Include" {
			lists[typeSuppress] = append(lists[typeSuppress], &item{kind: typeSuppress, id: id, file: file, conditional: conditional})
			continue
		}
		kept := lists[typeSuppress][:0]
		for _, existing := range lists[typeSuppress] {
			switch {
			case !strings.EqualFold(existing.id, id):
				kept = append(kept, existing)
			case conditional:
				existing.conditional = true
				kept = append(kept, existing)
			}
		}
		lists[typeSuppress] = kept
	}
}

// namedItem applies a FrameworkReference or PrunePackageReference Include,
// Update or Remove. These decide no package declaration, so what static
// evaluation cannot decide about one is not a gap: the item type is
// marked unknown (Evaluation.ItemsUnknown) for the readers that need it.
func (e *evaluator) namedItem(lists map[string][]*item, kind string, element *node, file string, conditional bool) {
	unknown := func() {
		if e.result.ItemsUnknown == nil {
			e.result.ItemsUnknown = map[string]bool{}
		}
		e.result.ItemsUnknown[element.name] = true
	}
	if hasAttr(element, "Exclude") {
		unknown()
		return
	}
	attribute := ""
	for _, name := range []string{"Include", "Update", "Remove"} {
		if hasAttr(element, name) {
			attribute = name
			break
		}
	}
	if attribute == "" {
		return
	}
	expanded := e.scope(file).expand(element.attrValue(attribute))
	if !expanded.Known || strings.ContainsAny(expanded.Text, "*?@") {
		unknown()
		return
	}
	for _, id := range splitList(expanded.Text) {
		switch attribute {
		case "Include":
			lists[kind] = append(lists[kind], &item{kind: kind, id: id, file: file, meta: e.elementMetadata(element, file, conditional), conditional: conditional})
		case "Update":
			for _, existing := range lists[kind] {
				if strings.EqualFold(existing.id, id) {
					for name, m := range e.elementMetadata(element, file, conditional) {
						existing.meta[name] = m
					}
					existing.conditional = existing.conditional || conditional
				}
			}
		case "Remove":
			kept := lists[kind][:0]
			for _, existing := range lists[kind] {
				switch {
				case !strings.EqualFold(existing.id, id):
					kept = append(kept, existing)
				case conditional:
					existing.conditional = true
					kept = append(kept, existing)
				}
			}
			lists[kind] = kept
		}
	}
}

func hasAttr(element *node, name string) bool {
	_, ok := element.attr(name)
	return ok
}

func itemSpec(element *node) string {
	for _, name := range []string{"Include", "Update", "Remove"} {
		if value, ok := element.attr(name); ok {
			return value
		}
	}
	return ""
}

// identities expands an Include, Update, or Remove value into item IDs.
func (e *evaluator) identities(kind string, element *node, file, attribute string) ([]string, bool) {
	// A project reference that cannot be expanded leaves the project graph
	// uncertain, not who owns this project's package versions, so it is a
	// reason to evaluate rather than a gap that blocks a direct edit.
	note := e.gap
	if kind == typeProjectRef {
		note = e.reason
	}
	expanded := e.scope(file).expand(element.attrValue(attribute))
	if !expanded.Known {
		e.incomplete(kind)
		note("%s %s %q in %s needs MSBuild evaluation", element.name, attribute, element.attrValue(attribute), filepath.Base(file))
		return nil, false
	}
	ids := splitList(expanded.Text)
	for _, id := range ids {
		if strings.ContainsAny(id, "*?") {
			e.incomplete(kind)
			note("wildcard %s %q in %s needs MSBuild evaluation", element.name, id, filepath.Base(file))
			return nil, false
		}
	}
	if kind == typeProjectRef {
		for i, id := range ids {
			// Item paths in imported files are relative to the project.
			ids[i] = absoluteFrom(filepath.Dir(e.projectPath), id)
		}
	}
	return ids, true
}

// incomplete marks kind as holding items the item pass could not expand.
func (e *evaluator) incomplete(kind string) {
	if e.itemsIncomplete == nil {
		e.itemsIncomplete = map[string]bool{}
	}
	e.itemsIncomplete[kind] = true
	if kind == typeProjectRef {
		if e.result.ItemsUnknown == nil {
			e.result.ItemsUnknown = map[string]bool{}
		}
		e.result.ItemsUnknown["ProjectReference"] = true
	}
}

func (e *evaluator) elementMetadata(element *node, file string, conditional bool) map[string]*metadata {
	s := e.scope(file)
	meta := map[string]*metadata{}
	for _, attr := range element.attrs {
		name := strings.ToLower(attr.Name.Local)
		if attr.Name.Space != "" || operationAttributes[name] {
			continue
		}
		meta[name] = &metadata{value: s.expand(strings.TrimSpace(attr.Value)), owner: file, conditional: conditional, origin: e.originOf(file, element, attr.Name.Local, attr.Value)}
	}
	for _, child := range element.children {
		condition := s.evaluateCondition(child.attrValue("Condition"), filepath.Dir(e.projectPath))
		if condition == isFalse {
			continue
		}
		meta[strings.ToLower(child.name)] = &metadata{value: s.expand(strings.TrimSpace(child.propertyText())), owner: file, conditional: conditional || condition == unknown, origin: e.originOf(file, child, "", child.propertyText())}
	}
	return meta
}

func (e *evaluator) includeItems(lists map[string][]*item, kind string, element *node, file string, conditional bool) {
	if hasAttr(element, "Exclude") {
		e.incomplete(kind)
		e.gap("%s Exclude in %s needs MSBuild evaluation", element.name, filepath.Base(file))
	}
	ids, ok := e.identities(kind, element, file, "Include")
	if !ok {
		return
	}
	for _, id := range ids {
		lists[kind] = append(lists[kind], &item{kind: kind, id: id, file: file, meta: e.elementMetadata(element, file, conditional), conditional: conditional})
	}
}

// updateItems changes metadata of earlier items only; an Update with no
// earlier Include declares nothing.
func (e *evaluator) updateItems(lists map[string][]*item, kind string, element *node, file string, conditional bool) {
	ids, ok := e.identities(kind, element, file, "Update")
	if !ok {
		return
	}
	for _, id := range ids {
		for _, existing := range lists[kind] {
			if !sameID(kind, existing.id, id) {
				continue
			}
			for name, m := range e.elementMetadata(element, file, conditional) {
				if old, ok := existing.meta[name]; ok && m.conditional {
					// The Update may not apply, leaving the old value.
					m.origin = old.origin.union(m.origin)
				}
				existing.meta[name] = m
			}
			if conditional {
				existing.conditional = true
			}
		}
	}
}

func (e *evaluator) removeItems(lists map[string][]*item, kind string, element *node, file string, conditional bool) {
	ids, ok := e.identities(kind, element, file, "Remove")
	if !ok {
		return
	}
	kept := lists[kind][:0]
	for _, existing := range lists[kind] {
		matched := false
		for _, id := range ids {
			if sameID(kind, existing.id, id) {
				matched = true
			}
		}
		switch {
		case matched && conditional:
			existing.conditional = true
			kept = append(kept, existing)
		case !matched:
			kept = append(kept, existing)
		}
	}
	lists[kind] = kept
}

func sameID(kind, a, b string) bool {
	if kind == typeProjectRef {
		return filepath.Clean(a) == filepath.Clean(b) || strings.EqualFold(a, b)
	}
	return strings.EqualFold(a, b)
}

// expandGlobalReferences applies NuGet.targets:138-162: when CPM is on and
// RestoreEnableGlobalPackageReference is not false, each GlobalPackageReference
// becomes a versionless PackageReference with PrivateAssets=All and a
// PackageVersion with its Version. Item conditions see final properties.
func (e *evaluator) expandGlobalReferences(lists map[string][]*item) {
	s := e.scope(e.projectPath)
	enabled := s.evaluateCondition("'$(ManagePackageVersionsCentrally)' == 'true' And '$(RestoreEnableGlobalPackageReference)' != 'false'", filepath.Dir(e.projectPath))
	if enabled == isFalse {
		return
	}
	for _, global := range lists[typeGlobal] {
		conditional := global.conditional || enabled == unknown
		reference := &item{kind: typeReference, id: global.id, file: global.file, meta: map[string]*metadata{}, conditional: conditional, global: true}
		for name, m := range global.meta {
			reference.meta[name] = m
		}
		reference.meta["version"] = &metadata{value: value{Known: true}, owner: global.file}
		reference.meta["includeassets"] = &metadata{value: value{Text: "Runtime;Build;Native;contentFiles;Analyzers", Known: true}, owner: global.file}
		reference.meta["privateassets"] = &metadata{value: value{Text: "All", Known: true}, owner: global.file}
		lists[typeReference] = append(lists[typeReference], reference)
		version := &item{kind: typeVersion, id: global.id, file: global.file, meta: map[string]*metadata{"version": global.metadata("Version")}, conditional: conditional, global: true}
		lists[typeVersion] = append(lists[typeVersion], version)
	}
}

// firstWins picks the effective item for each ID as NuGet's
// CheckForDuplicateNuGetItemsTask does (CheckForDuplicateNuGetItemsTask.cs:75).
// When a conditional item comes first, the result is uncertain: the first
// unconditional item is preferred for display and marked conditional.
func firstWins(items []*item) (winners []*item, duplicates map[*item]bool, uncertain map[*item]bool) {
	duplicates = map[*item]bool{}
	uncertain = map[*item]bool{}
	groups := map[string][]*item{}
	var order []string
	for _, candidate := range items {
		key := strings.ToLower(candidate.id)
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], candidate)
	}
	for _, key := range order {
		group := groups[key]
		winner := group[0]
		if winner.conditional {
			for _, later := range group[1:] {
				if !later.conditional {
					winner = later
					break
				}
			}
			uncertain[winner] = true
		}
		if len(group) > 1 {
			duplicates[winner] = true
		}
		winners = append(winners, winner)
	}
	return winners, duplicates, uncertain
}

// versionOrigin is where the version of the package id may be written:
// for every PackageReference of it, its VersionOverride, its Version, and,
// unless one of those is certain, its central PackageVersion items when
// central package management is or may be on. Every declaration counts, so
// a package declared under several conditions, or more than once, has a
// site in each.
func (e *evaluator) versionOrigin(lists map[string][]*item, id string) origin {
	var out origin
	set := func(m *metadata) bool {
		return m != nil && (strings.TrimSpace(m.Text) != "" || len(m.origin.sites) != 0 || m.origin.why != "")
	}
	central := false
	for _, reference := range lists[typeReference] {
		if !strings.EqualFold(reference.id, id) {
			continue
		}
		decided := false
		for _, name := range []string{"versionoverride", "version"} {
			if m := reference.meta[name]; set(m) {
				out = out.union(m.origin)
				decided = decided || !m.conditional
			}
		}
		implicit := strings.EqualFold(reference.metadata("IsImplicitlyDefined").Text, "true")
		if !decided && !implicit && e.cpm != isFalse {
			central = true
		}
	}
	if central {
		for _, version := range lists[typeVersion] {
			if strings.EqualFold(version.id, id) {
				if m := version.meta["version"]; set(m) {
					out = out.union(m.origin)
				}
			}
		}
	}
	return out
}

func isFloating(version string) bool {
	return strings.Contains(version, "*")
}

func (e *evaluator) finish(lists map[string][]*item) {
	result := e.result
	result.CentralPackageManagement = e.cpm == isTrue
	result.CentralPackageManagementKnown = e.cpm != unknown
	if e.cpm == unknown {
		e.gap("central package management needs MSBuild evaluation")
	}
	scope := e.scope(e.projectPath)
	floatingEnabled := e.value("CentralPackageFloatingVersionsEnabled")
	overrideDisabled := scope.evaluateCondition("'$(CentralPackageVersionOverrideEnabled)' == 'false'", filepath.Dir(e.projectPath))

	versions, versionDuplicates, versionUncertain := firstWins(lists[typeVersion])
	central := map[string]CentralVersion{}
	for _, candidate := range versions {
		m := candidate.metadata("Version")
		entry := CentralVersion{
			ID: candidate.id, Version: m.Text, VersionKnown: m.Known, Owner: m.owner, Global: candidate.global,
			Conditional: candidate.conditional || m.conditional || versionUncertain[candidate], Duplicate: versionDuplicates[candidate],
		}
		if entry.Owner == "" {
			entry.Owner = candidate.file
		}
		if entry.Duplicate {
			e.reason("PackageVersion %s is declared more than once (NU1506)", candidate.id)
		}
		central[strings.ToLower(candidate.id)] = entry
		result.CentralVersions = append(result.CentralVersions, entry)
	}

	references, referenceDuplicates, referenceUncertain := firstWins(lists[typeReference])
	for _, reference := range references {
		written := e.versionOrigin(lists, reference.id)
		pkg := Package{
			ID: reference.id, ReferenceOwner: reference.file, Global: reference.global,
			Conditional: reference.conditional || referenceUncertain[reference], Duplicate: referenceDuplicates[reference],
			PrivateAssets:      reference.metadata("PrivateAssets").Text,
			PrivateAssetsKnown: reference.metadata("PrivateAssets").Known && !reference.metadata("PrivateAssets").conditional,
			NoWarn:             reference.metadata("NoWarn").Text,
			Implicit:           strings.EqualFold(reference.metadata("IsImplicitlyDefined").Text, "true"),
		}
		if sdk, ok := result.SDKOf(reference.file); ok {
			pkg.SDK = sdk.Name
		}
		if pkg.Duplicate {
			e.reason("PackageReference %s is declared more than once (NU1504)", reference.id)
		}
		override := reference.metadata("VersionOverride")
		version := reference.metadata("Version")
		// VersionOverride wins over every other version, in and out of CPM
		// (NuGet MSBuildRestoreUtility.cs:741-760).
		switch {
		case override.Text != "":
			pkg.Version, pkg.VersionKnown, pkg.VersionOwner, pkg.VersionSource = override.Text, override.Known, override.owner, VersionOverride
			pkg.Conditional = pkg.Conditional || override.conditional
			if result.CentralPackageManagement && overrideDisabled == isTrue {
				pkg.Problem = "NU1013: VersionOverride is set while CentralPackageVersionOverrideEnabled is false"
			}
			if result.CentralPackageManagement && overrideDisabled == unknown {
				e.gap("CentralPackageVersionOverrideEnabled needs MSBuild evaluation for the VersionOverride of %s", reference.id)
			}
		case version.Text != "":
			pkg.Version, pkg.VersionKnown, pkg.VersionOwner, pkg.VersionSource = version.Text, version.Known, version.owner, VersionReference
			pkg.Conditional = pkg.Conditional || version.conditional
			if result.CentralPackageManagement && !pkg.Implicit {
				pkg.Problem = "NU1008: a PackageReference with central package management cannot set Version; use VersionOverride or a PackageVersion"
			}
		case (result.CentralPackageManagement || e.cpm == unknown) && !pkg.Implicit:
			// Under an undecided switch the central version is the one
			// restore reads when central management is on.
			entry, ok := central[strings.ToLower(reference.id)]
			if !ok {
				pkg.VersionKnown = true
				if result.CentralPackageManagement {
					pkg.Problem = "NU1010: no PackageVersion is defined for this centrally managed package"
				}
				break
			}
			pkg.Version, pkg.VersionKnown, pkg.VersionOwner = entry.Version, entry.VersionKnown, entry.Owner
			pkg.VersionSource = VersionCentral
			if entry.Global {
				pkg.VersionSource = VersionGlobal
			}
			pkg.Conditional = pkg.Conditional || entry.Conditional || e.cpm == unknown
			if isFloating(entry.Version) && !(floatingEnabled.Known && strings.EqualFold(floatingEnabled.Text, "true")) {
				pkg.Problem = "NU1011: floating central versions need CentralPackageFloatingVersionsEnabled=true"
			}
		default:
			pkg.VersionKnown = true
		}
		pkg.Sites, pkg.Unwritten = written.sites, written.why
		if strings.Contains(pkg.Version, "$(") {
			if pkg.Undecided = written.undecided; len(written.sites) == 1 && written.why == "" && written.sites[0].Property != "" {
				// The one text the property can have: a condition decides
				// only whether it has any.
				pkg.Version, pkg.Conditional = written.sites[0].Text, true
			}
		}
		result.References = append(result.References, pkg)
	}

	if implicit, ok := e.implicitReference(); ok && !slices.ContainsFunc(result.References, func(p Package) bool { return strings.EqualFold(p.ID, implicit.ID) }) {
		result.References = append(result.References, implicit)
	}
	for _, download := range lists[typeDownload] {
		m := download.metadata("Version")
		result.Downloads = append(result.Downloads, Download{ID: download.id, Version: m.Text, Owner: download.file, Conditional: download.conditional || m.conditional})
	}
	for _, reference := range lists[typeProjectRef] {
		result.ProjectReferences = appendUnique(result.ProjectReferences, reference.id)
		private := reference.metadata("PrivateAssets")
		output := reference.metadata("ReferenceOutputAssembly")
		result.ProjectReferenceItems = append(result.ProjectReferenceItems, ProjectReference{
			Path: reference.id, PrivateAssets: private.Text, PrivateAssetsKnown: private.Known,
			ReferenceOutputAssembly: output.Text, ReferenceOutputAssemblyKnown: output.Known && !output.conditional,
			Conditional: reference.conditional || private.conditional,
		})
	}
	for _, kind := range []string{typeFramework, typePrune} {
		for _, i := range lists[kind] {
			m := i.metadata("Version")
			named := NamedItem{ID: i.id, Version: m.Text, VersionKnown: m.Known && !m.conditional, Conditional: i.conditional}
			if kind == typeFramework {
				result.FrameworkReferences = append(result.FrameworkReferences, named)
			} else {
				result.PrunePackageReferences = append(result.PrunePackageReferences, named)
			}
		}
	}
	for _, suppression := range lists[typeSuppress] {
		result.AuditSuppressions = append(result.AuditSuppressions, AuditSuppression{URL: suppression.id, Owner: suppression.file, Conditional: suppression.conditional})
	}
}
