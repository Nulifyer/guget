package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
	"github.com/nulifyer/guget/internal/timing"
	ui "github.com/nulifyer/guget/internal/ui"
)

// Every ecosystem's projects come from an adapter (internal/ecosystem),
// loaded after each workspace scan and assessed in the background. Sections,
// rules, and the ecosystem filter appear only when the workspace has more
// than one ecosystem.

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
	// under stable, u goes to the latest stable version, whatever the
	// project's platforms can use.
	updateTarget UpdateTarget
	// install is the adapter's restore step with no pending change
	// (ecosystem.RestoreRequest.Install), planned when the project loads.
	// Some adapters read the lockfile or the manifest to choose it (Poetry
	// 1 or 2, Yarn classic or Berry), and the detail panel and the footer
	// ask for it on every frame. Nil until planned.
	install *plannedRefresh
	// missing is set when the packages folder lacked a package of its
	// packages.config when the project loaded (missesPackages).
	missing bool
}

type plannedRefresh struct {
	step ecosystem.RestoreStep
	ok   bool
}

// planRefresh fills p.install. Call it off the event loop, before the
// project reaches the TUI.
func (p *ecoProject) planRefresh() {
	step, ok := p.restoreStep(nil)
	p.install = &plannedRefresh{step: step, ok: ok}
}

// refreshStep is the adapter's restore step for p after the changes to
// the dependencies at changed. It is the planned one when nothing is
// pending.
func (p *ecoProject) refreshStep(changed []int) (ecosystem.RestoreStep, bool) {
	if len(changed) == 0 {
		if p.install == nil {
			p.planRefresh()
		}
		return p.install.step, p.install.ok
	}
	return p.restoreStep(changed)
}

// restoreStep asks the adapter to restore p alone, with changed pending.
func (p *ecoProject) restoreStep(changed []int) (ecosystem.RestoreStep, bool) {
	restorer, ok := p.adapter.(ecosystem.Restorer)
	if !ok {
		return ecosystem.RestoreStep{}, false
	}
	req := ecosystem.RestoreRequest{Projects: []ecosystem.Project{p.project}, Requested: []int{0}, Install: true}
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
	adapters []ecosystem.Adapter
	// loggedFailures are the source failures logged since the source last
	// answered, by source, so a reload does not log them again
	// (logSourceFailures).
	loggedFailures map[string]string
	// refreshSources asks the next load to drop what adapters remember of
	// their sources (ecosystem.Refresher): a manual reload, or a change to
	// a NuGet.Config.
	refreshSources bool
	// pending counts, by package name, the dependencies whose assessment
	// the running load still waits for; ctx.PendingPackages has the names.
	pending map[string]int
	// answered are the pending names with at least one answer: the
	// footer counts a package when its first project's answer fills its
	// row in All Projects, not when its last one arrives.
	answered   set.Set[string]
	projects   []*ecoProject
	files      []string // the walk's manifests, kept for mutation snapshots
	generation int
	// cancel ends the running load of the projects; each assessment run
	// has its own (batches).
	cancel context.CancelFunc
	// batches are the assessment runs of the loaded projects, one per
	// adapter, running or done. A reload that finds an adapter's projects
	// as they were keeps its run instead of starting another.
	batches   []*assessBatch
	lastBatch int
	// filter limits both lists to one ecosystem; empty shows them all.
	filter ecosystem.ID
	// refreshing counts the lockfile commands r is running.
	refreshing int
	// edited are the dependencies edited since each lockfile's last update.
	edited pendingChanges
	// unrestored are the edits outside NuGet that no restore has covered yet,
	// by the manifest of the project (App.pendingRestoreChanges has NuGet's).
	unrestored map[string]unrestoredEdit
	// moves are the updates inside a declared spec that wait for the
	// project's restore, which makes them (pendingMove): r or R.
	moves pendingMoves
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
	// progress spaces out the list's rebuilds while assessments arrive.
	progress progressRows
	// selectName is the package an add asked to select, until the rows
	// list it.
	selectName string
	// packages caches what the registries say about a package, by
	// ecoPackageKey, for the detail panel, v, n, and adding.
	packages map[string]*ecoPackageEntry
	// registries is the registries every project used at the last load,
	// as registriesKey spells them; when they change, packages is cleared.
	registries string
	// addFrom is the source the add in progress takes its package from,
	// chosen in the search with ctrl+s; empty is the default source.
	addFrom string
	// addSource is the registry the search result being added came from,
	// by URL and by the name the configuration gives it; targets whose
	// configuration may not take the package from it are refused
	// (ecosystem.SourceGate).
	addSource, addSourceName string
	// loadStarted is when the running load's lookups began; loadEnded is
	// set when its last package arrived, until checkLoadEnd reports it.
	// reportLoad is set for a load whose failures the status row must
	// report (the first, or one the user asked for); lastFailed are the
	// packages the previous load could not check.
	loadStarted time.Time
	loadEnded   bool
	reportLoad  bool
	lastFailed  []string
	// lastUnanswered are the sources that had failed while others
	// answered at the last load's end.
	lastUnanswered []string
	// registryHosts are the hosts of each project's registries, by
	// ecoProjectKey, for the loading line and failures.
	registryHosts map[string][]string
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
	// groups are the projects to assess, by adapter, with what their
	// assessment depends on; reassess asks for every group to be assessed
	// again, as ctrl+r does.
	groups   []assessGroup
	reassess bool
	warnings []string
	// inputs are every file the projects were loaded from, with the
	// revisions read right after loading, for the watcher.
	inputs      []string
	inputStates map[string]watchedFileState
}

