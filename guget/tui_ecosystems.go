package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
)

// The TUI shows other ecosystems' projects beside the NuGet ones. NuGet keeps
// its own pipeline; every other ecosystem comes from an adapter
// (internal/ecosystem), loaded after each workspace scan and assessed in the
// background. A workspace with only NuGet projects renders exactly as before:
// sections, rules, and the ecosystem filter appear only when the workspace
// has more than one ecosystem.

// ecosystemOrder is the order of sections in both lists.
var ecosystemOrder = []ecosystem.ID{ecosystem.NuGet, ecosystem.NPM, ecosystem.LibMan, ecosystem.Go, ecosystem.Cargo, ecosystem.PyPI, ecosystem.Maven}

// ecoProject is one project an adapter loaded, with the registry's
// assessment of its dependencies once that arrives.
type ecoProject struct {
	adapter ecosystem.Adapter
	project ecosystem.Project
	// assessments[i] describes project.Dependencies[i]; nil until assessed.
	assessments []ecosystem.Assessment
	// stale[i] marks an assessment carried from an earlier load that does
	// not fit the dependency any more; its row shows as loading until the
	// new assessment arrives. Nil when every assessment is current.
	stale []bool
	// installedAdvisories[i] are the advisories of the version dependency
	// i's lockfile still has while the manifest asks for a newer one; the
	// assessment then describes the requested version (assessRequested).
	// Nil when no lockfile is behind.
	installedAdvisories [][]ecosystem.Advisory
	// held[i] is one more than the status-sort rank dependency i's row had
	// before its declaration changed, so the row keeps its place while its
	// new assessment loads; zero holds nothing. Nil when nothing is held.
	held []int
	// tree places the project in its workspace in the Projects panel.
	tree treePos
	// path is the manifest's directory relative to its workspace root.
	path string
	// updateTarget is the update-target setting when the project loaded:
	// under stable, u goes to the latest rather than the newest in range.
	updateTarget UpdateTarget
	// refresh is the adapter's restore step with no pending change,
	// planned when the project loads. Some adapters read the lockfile to
	// choose it (Poetry 1 or 2, Yarn classic or Berry), and the detail
	// panel and the footer ask for it on every frame. Nil until planned.
	refresh *plannedRefresh
}

type plannedRefresh struct {
	step ecosystem.RestoreStep
	ok   bool
}

// planRefresh fills p.refresh. Call it off the event loop, before the
// project reaches the TUI.
func (p *ecoProject) planRefresh() {
	step, ok := p.restoreStep(nil)
	p.refresh = &plannedRefresh{step: step, ok: ok}
}

// refreshStep is the adapter's restore step for p after the changes to the
// dependencies at changed: the planned one when nothing is pending.
func (p *ecoProject) refreshStep(changed []int) (ecosystem.RestoreStep, bool) {
	if len(changed) == 0 {
		if p.refresh == nil {
			p.planRefresh()
		}
		return p.refresh.step, p.refresh.ok
	}
	return p.restoreStep(changed)
}

// restoreStep asks the adapter to restore p alone, with changed pending.
func (p *ecoProject) restoreStep(changed []int) (ecosystem.RestoreStep, bool) {
	restorer, ok := p.adapter.(ecosystem.Restorer)
	if !ok {
		return ecosystem.RestoreStep{}, false
	}
	req := ecosystem.RestoreRequest{Projects: []ecosystem.Project{p.project}, Requested: []int{0}}
	if len(changed) > 0 {
		req.Edited = map[int][]int{0: changed}
	}
	steps := restorer.Restore(req)
	if len(steps) == 0 {
		return ecosystem.RestoreStep{}, false
	}
	return steps[0], true
}

type treePos int

const (
	treeNone   treePos = iota
	treeRoot           // a workspace root with members after it
	treeMember         // a member with more members after it
	treeLast           // the last member
)

type ecoState struct {
	adapters   []ecosystem.Adapter
	projects   []*ecoProject
	files      []string // the walk's manifests, kept for mutation snapshots
	generation int
	cancel     context.CancelFunc
	// filter limits both lists to one ecosystem; empty shows them all.
	filter ecosystem.ID
	// refreshing counts the lockfile commands r is running.
	refreshing int
	// pending are the dependencies edited since each lockfile's last update.
	pending pendingChanges
	// inputs are the files the loaded projects depend on (Project.Inputs);
	// the watcher reloads when one changes.
	inputs []string
	// loading is set from the start of a load until its projects arrive.
	loading bool
	// keepRow is set by an update that keeps the cursor on its row, as
	// NuGet's do, until the updated package's assessment has arrived:
	// the package moves on and the next one comes under the cursor.
	keepRow   bool
	keepRowAt int
	// packages caches what the registries say about a package, by
	// ecoPackageKey, for the detail panel, v, n, and adding.
	packages map[string]*ecoPackageEntry
	// registries is the registries every project used at the last load,
	// as registriesKey spells them; when they change, packages is cleared.
	registries string
	// addFrom is the source the add in progress takes its package from,
	// chosen in the search with ctrl+s; empty is the default source.
	addFrom string
	// placesRequest is the request ID of the AddPlaces read an add is
	// waiting for, or zero.
	placesRequest int
	// restoring is set while every running lockfile command restores
	// LibMan libraries, for the footer and status wording.
	restoring bool
	// awaiting is the action (v, n, or adding) waiting for a package's
	// registry data; a newer action replaces it.
	awaiting ecoAwait
}

type ecosystemsLoadedMsg struct {
	generation int
	projects   []*ecoProject
	warnings   []string
	// inputs are every file the projects were loaded from, with the
	// revisions read right after loading, for the watcher.
	inputs      []string
	inputStates map[string]watchedFileState
}

type ecosystemAssessedMsg struct {
	generation  int
	projects    []*ecoProject
	assessments [][]ecosystem.Assessment
	// installed[i][j] are the installed version's advisories for a
	// dependency whose lockfile is behind (assessRequested).
	installed [][][]ecosystem.Advisory
}

// startEcosystemLoad loads every adapter's projects from the files a scan
// found, then assesses them, each adapter on its own. Results arrive as
// messages; a newer load discards an older one's.
func (m *App) startEcosystemLoad(snapshot *workspaceSnapshot) {
	m.eco.generation++
	generation := m.eco.generation
	if m.eco.cancel != nil {
		m.eco.cancel()
		m.eco.cancel = nil
	}
	m.eco.files = snapshot.EcosystemFiles
	var projectFiles []string
	for _, project := range snapshot.ParsedProjects {
		projectFiles = append(projectFiles, project.FilePath)
	}
	projectFiles = append(projectFiles, snapshot.UnreadProjectFiles...)
	if len(snapshot.EcosystemFiles) == 0 && len(projectFiles) == 0 {
		// Nothing to load; still pass through the handler so rows and a
		// filter left from earlier projects are cleared.
		m.handleEcosystemsLoaded(ecosystemsLoadedMsg{generation: generation})
		return
	}
	if m.eco.adapters == nil {
		// One set for the app's lifetime: the registry cache makes the
		// assessment after an edit or install nearly free.
		m.eco.adapters = newEcosystemAdapters()
	}
	ecosystemFiles := append([]string(nil), snapshot.EcosystemFiles...)
	lifecycle := m.lifecycle
	if lifecycle == nil {
		lifecycle = context.Background()
	}
	ctx, cancel := context.WithCancel(lifecycle)
	m.eco.cancel = cancel
	adapters, root, send, policy := m.eco.adapters, m.projectDir, m.send, m.updateTarget
	if send == nil {
		cancel()
		return
	}
	m.eco.loading = true
	go func() {
		started := time.Now()
		load := loadEcosystemProjects(root, adapters, ecosystemFiles, projectFiles, false)
		var loaded []*ecoProject
		byAdapter := make([][]*ecoProject, len(adapters))
		for i, adapter := range adapters {
			for _, project := range load.projects[i] {
				p := &ecoProject{adapter: adapter, project: project, updateTarget: policy}
				p.planRefresh()
				byAdapter[i] = append(byAdapter[i], p)
				loaded = append(loaded, p)
			}
		}
		var inputs []string
		for _, p := range loaded {
			inputs = append(inputs, p.project.Inputs...)
		}
		inputs = mergeWorkspaceInputPaths(nil, inputs)
		states, err := readWatchedFileStates(nil, inputs)
		if err != nil {
			logging.Warn("reading ecosystem inputs: %v", err)
		}
		// Load may have read an older revision of a file written while it
		// ran; leave such a file without a baseline so the watcher reloads.
		for path, state := range states {
			if state.ModTime >= started.Add(-time.Second).UnixNano() {
				delete(states, path)
			}
		}
		if ctx.Err() != nil {
			return
		}
		send(ecosystemsLoadedMsg{generation: generation, projects: arrangeEcoProjects(loaded), warnings: load.warnings, inputs: inputs, inputStates: states})
		for i, adapter := range adapters {
			projects := byAdapter[i]
			if len(projects) == 0 {
				continue
			}
			go func() {
				list := make([]ecosystem.Project, len(projects))
				for j, p := range projects {
					list[j] = p.project
				}
				assessments, installed := assessRequested(ctx, adapter, list)
				if ctx.Err() != nil {
					return
				}
				send(ecosystemAssessedMsg{generation: generation, projects: projects, assessments: assessments, installed: installed})
			}()
		}
	}()
}