// ecosystemProgressMsg brings the assessments that arrived since the last
// one, while an adapter is still assessing.
type ecosystemProgressMsg struct {
	generation int
	// batch is the assessment run that sent it; zero is none, and then
	// the generation decides whether it is current.
	batch    int
	assessed []assessedDep
}

type assessedDep struct {
	project *ecoProject
	dep     int
	a       ecosystem.Assessment
}

// ecosystemDetailMsg brings a detail an adapter learned after the load
// (ecosystem.Followup) for one dependency, which already has its answer.
type ecosystemDetailMsg struct {
	generation, batch int
	project           *ecoProject
	dep               int
	detail            ecosystem.Detail
}

type ecosystemAssessedMsg struct {
	generation  int
	batch       int
	projects    []*ecoProject
	assessments [][]ecosystem.Assessment
	// installed[i][j] are the installed version's advisories for a
	// dependency whose lockfile is behind (assessRequested).
	installed [][][]ecosystem.Advisory
}

// newTUIAdapters are the adapters the TUI loads projects with, in section
// order: NuGet's, then every other ecosystem's.
func newTUIAdapters() []ecosystem.Adapter {
	var adapters []ecosystem.Adapter
	if ecosystemEnabled(ecosystem.NuGet) {
		adapters = append(adapters, nuget.New(nuget.Options{}))
	}
	return append(adapters, cliEcosystemAdapters()...)
}

// startEcosystemLoad loads every adapter's projects from the files a scan
// found, then assesses them, each adapter on its own. Results arrive as
// messages; a newer load discards an older one's.
func (m *App) startEcosystemLoad(snapshot *workspaceSnapshot) {
	m.eco.generation++
	generation := m.eco.generation
	m.packages.needs.reset()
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
		m.eco.adapters = newTUIAdapters()
	}
	for _, adapter := range m.eco.adapters {
		if n, ok := adapter.(*nuget.Adapter); ok {
			// The scan parsed the project files and resolved their
			// sources against one revision of the disk; Load uses those.
			n.UseParsed(snapshot.nugetSources(), snapshot.ParsedProjects...)
		}
		if r, ok := adapter.(ecosystem.Refresher); ok && m.eco.refreshSources {
			r.Refresh()
		}
	}
	reassess := m.eco.refreshSources
	m.eco.refreshSources = false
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
				project.Prereleases = policy.AlwaysPrerelease()
				p := &ecoProject{adapter: adapter, project: project, updateTarget: policy}
				p.missing = missesPackages(p, nil)
				if lockfileRestorer(p) {
					p.planRefresh()
				}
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
		recent := map[string]bool{}
		for path, state := range states {
			if writtenDuring(state.ModTime, started, time.Now()) {
				delete(states, path)
				recent[path] = true
			}
		}
		var groups []assessGroup
		for i, adapter := range adapters {
			if len(byAdapter[i]) > 0 {
				groups = append(groups, assessGroup{adapter: adapter, projects: byAdapter[i], signature: assessSignature(byAdapter[i], states, recent, generation)})
			}
		}
		if ctx.Err() != nil {
			return
		}
		send(ecosystemsLoadedMsg{generation: generation, projects: arrangeEcoProjects(loaded), groups: groups, reassess: reassess, warnings: load.warnings, inputs: inputs, inputStates: states})
	}()
}