// arrangeEcoProjects orders projects by ecosystem, then puts each workspace's
// members right after its root, marking their place in the tree.
func arrangeEcoProjects(projects []*ecoProject) []*ecoProject {
	members := make(map[string][]*ecoProject)
	for _, p := range projects {
		if p.project.WorkspaceRoot != "" && p.project.WorkspaceRoot != p.project.Manifest {
			members[p.project.WorkspaceRoot] = append(members[p.project.WorkspaceRoot], p)
		}
	}
	var out []*ecoProject
	placed := make(map[*ecoProject]bool)
	for _, id := range ecosystemOrder {
		var tops []*ecoProject
		for _, p := range projects {
			if p.project.Ecosystem == id && (p.project.WorkspaceRoot == "" || p.project.WorkspaceRoot == p.project.Manifest || !hasManifest(projects, p.project.WorkspaceRoot)) {
				tops = append(tops, p)
			}
		}
		slices.SortStableFunc(tops, func(a, b *ecoProject) int {
			return strings.Compare(filepath.Dir(a.project.Manifest), filepath.Dir(b.project.Manifest))
		})
		for _, top := range tops {
			if placed[top] {
				continue
			}
			placed[top] = true
			out = append(out, top)
			kids := members[top.project.Manifest]
			slices.SortStableFunc(kids, func(a, b *ecoProject) int {
				return strings.Compare(a.project.Manifest, b.project.Manifest)
			})
			if len(kids) == 0 {
				continue
			}
			top.tree = treeRoot
			rootDir := filepath.Dir(top.project.Manifest)
			for i, kid := range kids {
				placed[kid] = true
				kid.tree = treeMember
				if i == len(kids)-1 {
					kid.tree = treeLast
				}
				if rel, err := filepath.Rel(rootDir, filepath.Dir(kid.project.Manifest)); err == nil {
					kid.path = filepath.ToSlash(rel)
				}
				out = append(out, kid)
			}
		}
	}
	for _, p := range projects {
		if !placed[p] {
			out = append(out, p)
		}
	}
	return out
}

func hasManifest(projects []*ecoProject, manifest string) bool {
	for _, p := range projects {
		if p.project.Manifest == manifest {
			return true
		}
	}
	return false
}

func (m *App) handleEcosystemsLoaded(msg ecosystemsLoadedMsg) {
	if msg.generation != m.eco.generation {
		return
	}
	m.eco.loading = false
	for _, warning := range msg.warnings {
		logging.Warn("%s", warning)
	}
	m.eco.inputs = msg.inputs
	if m.watchInputs != nil && len(msg.inputs) > 0 {
		m.watchInputs.addPaths(msg.inputs, msg.inputStates)
	}
	if len(msg.projects) == 0 && len(m.eco.projects) == 0 && m.eco.filter == "" {
		return // a NuGet-only workspace: nothing to show or clear
	}
	// Assessments of the previous load stay until the new ones arrive, so
	// rows do not flash back to loading after every edit.
	previous := make(map[string]*ecoProject, len(m.eco.projects))
	for _, p := range m.eco.projects {
		previous[ecoProjectKey(p)] = p
	}
	for _, p := range msg.projects {
		if old := previous[ecoProjectKey(p)]; old != nil && old.assessments != nil {
			p.assessments, p.stale = carryAssessments(old, p)
			p.installedAdvisories = carryInstalledAdvisories(old, p)
		}
		if old := previous[ecoProjectKey(p)]; old != nil {
			p.held = heldRanks(old, p)
		}
	}
	m.eco.projects = msg.projects
	m.reconcileEcoPackages()
	if m.eco.filter != "" && !slices.Contains(m.presentEcosystems(), m.eco.filter) {
		m.eco.filter = ""
	}
	// The NuGet scan reports a workspace without .NET projects as an error;
	// once other ecosystems' projects load, that no longer describes it. Any
	// other status, such as the result of a write, stays.
	if len(m.ctx.ParsedProjects) == 0 && len(m.ctx.PropsProjects) == 0 && len(msg.projects) > 0 && m.ctx.StatusIsErr &&
		isNoProjectsError(m.ctx.StatusLine) {
		m.ctx.StatusLine, m.ctx.StatusIsErr = "", false
	}
	m.refreshProjectItems()
	m.refreshRowsKeepingSelection()
}