// writtenDuring reports whether a file modified at modTime may have been
// written between started and now. A stamp well past now came from another
// clock, such as a copy from a machine in another time zone, and says
// nothing. The margin is the clock step a file system stamps
// files with: a few milliseconds, or a second or two where it keeps whole
// seconds. A wider one would make every file of a fresh copy or checkout
// look new, and the watcher reload for no change.
func writtenDuring(modTime int64, started, now time.Time) bool {
	margin := 50 * time.Millisecond
	if modTime%int64(time.Second) == 0 {
		margin = 2 * time.Second
	}
	return modTime >= started.Add(-margin).UnixNano() && modTime <= now.Add(time.Minute).UnixNano()
}

// assessGroup is one adapter's projects of a load, to assess together.
// signature is what their assessment depends on (assessSignature).
type assessGroup struct {
	adapter   ecosystem.Adapter
	projects  []*ecoProject
	signature string
}

// assessBatch is one run of an adapter's assessment. Its answers name the
// projects it started with (origin); a reload that kept the run sends
// them to the reloaded projects (current), which are the same in order.
type assessBatch struct {
	id              int
	adapter         ecosystem.Adapter
	signature       string
	origin, current []*ecoProject
	cancel          context.CancelFunc
	done            bool
}

// assessSignature is what an assessment of projects depends on: each
// project's manifest, platforms, declarations, registries and the content
// of every file it was loaded from. A file written just before the load,
// which the load may have read in an older revision, never matches.
func assessSignature(projects []*ecoProject, states map[string]watchedFileState, recent map[string]bool, generation int) string {
	var b strings.Builder
	for _, p := range projects {
		fmt.Fprintf(&b, "%s\x00%s\x00%s\x00%s\x00%s\x01", p.project.Ecosystem, p.project.Manifest, p.project.Lockfile, strings.Join(p.project.Platforms, ","), p.updateTarget)
		for _, dep := range p.project.Dependencies {
			b.WriteString(ecoDepKey(dep) + "\x00" + string(dep.Role) + "\x02")
		}
		if pm, err := packageManagerOf(p.adapter); err == nil {
			b.WriteString(registriesKey(p.project.Ecosystem, pm.Registries(p.project)))
		}
		inputs := slices.Clone(p.project.Inputs)
		slices.Sort(inputs)
		for _, path := range slices.Compact(inputs) {
			switch state, ok := states[path]; {
			case ok:
				fmt.Fprintf(&b, "\x03%s\x00%x", path, state.Hash)
			case recent[path]:
				fmt.Fprintf(&b, "\x03%s\x00new in load %d", path, generation)
			default:
				fmt.Fprintf(&b, "\x03%s\x00missing", path)
			}
		}
		b.WriteString("\x04")
	}
	return b.String()
}

// startAssessments assesses the groups of a load. A group whose
// signature matches the adapter's last run keeps that run: a done run's
// assessments carried over to the reloaded projects, and a running one's
// answers go to them as they arrive. reassess, or a group that changed,
// starts a new run. It returns the adapters it started a run for.
func (m *App) startAssessments(groups []assessGroup, reassess bool) (fresh []ecosystem.Adapter) {
	if m.send == nil {
		return nil
	}
	var kept []*assessBatch
	for _, g := range groups {
		at := slices.IndexFunc(m.eco.batches, func(b *assessBatch) bool { return b.adapter == g.adapter })
		if at >= 0 {
			b := m.eco.batches[at]
			m.eco.batches = slices.Delete(m.eco.batches, at, at+1)
			if !reassess && b.signature == g.signature && len(b.origin) == len(g.projects) {
				b.current = g.projects
				kept = append(kept, b)
				if b.done {
					logging.Debug("%s: projects unchanged; kept their package data", g.adapter.ID())
				} else {
					logging.Debug("%s: projects unchanged; kept the running lookups", g.adapter.ID())
				}
				continue
			}
			b.cancel()
		}
		lifecycle := m.lifecycle
		if lifecycle == nil {
			lifecycle = context.Background()
		}
		ctx, cancel := context.WithCancel(lifecycle)
		m.eco.lastBatch++
		b := &assessBatch{id: m.eco.lastBatch, adapter: g.adapter, signature: g.signature, origin: g.projects, current: g.projects, cancel: cancel}
		kept = append(kept, b)
		fresh = append(fresh, g.adapter)
		// The limit is read here, on the UI goroutine: the assessment may
		// outlive whoever changes it (a test restoring its default).
		go assessEcoProjects(ctx, m.eco.generation, b.id, g.adapter, g.projects, m.send, metadataStallLimit)
	}
	for _, b := range m.eco.batches {
		b.cancel() // its adapter has no projects any more
	}
	m.eco.batches = kept
	return fresh
}

// stopAssessments ends every assessment run.
func (m *App) stopAssessments() {
	for _, b := range m.eco.batches {
		b.cancel()
	}
	m.eco.batches = nil
}

// batchProjects maps the projects an assessment message names to the
// loaded projects its answers belong to, and reports whether the message
// is current: from a run the loaded projects keep, or, outside any run,
// from the running load.
func (m *App) batchProjects(batch, generation int, projects []*ecoProject) ([]*ecoProject, bool) {
	if batch == 0 {
		return projects, generation == m.eco.generation
	}
	at := slices.IndexFunc(m.eco.batches, func(b *assessBatch) bool { return b.id == batch })
	if at < 0 {
		return nil, false
	}
	b := m.eco.batches[at]
	out := make([]*ecoProject, len(projects))
	for i, p := range projects {
		j := slices.Index(b.origin, p)
		if j < 0 || j >= len(b.current) {
			return nil, false
		}
		out[i] = b.current[j]
	}
	return out, true
}

// progressInterval is how long assessments gather before they reach the
// TUI together, so a large workspace does not rebuild the list once per
// package.
const progressInterval = 25 * time.Millisecond

// assessEcoProjects assesses projects with adapter and sends the answers:
// as they arrive, every progressInterval, then all of them together. A
// project with a lockfile behind its manifest is assessed at the version
// the manifest asks for, in one batch (assessRequested).
func assessEcoProjects(ctx context.Context, generation, batchID int, adapter ecosystem.Adapter, projects []*ecoProject, send func(ui.Event), stall time.Duration) {
	ctx, sp := timing.Start(ctx, timing.Ecosystem, "assess", string(adapter.ID()))
	defer sp.End()
	// A source that sends nothing for stall is given up on;
	// ctx, which a newer load ends, still decides whether results are sent.
	guard := newStallGuard(ctx, stall)
	defer guard.stop()
	// An adapter that learns details later (ecosystem.Followup) sends
	// them once the load ends, without holding it up or counting as it.
	followup, follows := adapter.(ecosystem.Followup)
	assessCtx := guard.ctx
	if follows {
		assessCtx = ecosystem.WithFollowups(assessCtx)
	}
	followUp := func(list []ecosystem.Project, assessments [][]ecosystem.Assessment) {
		if !follows || ctx.Err() != nil {
			return
		}
		followup.Followups(ctx, list, assessments, func(project, dep int, d ecosystem.Detail) {
			if project >= 0 && project < len(projects) && ctx.Err() == nil {
				send(ecosystemDetailMsg{generation: generation, batch: batchID, project: projects[project], dep: dep, detail: d})
			}
		})
	}
	adapter = progressAdapter{Adapter: adapter, progress: guard.progress}
	list := make([]ecosystem.Project, len(projects))
	behind := false
	v := adapter.Versioning()
	for j, p := range projects {
		list[j] = p.project
		for _, dep := range p.project.Dependencies {
			if _, ok := model.LockBehind(dep, v); ok {
				behind = true
			}
		}
	}
	if behind {
		assessments, installed := assessRequested(assessCtx, adapter, list)
		if guard.gaveUp() {
			markUnanswered(list, assessments, stall)
		}
		answered := followupCopy(follows, assessments)
		if ctx.Err() == nil {
			send(ecosystemAssessedMsg{generation: generation, batch: batchID, projects: projects, assessments: assessments, installed: installed})
		}
		followUp(list, answered)
		return
	}
	out := make([][]ecosystem.Assessment, len(list))
	for i, project := range list {
		out[i] = make([]ecosystem.Assessment, len(project.Dependencies))
	}
	var mu sync.Mutex
	var batch []assessedDep
	var timer *time.Timer
	flush := func() {
		mu.Lock()
		sending := batch
		batch, timer = nil, nil
		mu.Unlock()
		if len(sending) > 0 && ctx.Err() == nil {
			send(ecosystemProgressMsg{generation: generation, batch: batchID, assessed: sending})
		}
	}
	adapter.Assess(assessCtx, list, func(project, dep int, a ecosystem.Assessment) {
		if project < 0 || project >= len(out) || dep < 0 || dep >= len(out[project]) {
			return
		}
		if guard.gaveUp() {
			markUnansweredOne(list[project].Dependencies[dep], &a, stall)
		}
		mu.Lock()
		defer mu.Unlock()
		out[project][dep] = a
		batch = append(batch, assessedDep{project: projects[project], dep: dep, a: a})
		if timer == nil {
			timer = time.AfterFunc(progressInterval, flush)
		}
	})
	mu.Lock()
	if timer != nil {
		timer.Stop()
	}
	batch, timer = nil, nil
	mu.Unlock()
	if guard.gaveUp() {
		markUnanswered(list, out, stall)
	}
	answered := followupCopy(follows, out)
	if ctx.Err() == nil {
		send(ecosystemAssessedMsg{generation: generation, batch: batchID, projects: projects, assessments: out})
	}
	followUp(list, answered)
}