// reconcileEcoPackages keeps the registry data a reload can trust, as a
// reload does with NuGet's package metadata: a lookup that failed is made
// again when next needed, and so is every lookup once the registries the
// projects use have changed.
func (m *App) reconcileEcoPackages() {
	keys := make([]string, 0, len(m.eco.projects))
	for _, p := range m.eco.projects {
		if pm, err := packageManagerOf(p.adapter); err == nil {
			keys = append(keys, registriesKey(p.project.Ecosystem, pm.Registries(p.project)))
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	signature := strings.Join(keys, "\x03")
	if m.eco.registries != "" && signature != m.eco.registries {
		go logging.Info("Package registries changed; refreshing the registry data of other ecosystems' packages")
		m.eco.packages = nil
	}
	m.eco.registries = signature
	for key, entry := range m.eco.packages {
		if entry.err != nil {
			delete(m.eco.packages, key)
		}
	}
}

// isNoProjectsError reports whether status is the workspace scan's
// "nothing found" error, the only error an ecosystem load makes obsolete.
func isNoProjectsError(status string) bool {
	return strings.Contains(status, "no parseable .csproj") || strings.Contains(status, "no .NET projects or package manifests")
}

// carryAssessments maps an earlier load's assessments onto the same
// dependencies of a new load. A dependency whose declaration changed is
// marked stale and shows as loading until the new assessment arrives; the
// rest keep their rows. Nothing carries when no dependency matches.
func carryAssessments(old, next *ecoProject) ([]ecosystem.Assessment, []bool) {
	byDep := make(map[string]ecosystem.Assessment, len(old.project.Dependencies))
	for i, dep := range old.project.Dependencies {
		if i < len(old.assessments) && (i >= len(old.stale) || !old.stale[i]) {
			byDep[ecoDepKey(dep)] = old.assessments[i]
		}
	}
	out := make([]ecosystem.Assessment, len(next.project.Dependencies))
	var stale []bool
	carried := 0
	for i, dep := range next.project.Dependencies {
		a, ok := byDep[ecoDepKey(dep)]
		if !ok {
			if stale == nil {
				stale = make([]bool, len(out))
			}
			stale[i] = true
			continue
		}
		out[i] = a
		carried++
	}
	if carried == 0 && len(out) > 0 {
		return nil, nil
	}
	return out, stale
}

// carryInstalledAdvisories maps an earlier load's installed-version
// advisories onto the unchanged dependencies of a new load.
func carryInstalledAdvisories(old, next *ecoProject) [][]ecosystem.Advisory {
	if old.installedAdvisories == nil {
		return nil
	}
	byDep := make(map[string][]ecosystem.Advisory)
	for i, dep := range old.project.Dependencies {
		if i < len(old.installedAdvisories) && old.installedAdvisories[i] != nil {
			byDep[ecoDepKey(dep)] = old.installedAdvisories[i]
		}
	}
	var out [][]ecosystem.Advisory
	for i, dep := range next.project.Dependencies {
		if advisories, ok := byDep[ecoDepKey(dep)]; ok {
			if out == nil {
				out = make([][]ecosystem.Advisory, len(next.project.Dependencies))
			}
			out[i] = advisories
		}
	}
	return out
}

// heldRanks gives each dependency of next that waits for a new assessment
// the status-sort rank its row had in old, matched by kind and name: the
// declaration changed, so nothing else identifies it. Without this an
// updated row drops to the end of a status-sorted list as "loading" and
// returns a moment later when its assessment arrives.
func heldRanks(old, next *ecoProject) []int {
	var held []int
	for i, dep := range next.project.Dependencies {
		if next.assessments != nil && (i >= len(next.stale) || !next.stale[i]) {
			continue
		}
		for j, was := range old.project.Dependencies {
			if was.Kind != dep.Kind || was.Name != dep.Name {
				continue
			}
			rank := 0
			if j < len(old.held) && old.held[j] > 0 && newEcoPackageRow(old, j).loading {
				rank = old.held[j] // still waiting from an earlier edit
			} else {
				rank = newEcoPackageRow(old, j).eco.Rank() + 1
			}
			if held == nil {
				held = make([]int, len(next.project.Dependencies))
			}
			held[i] = rank
			break
		}
	}
	return held
}

func ecoDepKey(dep ecosystem.Dependency) string {
	return dep.Kind + "\x00" + dep.Name + "\x00" + dep.EffectiveSpec + "\x00" + dep.Resolved + "\x00" + dep.Source
}

func ecoProjectKey(p *ecoProject) string {
	return string(p.project.Ecosystem) + ":" + p.project.Manifest
}

func (m *App) handleEcosystemAssessed(msg ecosystemAssessedMsg) {
	if msg.generation != m.eco.generation {
		return
	}
	for i, p := range msg.projects {
		p.assessments = []ecosystem.Assessment{} // assessed, even with no dependencies
		p.stale = nil
		p.held = nil
		p.installedAdvisories = nil
		if i < len(msg.installed) {
			p.installedAdvisories = msg.installed[i]
		}
		if i < len(msg.assessments) && msg.assessments[i] != nil {
			p.assessments = msg.assessments[i]
		}
	}
	m.refreshRowsKeepingSelection()
	for _, p := range m.eco.projects {
		if p.assessments == nil || p.stale != nil {
			return // another adapter's answer is still to come
		}
	}
	m.eco.keepRow = false
}

// refreshRowsKeepingSelection rebuilds the package rows after new data,
// keeping the selected package and the detail panel's scroll.
func (m *App) refreshRowsKeepingSelection() {
	selectedPackage := m.packageSelection().name
	offset := m.detail.vp.YOffset()
	m.packages.atTop = m.packages.atTop && m.packages.cursor == m.firstSelectableRow()
	// After an update the cursor keeps its row unless the user has moved it.
	keepRow := m.eco.keepRow && m.packages.cursor == m.eco.keepRowAt
	m.rebuildPackageRows()
	switch {
	case keepRow:
		m.packages.cursor = m.selectableRow(min(m.eco.keepRowAt, max(0, len(m.packages.rows)-1)), 1)
		m.eco.keepRowAt = m.packages.cursor
		m.clampOffset()
	case !m.packages.atTop:
		m.selectPackageByName(selectedPackage)
	}
	m.refreshDetail()
	if strings.EqualFold(selectedPackage, m.packageSelection().name) {
		m.detail.vp.SetYOffset(offset)
	}
}

// presentEcosystems lists the ecosystems the workspace has projects in.
func (m *App) presentEcosystems() []ecosystem.ID {
	var ids []ecosystem.ID
	for _, id := range ecosystemOrder {
		if id == ecosystem.NuGet {
			if len(m.ctx.ParsedProjects) > 0 || len(m.ctx.PropsProjects) > 0 {
				ids = append(ids, id)
			}
			continue
		}
		for _, p := range m.eco.projects {
			if p.project.Ecosystem == id {
				ids = append(ids, id)
				break
			}
		}
	}
	return ids
}

// multiEcosystem reports whether the lists show sections.
func (m *App) multiEcosystem() bool { return len(m.presentEcosystems()) > 1 }

func (m *App) ecosystemFilterLabel() string {
	if m.eco.filter == "" {
		return "all"
	}
	return m.ecosystemName(m.eco.filter)
}

// cycleEcosystemFilter moves the filter through all and each present
// ecosystem, forward or back.
func (m *App) cycleEcosystemFilter(delta int) ui.Effect {
	present := m.presentEcosystems()
	if len(present) < 2 {
		return nil // a single-ecosystem workspace has nothing to filter
	}
	choices := append([]ecosystem.ID{""}, present...)
	at := max(0, slices.Index(choices, m.eco.filter))
	m.eco.filter = choices[(at+delta+len(choices))%len(choices)]
	key := m.selectedItemKey()
	m.projects.items = m.projectItems()
	m.selectProjectByKey(key)
	m.packages.cursor = 0
	m.packages.scroll = 0
	m.packages.atTop = true
	m.rebuildPackageRows()
	m.refreshDetail()
	return nil
}