// followupCopy is a copy of assessments for Followups, taken before the
// UI receives them: the UI changes its rows (handleEcosystemDetail, an
// edit) while Followups still reads them. Nil when there is no Followup.
func followupCopy(follows bool, assessments [][]ecosystem.Assessment) [][]ecosystem.Assessment {
	if !follows {
		return nil
	}
	out := make([][]ecosystem.Assessment, len(assessments))
	for i, row := range assessments {
		out[i] = slices.Clone(row)
	}
	return out
}

// lockfileRestorer reports whether r restores p with the adapter's
// restore step for p alone. NuGet's restore plans across the
// workspace's projects instead (restoreNuGet), so its projects are left to
// that.
func lockfileRestorer(p *ecoProject) bool {
	_, ok := p.adapter.(ecosystem.Restorer)
	return ok && !workspaceRestore(p)
}

// workspaceRestore reports whether p is restored with every project of its
// ecosystem planned together: NuGet, whose restore also brings along the
// projects that read an edited file.
func workspaceRestore(p *ecoProject) bool { return p.project.Ecosystem == ecosystem.NuGet }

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

func (m *App) handleEcosystemsLoaded(msg ecosystemsLoadedMsg) ui.Effect {
	if msg.generation != m.eco.generation {
		return nil
	}
	m.eco.loading = false
	for _, warning := range msg.warnings {
		logging.Warn("%s", warning)
	}
	m.eco.inputs = msg.inputs
	if m.watchInputs != nil && len(msg.inputs) > 0 {
		m.watchInputs.addPaths(msg.inputs, msg.inputStates)
	}
	first := len(m.eco.projects) == 0
	if len(msg.projects) == 0 && first && m.eco.filter == "" {
		m.resetPending(nil, false, false)
		m.noteUnreadableFiles(msg.warnings)
		m.logReloaded()
		return nil // nothing to show or clear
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
	m.keepMoves()
	prior := loadProgress{done: m.ctx.LoadingDone, total: m.ctx.LoadingTotal, started: m.eco.loadStarted, pending: m.ctx.PendingPackages, answered: m.eco.answered}
	m.resetPending(msg.projects, first, msg.reassess)
	if m.eco.filter != "" && !slices.Contains(m.presentEcosystems(), m.eco.filter) {
		m.eco.filter = ""
	}
	// The workspace scan reports a workspace without projects as an
	// error; once projects load, that no longer describes it. Any other
	// status, such as the result of a write, stays.
	if len(msg.projects) > 0 && m.ctx.StatusIsErr && isNoProjectsError(m.ctx.StatusLine) {
		m.ctx.StatusLine, m.ctx.StatusIsErr = "", false
	}
	m.refreshProjectItems()
	m.refreshRowsKeepingSelection()
	m.noteUnreadableFiles(msg.warnings)
	m.logReloaded()
	if msg.groups != nil || len(msg.projects) == 0 {
		m.carryOnLoad(prior, m.startAssessments(msg.groups, msg.reassess))
	}
	return ui.Batch(m.reconcileEcoPackages(), m.refreshGraph())
}

// loadProgress is the footer's count of a load's lookups before a reload.
type loadProgress struct {
	done, total int
	started     time.Time
	// pending are the names the load waited for; answered, those of them
	// with a first answer.
	pending, answered set.Set[string]
}

// carryOnLoad keeps the count and the time of the load before a reload
// when the reload waits only for packages that load was waiting for, from
// lookups it kept running: the footer goes on from 4/30 and 12s rather
// than start again at 0/26 and 0s. fresh are the adapters the reload
// started new lookups for.
func (m *App) carryOnLoad(prior loadProgress, fresh []ecosystem.Adapter) {
	waiting := m.ctx.LoadingTotal
	if waiting == 0 || prior.started.IsZero() || waiting > prior.pending.Len() || waiting > prior.total {
		return
	}
	for name := range m.ctx.PendingPackages {
		if !prior.pending.Contains(name) {
			return
		}
	}
	for _, p := range m.eco.projects {
		if !slices.Contains(fresh, p.adapter) {
			continue
		}
		for _, dep := range p.project.Dependencies {
			if m.ctx.PendingPackages.Contains(dep.Name) {
				return // a new lookup answers it
			}
		}
	}
	// The names the earlier load had a first answer for stay counted.
	answered := set.New[string]()
	for name := range m.ctx.PendingPackages {
		if prior.answered.Contains(name) {
			answered.Add(name)
		}
	}
	m.eco.answered = answered
	m.ctx.LoadingDone, m.ctx.LoadingTotal = min(prior.total-waiting+answered.Len(), prior.total-1), prior.total
	m.eco.loadStarted = prior.started
}

// resetPending starts counting the packages projects wait for: every
// dependency from a registry without a current assessment. first is set
// on the first load, which the footer shows as loading the workspace's
// packages. retry is set when the load asks the sources again, so failed
// lookups are made again too.
func (m *App) resetPending(projects []*ecoProject, first, retry bool) {
	m.eco.pending = make(map[string]int)
	m.eco.answered = set.New[string]()
	m.ctx.PendingPackages = set.New[string]()
	for _, p := range projects {
		for i, dep := range p.project.Dependencies {
			if !model.FromRegistry(dep) || dep.Role == ecosystem.RoleDownload || !p.awaitsLookup(i, retry) {
				continue // not fetched, not listed, or already known
			}
			m.eco.pending[dep.Name]++
			m.ctx.PendingPackages.Add(dep.Name)
		}
	}
	m.ctx.LoadingDone, m.ctx.LoadingTotal = 0, m.ctx.PendingPackages.Len()
	m.ctx.Loading = first && m.ctx.LoadingTotal > 0
	m.eco.loadStarted = m.timeNow()
	m.eco.loadEnded = false
	m.eco.reportLoad = first || m.activeReload.reason == manualReloadReason
}

// awaitsLookup reports whether dependency i of p waits for a lookup: it
// has no assessment or a stale one, or, when retry is set because the
// load asks the sources again (Ctrl+R, a NuGet.Config change), a failed
// one. The load ends, and reports its failures, when every such answer
// has come.
func (p *ecoProject) awaitsLookup(i int, retry bool) bool {
	return i >= len(p.assessments) || (i < len(p.stale) && p.stale[i]) || (retry && p.assessments[i].Err != "")
}

// arrived counts dependency i of p as assessed. The footer's count goes
// up with a package's first answer, as its row does; the load ends with
// the last answer of every package, and until then the count stays below
// the total.
func (m *App) arrived(p *ecoProject, i int) {
	dep := p.project.Dependencies[i]
	n, ok := m.eco.pending[dep.Name]
	if !ok || !model.FromRegistry(dep) {
		return
	}
	if m.eco.answered == nil {
		m.eco.answered = set.New[string]()
	}
	if !m.eco.answered.Contains(dep.Name) {
		m.eco.answered.Add(dep.Name)
		m.ctx.LoadingDone = min(m.ctx.LoadingDone+1, m.ctx.LoadingTotal-1)
	}
	if n > 1 {
		m.eco.pending[dep.Name] = n - 1
		return
	}
	delete(m.eco.pending, dep.Name)
	m.ctx.PendingPackages.Remove(dep.Name)
	if m.ctx.PendingPackages.Len() == 0 {
		m.ctx.LoadingDone = m.ctx.LoadingTotal
		m.ctx.Loading = false
		m.eco.loadEnded = true
	}
}

// reconcileEcoPackages keeps the registry data a reload can trust: a
// lookup that failed is made again when next needed, and so is every
// lookup once the registries the projects use have changed. Registries may
// read configuration files, so they are read in an effect.
func (m *App) reconcileEcoPackages() ui.Effect {
	for key, entry := range m.eco.packages {
		if entry.err != nil {
			delete(m.eco.packages, key)
		}
	}
	projects := make([]*ecoProject, len(m.eco.projects))
	for i, p := range m.eco.projects {
		projects[i] = &ecoProject{adapter: p.adapter, project: p.project}
	}
	generation := m.eco.generation
	return func() ui.Event {
		keys := make([]string, 0, len(projects))
		hosts := make(map[string][]string, len(projects))
		for _, p := range projects {
			if pm, err := packageManagerOf(p.adapter); err == nil {
				registries := pm.Registries(p.project)
				keys = append(keys, registriesKey(p.project.Ecosystem, registries))
				for _, r := range registries {
					if host := registryHostOf(r.URL); host != "" && !slices.Contains(hosts[ecoProjectKey(p)], host) {
						hosts[ecoProjectKey(p)] = append(hosts[ecoProjectKey(p)], host)
					}
				}
			}
		}
		slices.Sort(keys)
		return ecoRegistriesMsg{generation: generation, signature: strings.Join(slices.Compact(keys), "\x03"), hosts: hosts}
	}
}

// ecoRegistriesMsg carries the registries every project of a load uses, as
// registriesKey spells them.
type ecoRegistriesMsg struct {
	generation int
	signature  string
	// hosts are each project's registry hosts, by ecoProjectKey.
	hosts map[string][]string
}

func (m *App) handleEcoRegistries(msg ecoRegistriesMsg) {
	if msg.generation != m.eco.generation {
		return
	}
	if m.eco.registries != "" && msg.signature != m.eco.registries {
		go logging.Info("Package registries changed; refreshing the registry data of the workspace's packages")
		m.eco.packages = nil
		m.refreshDetail()
	}
	m.eco.registries = msg.signature
	m.eco.registryHosts = msg.hosts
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

// progressRows spaces out the rebuilds of the package list while a load's
// answers arrive. Building the rows of a large workspace takes long enough
// that one per progress message would leave the event loop no time for
// keys.
type progressRows struct {
	// cost is how long the last rebuild took, and done when it ended.
	cost time.Duration
	done time.Time
	// waiting is set while a progressRowsMsg is on its way.
	waiting bool
}

// progressRowsMsg rebuilds the rows with the answers that arrived since
// the last rebuild.
type progressRowsMsg struct{}

// progressShare is how many times its own length a rebuild is followed by
// time for everything else.
const progressShare = 4

// wait is how long after now the next rebuild may start: no time when they
// are quick, or the last one is long enough ago.
func (r progressRows) wait(now time.Time) time.Duration {
	return max(0, r.cost*progressShare-now.Sub(r.done))
}

// showProgress rebuilds the rows for the answers so far, unless the end of
// the load has already done it.
func (m *App) showProgress() {
	if !m.eco.progress.waiting {
		return
	}
	m.eco.progress.waiting = false
	start := time.Now()
	m.refreshRowsKeepingSelection()
	m.eco.progress.done = time.Now()
	m.eco.progress.cost = m.eco.progress.done.Sub(start)
}

func (m *App) handleEcosystemProgress(msg ecosystemProgressMsg) ui.Effect {
	for _, d := range msg.assessed {
		projects, current := m.batchProjects(msg.batch, msg.generation, []*ecoProject{d.project})
		if !current {
			return nil
		}
		p := projects[0]
		n := len(p.project.Dependencies)
		if d.dep >= n {
			continue
		}
		if len(p.assessments) != n {
			// The first answer: the rest still load.
			p.assessments = make([]ecosystem.Assessment, n)
			p.stale = make([]bool, n)
			for i := range p.stale {
				p.stale[i] = true
			}
		}
		p.assessments[d.dep] = d.a
		if p.stale != nil {
			p.stale[d.dep] = false
		}
		if !d.a.AdvisoriesPending {
			// An answer whose advisories are still coming shows its
			// versions; the package counts as loaded once they come.
			m.arrived(p, d.dep)
		}
	}
	m.checkLoadEnd()
	if m.eco.progress.waiting {
		return nil
	}
	m.eco.progress.waiting = true
	if wait := m.eco.progress.wait(time.Now()); wait > 0 {
		return ui.Tick(wait, func(time.Time) ui.Event { return progressRowsMsg{} })
	}
	m.showProgress()
	return nil
}

// handleEcosystemDetail adds a detail learned after the load to the
// dependency's answer. An answer replaced since, by an edit or a reload,
// is left alone: its own load brings its details.
func (m *App) handleEcosystemDetail(msg ecosystemDetailMsg) {
	projects, current := m.batchProjects(msg.batch, msg.generation, []*ecoProject{msg.project})
	if !current {
		return
	}
	p := projects[0]
	if msg.dep < 0 || msg.dep >= len(p.assessments) || p.stale != nil && msg.dep < len(p.stale) && p.stale[msg.dep] {
		return
	}
	a := &p.assessments[msg.dep]
	named := msg.detail.Successor != "" && a.Successor != msg.detail.Successor
	if a.Err != "" || !named && !msg.detail.Limits {
		return
	}
	if named {
		a.Successor = msg.detail.Successor
	}
	m.refreshRowsKeepingSelection()
}

func (m *App) handleEcosystemAssessed(msg ecosystemAssessedMsg) {
	projects, current := m.batchProjects(msg.batch, msg.generation, msg.projects)
	if !current {
		return
	}
	for _, b := range m.eco.batches {
		if b.id == msg.batch {
			b.done = true
		}
	}
	msg.projects = projects
	for i, p := range msg.projects {
		for j := range p.project.Dependencies {
			// A dependency the load did not count is ignored by arrived.
			if p.awaitsLookup(j, true) || p.assessments[j].AdvisoriesPending {
				m.arrived(p, j)
			}
		}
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
	m.logSourceFailures(msg.projects)
	m.eco.progress.waiting = false
	m.refreshRowsKeepingSelection()
	m.checkLoadEnd()
	for _, p := range m.eco.projects {
		if p.assessments == nil || p.stale != nil {
			return // another adapter's answer is still to come
		}
	}
	m.eco.keepRow = false
	m.eco.selectName = ""
}

// refreshRowsKeepingSelection rebuilds the package rows after new data,
// keeping the selected package and the detail panel's scroll.
func (m *App) refreshRowsKeepingSelection() {
	selectedPackage := m.packageSelection().name
	offset := m.detail.vp.YOffset()
	m.packages.atTop = m.packages.atTop && m.packages.cursor == m.firstSelectableRow()
	// After an update the cursor keeps its row unless the user has moved it.
	keepRow := m.eco.keepRow && m.packages.cursor == m.eco.keepRowAt
	m.packages.settled.forget()
	m.rebuildPackageRows()
	switch {
	case keepRow:
		m.packages.cursor = m.selectableRow(min(m.eco.keepRowAt, max(0, len(m.packages.rows)-1)), 1)
		m.eco.keepRowAt = m.packages.cursor
		m.clampOffset()
	case m.eco.selectName != "" && slices.ContainsFunc(m.packages.rows, func(row packageRow) bool {
		return row.rule == nil && strings.EqualFold(row.name, m.eco.selectName)
	}):
		m.selectPackageByName(m.eco.selectName)
		m.eco.selectName = ""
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
