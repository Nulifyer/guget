package main

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
	"github.com/nulifyer/guget/internal/set"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

func (m *App) openSearch() ui.Effect {
	if !m.canMutate() {
		return m.noticeStatus("Wait for the save or workspace reload to finish")
	}
	if m.search.cancel != nil {
		m.search.cancel()
	}
	m.search = packageSearch{
		sectionBase: sectionBase{app: m, baseWidth: 90, minWidth: 56, maxMargin: 4, requestID: m.nextRequestID()},
		input:       m.search.input,
		// Prereleases are searched when the update-target policy follows
		// them; ctrl+t changes that for this search.
		prerelease: m.updateTarget.AlwaysPrerelease(),
	}
	m.search.input.Reset()
	m.search.active = true
	m.ctx.StatusLine = ""
	return m.search.input.Focus()
}

func (s *packageSearch) closeOverlay() {
	if s.cancel != nil {
		s.cancel()
	}
	s.input.Blur()
	s.sectionBase.closeOverlay()
}

func (s *packageSearch) FooterKeys() []kv {
	keys := []kv{{"↑↓", "nav"}, {"enter", "select"}}
	if len(s.ecoChoices) > 1 {
		keys = append(keys, kv{"tab", "ecosystem"})
	}
	if len(s.sources) > 1 {
		keys = append(keys, kv{"^s", "source"})
	}
	return append(keys, kv{"esc", "close"})
}

// resetSources offers the sources of the ecosystem searched, when its
// manifests name one and there is more than one to choose, starting at the
// default. An adapter's AddSources may read configuration files (Cargo's
// config.toml), so the sources are read in an effect; until they arrive
// the search uses the default source.
func (s *packageSearch) resetSources() ui.Effect {
	s.sources, s.source = nil, ""
	if !s.ecoMode() || len(s.ecoProjects) == 0 {
		return nil
	}
	p := s.ecoProjects[0]
	if _, ok := p.adapter.(ecosystem.SourceChooser); !ok {
		return nil
	}
	snapshot := &ecoProject{adapter: p.adapter, project: p.project}
	requestID, eco := s.requestID, s.eco
	return func() ui.Event {
		return searchSourcesMsg{requestID: requestID, eco: eco, sources: addSources(snapshot)}
	}
}

// searchSourcesMsg carries the sources of the ecosystem a search asks.
type searchSourcesMsg struct {
	requestID int
	eco       ecosystem.ID
	sources   []string
}

// sourcesReady offers the sources read for the ecosystem still searched.
func (s *packageSearch) sourcesReady(msg searchSourcesMsg) {
	if !s.active || msg.requestID != s.requestID || msg.eco != s.eco || s.sources != nil {
		return
	}
	if len(msg.sources) > 1 {
		s.sources, s.source = msg.sources, msg.sources[0]
	}
}

// chosenSource is the source to search and add from: empty for the
// default, which behaves as a search without a source.
func (s *packageSearch) chosenSource() string {
	if len(s.sources) == 0 || s.source == s.sources[0] {
		return ""
	}
	return s.source
}

// cycleSource moves the search to the next or previous source and searches
// the query there.
func (s *packageSearch) cycleSource(delta int) ui.Effect {
	if len(s.sources) < 2 || s.fetchingVersion {
		return nil
	}
	at := max(0, slices.Index(s.sources, s.source))
	s.source = s.sources[(at+delta+len(s.sources))%len(s.sources)]
	return s.researchQuery()
}

// researchQuery clears the results and searches the query again.
func (s *packageSearch) researchQuery() ui.Effect {
	if s.cancel != nil {
		s.cancel()
	}
	s.results, s.ecoResults, s.cursor, s.err = nil, nil, 0, nil
	if s.lastQuery == "" {
		s.loading = false
		s.debounceID++
		return nil
	}
	s.loading = true
	return s.debounceCmd(s.lastQuery)
}

// ecoMode reports whether the search asks another ecosystem's registries
// rather than NuGet's sources.
func (s *packageSearch) ecoMode() bool { return s.eco != "" && s.eco != ecosystem.NuGet }

// searchEcosystems are the ecosystems / can search, and the one it starts
// with. A selected project of another ecosystem searches its own; in a
// workspace of more than one ecosystem the rest offer each, starting with
// the selected project's, the ecosystem filter, or the first. A NuGet-only
// workspace has no choices, and / searches NuGet as it always has.
func (m *App) searchEcosystems() (choices []ecosystem.ID, first ecosystem.ID) {
	if eco := m.selectedEco(); eco != nil {
		return []ecosystem.ID{eco.project.Ecosystem}, eco.project.Ecosystem
	}
	present := m.presentEcosystems()
	if len(m.eco.projects) == 0 || len(present) == 0 {
		return nil, ""
	}
	first = present[0]
	if m.eco.filter != "" && slices.Contains(present, m.eco.filter) {
		first = m.eco.filter
	}
	if m.selectedProject() != nil && slices.Contains(present, ecosystem.NuGet) {
		first = ecosystem.NuGet
	}
	return present, first
}

// searchProjects are the projects whose registries a search of id asks:
// the selected project, or every project of id.
func (m *App) searchProjects(id ecosystem.ID) []*ecoProject {
	if id == "" || id == ecosystem.NuGet {
		return nil
	}
	if eco := m.selectedEco(); eco != nil {
		return []*ecoProject{eco}
	}
	var out []*ecoProject
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == id {
			out = append(out, p)
		}
	}
	return out
}

// cycleEcosystem moves the search to the next or previous ecosystem and
// searches the query there.
func (s *packageSearch) cycleEcosystem(delta int) ui.Effect {
	if len(s.ecoChoices) < 2 || s.fetchingVersion {
		return nil
	}
	at := max(0, slices.Index(s.ecoChoices, s.eco))
	s.eco = s.ecoChoices[(at+delta+len(s.ecoChoices))%len(s.ecoChoices)]
	s.ecoProjects = s.app.searchProjects(s.eco)
	return ui.Batch(s.resetSources(), s.researchQuery())
}

func (s *packageSearch) resultCount() int {
	if s.ecoMode() {
		return len(s.ecoResults)
	}
	return len(s.results)
}

// chooseEcoResult adds the result under the cursor: its versions next.
func (s *packageSearch) chooseEcoResult() ui.Effect {
	selected := s.ecoResults[s.cursor]
	if eco := s.app.selectedEco(); eco != nil && declares(eco, selected.Name) {
		s.closeOverlay()
		s.input.Blur()
		return s.app.errorStatus("▲ " + selected.Name + " is in project")
	}
	s.fetchingVersion = true
	s.err = nil
	s.app.eco.addFrom = s.chosenSource()
	return s.app.awaitEcoPackage("add", packageRow{}, selected.project, selected.Source, selected.Name)
}

func (s *packageSearch) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		return nil
	case "]":
		s.Resize(4)
		return nil
	case "esc":
		s.closeOverlay()
		s.input.Blur()
		return nil

	case "up", "ctrl+p":
		if s.cursor > 0 {
			s.cursor--
		}
		return nil

	case "down", "ctrl+n":
		if s.cursor < s.resultCount()-1 {
			s.cursor++
		}
		return nil

	case "tab":
		return s.cycleEcosystem(1)

	case "shift+tab":
		return s.cycleEcosystem(-1)

	case "ctrl+s":
		return s.cycleSource(1)

	case "ctrl+t":
		if s.ecoMode() || s.fetchingVersion {
			return nil
		}
		s.prerelease = !s.prerelease
		return s.researchQuery()

	case "enter":
		if s.loading || s.fetchingVersion || s.cursor < 0 || s.cursor >= s.resultCount() {
			return nil
		}
		if s.ecoMode() {
			return s.chooseEcoResult()
		}
		selected := s.results[s.cursor]
		s.fetchingVersion = true
		s.err = nil
		requestID := s.requestID
		// Check if already installed in this project
		if proj := s.app.selectedProject(); proj != nil {
			for ref := range proj.Packages {
				if strings.EqualFold(ref.Name, selected.ID) {
					s.closeOverlay()
					s.input.Blur()
					return s.app.errorStatus("▲ " + selected.ID + " is in project")
				}
			}
		}
		// Use cached info if we already fetched this package (e.g. it's in another project).
		if cached, ok := s.app.ctx.Results[selected.ID]; ok && cached.pkg != nil && strings.EqualFold(cached.source, selected.Source) {
			return func() ui.Event {
				return packageFetchedMsg{requestID: requestID, info: cached.pkg, source: cached.source}
			}
		}
		return s.fetchPackageCmd(selected.ID, selected.Source)
	}
	return s.handleInput(msg)
}

func (s *packageSearch) handleInput(msg ui.Event) ui.Effect {
	if s.fetchingVersion {
		return nil
	}

	// Forward typing and bracketed paste to the same query/debounce path.
	var cmd ui.Effect
	s.input, cmd = s.input.Update(msg)
	newQuery := s.input.Value()

	if newQuery == "" {
		if s.cancel != nil {
			s.cancel()
		}
		s.results = nil
		s.ecoResults = nil
		s.cursor = 0
		s.err = nil
		s.loading = false
		s.debounceID++ // invalidate any in-flight debounce
		s.lastQuery = ""
		return cmd
	}

	if newQuery != s.lastQuery {
		if s.cancel != nil {
			s.cancel()
		}
		s.results = nil
		s.ecoResults = nil
		s.cursor = 0
		s.err = nil
		s.lastQuery = newQuery
		s.loading = true
		return ui.Batch(cmd, s.debounceCmd(newQuery))
	}
	return cmd
}

func (s *packageSearch) debounceCmd(query string) ui.Effect {
	s.debounceID++
	id := s.debounceID
	requestID := s.requestID
	return ui.Tick(500*time.Millisecond, func(t time.Time) ui.Event {
		return searchDebounceMsg{requestID: requestID, id: id, query: query}
	})
}

func (s *packageSearch) doSearchCmd(query string) ui.Effect {
	if s.ecoMode() {
		return s.doEcoSearchCmd(query)
	}
	allows := s.app.searchAllows()
	// A query that names a privately mapped package is not sent to
	// nuget.org.
	services := nuget.SearchServices(s.app.ctx.NugetServices, query, func(service *NugetService, id string) bool {
		return allows(service.SourceName(), service.SourceURL(), id)
	})
	prerelease := s.prerelease
	requestID, id := s.requestID, s.debounceID
	ctx, cancel := context.WithCancel(s.app.lifecycle)
	s.cancel = cancel
	return func() ui.Event {
		defer cancel()
		if len(services) == 0 {
			return searchResultsMsg{requestID: requestID, id: id, query: query, err: fmt.Errorf("no metadata-capable NuGet sources are available")}
		}
		type sourceResult struct {
			results []SearchResult
			err     error
			source  string
			url     string
			index   int
		}

		ch := make(chan sourceResult, len(services))
		for index, svc := range services {
			go func(index int, svc *NugetService) {
				results, err := svc.SearchOptionsContext(ctx, query, 50, prerelease)
				ch <- sourceResult{results: results, err: err, source: svc.SourceName(), url: svc.SourceURL(), index: index}
			}(index, svc)
		}
		ordered := make([]sourceResult, len(services))
		for range services {
			sr := <-ch
			ordered[sr.index] = sr
		}

		seen := set.New[string]()
		var merged []SearchResult
		var lastErr error
		for _, sr := range ordered {
			if sr.err != nil {
				lastErr = sr.err
				logging.Warn("search source [%s] failed: %v", sr.source, sr.err)
				continue
			}
			for _, r := range sr.results {
				key := strings.ToLower(r.ID) + "\x00" + strings.ToLower(sr.source)
				if seen.Contains(key) {
					continue
				}
				// Only include results the selected project's sources allow
				// from the source that found them.
				if !allows(sr.source, sr.url, r.ID) {
					continue
				}
				seen.Add(key)
				r.Source = sr.source
				merged = append(merged, r)
			}
		}
		if len(merged) == 0 && lastErr != nil {
			return searchResultsMsg{requestID: requestID, id: id, query: query, err: lastErr}
		}
		// Push exact matches to the top.
		lowerQ := strings.ToLower(query)
		sort.SliceStable(merged, func(i, j int) bool {
			iExact := strings.ToLower(merged[i].ID) == lowerQ
			jExact := strings.ToLower(merged[j].ID) == lowerQ
			return iExact && !jExact
		})
		return searchResultsMsg{requestID: requestID, id: id, results: merged, query: query}
	}
}

// doEcoSearchCmd searches the registries of the search's projects.
func (s *packageSearch) doEcoSearchCmd(query string) ui.Effect {
	projects, name, source := s.ecoProjects, s.app.ecosystemName(s.eco), s.chosenSource()
	requestID, id := s.requestID, s.debounceID
	ctx, cancel := context.WithCancel(s.app.ecoContext())
	s.cancel = cancel
	return func() ui.Event {
		defer cancel()
		if source != "" {
			// Search from the projects whose manifests can name the
			// source; AddSources may read their configuration.
			var offering []*ecoProject
			for _, p := range projects {
				if _, err := chooseSource(p, source); err == nil {
					offering = append(offering, p)
				}
			}
			projects = offering
		}
		if len(projects) == 0 {
			return searchResultsMsg{requestID: requestID, id: id, query: query, err: fmt.Errorf("no %s project to search from", name)}
		}
		results, failures, _ := ecoSearchFrom(ctx, projects, source, query, 50)
		for _, err := range failures {
			logging.Warn("search %s failed: %v", name, logging.RedactCredentials(err.Error()))
		}
		if len(results) == 0 && len(failures) > 0 {
			return searchResultsMsg{requestID: requestID, id: id, query: query, err: fmt.Errorf("%s", logging.RedactCredentials(failures[0].Error()))}
		}
		return searchResultsMsg{requestID: requestID, id: id, query: query, ecoResults: results}
	}
}

func (s *packageSearch) fetchPackageCmd(id, source string) ui.Effect {
	allows := s.app.searchAllows()
	var services []*NugetService
	for _, service := range s.app.ctx.NugetServices {
		if strings.EqualFold(service.SourceName(), source) && allows(service.SourceName(), service.SourceURL(), id) {
			services = append(services, service)
		}
	}
	// The versions offered carry the vulnerabilities the target project's
	// audit sources, or every project's, list.
	scope := workspaceScope
	if project := s.app.selectedProject(); project != nil {
		if scopes := s.app.ctx.SourceMapping.ScopesForPaths(project.FilePath); len(scopes) == 1 {
			scope = scopes[0]
		}
	}
	vulnerabilitySources := s.app.ctx.SourceMapping.VulnerabilitySources(scope)
	requestID := s.requestID
	ctx, cancel := context.WithCancel(s.app.lifecycle)
	s.cancel = cancel
	return func() ui.Event {
		defer cancel()
		if len(services) == 0 {
			return packageFetchedMsg{requestID: requestID, err: fmt.Errorf("no metadata-capable NuGet source is available for %q", id)}
		}
		var lastErr error
		for _, svc := range services {
			info, err := svc.SearchExactContext(ctx, id)
			if err == nil {
				info = withKnownVulnerabilities(ctx, vulnerabilitySources, packageMetadata{Info: info}).Info
				return packageFetchedMsg{requestID: requestID, info: info, source: svc.SourceName()}
			}
			lastErr = err
		}
		return packageFetchedMsg{requestID: requestID, err: lastErr}
	}
}

// searchAllows returns which search results may be offered: those the
// selected project's NuGet configuration allows from the source that found
// them, or in All Projects those some project allows. Adding re-checks the
// target projects (addSourceProblem).
func (m *App) searchAllows() func(name, url, packageID string) bool {
	mapping := m.ctx.SourceMapping
	if project := m.selectedProject(); project != nil {
		path := project.FilePath
		return func(name, url, packageID string) bool { return mapping.AllowsFor(path, name, url, packageID) }
	}
	return mapping.Allows
}

// renderEcoResults draws an ecosystem search's results as the NuGet ones
// are drawn: name, source, and the latest version, marked against the
// selected project's declaration.
func (s *packageSearch) renderEcoResults(lines []string, regions []mouseRegion, innerW, colID, colSource, colVer, maxVisible int) ([]string, []mouseRegion) {
	installed := map[string]string{}
	var v ecosystem.Versioning
	if eco := s.app.selectedEco(); eco != nil {
		v = eco.adapter.Versioning()
		for _, dep := range eco.project.Dependencies {
			current := dep.Resolved
			if current == "" {
				current = v.Floor(dep.EffectiveSpec)
			}
			installed[strings.ToLower(dep.Name)] = current
		}
	}
	start := 0
	if s.cursor >= maxVisible {
		start = s.cursor - maxVisible + 1
	}
	end := min(len(s.ecoResults), start+maxVisible)
	for i := start; i < end; i++ {
		r := s.ecoResults[i]
		prefix, idStyle := "  ", styleText
		if i == s.cursor {
			prefix, idStyle = styleAccent.Render("▶ "), styleAccentBold
		}
		source := ""
		if r.Source != "" {
			source = model.SourceLabel(r.project.adapter, ecosystem.Dependency{Source: r.Source})
		}
		icon := " "
		if current, ok := installed[strings.ToLower(r.Name)]; ok && v != nil {
			c, comparable := v.Compare(r.Latest, current)
			switch {
			case comparable && c > 0:
				icon = styleYellow.Render("↑")
			case comparable && c < 0:
				icon = styleMuted.Render("↓")
			default:
				icon = styleGreen.Render("✓")
			}
		} else if r.Deprecated != "" {
			icon = styleYellow.Render("~")
		}
		verText := truncate(r.Latest, colVer-2)
		ver := icon + strings.Repeat(" ", max(0, colVer-2-style.Width(verText))) + styleSubtle.Render(verText)
		line := prefix + padRight(idStyle.Render(truncate(r.Name, colID-1)), colID) + padRight(styleMuted.Render(truncate(source, colSource-2)), colSource) + ver
		lines = append(lines, line)
		queryID, index := s.debounceID, i
		regions = append(regions, mouseRegion{
			rect: mouseRect{x: overlayContentX, y: overlayContentY + len(lines) - 1, w: innerW, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				if s.debounceID != queryID || index >= len(s.ecoResults) {
					return nil
				}
				s.cursor = index
				return s.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
			},
		})
	}
	return lines, regions
}

func (s *packageSearch) Render() string {
	w := s.Width()
	innerW := w - 6 // border (2) + padding (2*2)
	s.input.SetWidth(innerW)
	regions := []mouseRegion{overlayCloseRegion(w, s.HandleKey)}

	var lines []string

	// Title row
	proj := s.app.selectedProject()
	title := "Add Package"
	if proj != nil {
		title += "  " + proj.FileName
	} else if eco := s.app.selectedEco(); eco != nil {
		title += "  " + ecoProjectName(eco)
	}
	if len(s.ecoChoices) > 1 {
		// tab cycles; the brackets mark the ecosystem searched.
		var names []string
		for _, id := range s.ecoChoices {
			name := s.app.ecosystemName(id)
			if id == s.eco {
				name = "[" + name + "]"
			}
			names = append(names, name)
		}
		title += "  " + strings.Join(names, " ")
	}
	if len(s.sources) > 1 {
		// ctrl+s cycles; the brackets mark the source searched.
		var names []string
		for _, source := range s.sources {
			if source == s.source {
				source = "[" + source + "]"
			}
			names = append(names, source)
		}
		title += "  from " + strings.Join(names, " ")
	}
	if s.prerelease && !s.ecoMode() {
		// ctrl+t turns prereleases on and off; the title says when they
		// are on, so a search without them looks as it always has.
		title += "  +prerelease"
	}
	lines = append(lines, overlayTitleLine(title, innerW))

	// Text input
	lines = append(lines, s.input.View())
	regions = append(regions, mouseRegion{
		rect: mouseRect{x: overlayContentX, y: overlayContentY + 1, w: innerW, h: 1},
		click: func(ui.MouseEvent) ui.Effect {
			return s.input.Focus()
		},
	})

	// Divider
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
	)

	// Column widths: prefix(2) + id(flex) + source(18) + version(12) + suffix
	const colSource = 18
	const colVer = 12
	colID := innerW - colSource - colVer - 2 // 2 for prefix
	if colID < 20 {
		colID = 20
	}

	// Body — scale with terminal height but cap at 20 rows.
	// 7 = 3 fixed content lines + 4 box chrome (border 2 + padding 2).
	maxVisible := s.app.overlayHeight() - 7
	if maxVisible < 1 {
		maxVisible = 1
	}
	if maxVisible > 20 {
		maxVisible = 20
	}
	switch {
	case s.fetchingVersion:
		lines = append(lines,
			s.app.ctx.Spinner.View()+" "+
				styleAccent.Render("Fetching package info..."))

	case s.loading:
		lines = append(lines,
			s.app.ctx.Spinner.View()+" "+
				styleSubtle.Render("Searching..."))

	case s.err != nil:
		errorLines := text.Wrap("✗ "+s.err.Error(), innerW)
		if len(errorLines) > maxVisible {
			errorLines = errorLines[:maxVisible]
			errorLines[maxVisible-1] = truncateStyled(errorLines[maxVisible-1], max(0, innerW-3)) + "..."
		}
		for _, line := range errorLines {
			lines = append(lines, styleRed.Render(line))
		}

	case s.resultCount() == 0 && s.lastQuery != "":
		lines = append(lines,
			styleMuted.Render("No results found"))

	case s.resultCount() == 0 && s.ecoMode():
		lines = append(lines,
			styleMuted.Render("Type to search "+s.app.ecosystemName(s.eco)+"..."))

	case len(s.results) == 0 && !s.ecoMode():
		lines = append(lines,
			styleMuted.Render("Type to search NuGet..."))

	case s.ecoMode():
		lines, regions = s.renderEcoResults(lines, regions, innerW, colID, colSource, colVer, maxVisible)

	default:
		installedVer := make(map[string]SemVer)
		installedRange := make(map[string]VersionRange)
		if proj != nil {
			for ref := range proj.Packages {
				installedVer[strings.ToLower(ref.Name)] = ref.Version
				if r, ok := ref.RequestedRange(); ok {
					installedRange[strings.ToLower(ref.Name)] = r
				}
			}
		}

		start := 0
		if s.cursor >= maxVisible {
			start = s.cursor - maxVisible + 1
		}
		end := start + maxVisible
		if end > len(s.results) {
			end = len(s.results)
		}

		for i := start; i < end; i++ {
			r := s.results[i]
			selected := i == s.cursor

			prefix := "  "
			idStyle := styleText
			if selected {
				prefix = styleAccent.Render("▶ ")
				idStyle = styleAccentBold
			}

			pkgID := padRight(idStyle.Render(truncate(r.ID, colID-1)), colID)
			source := padRight(styleMuted.Render(truncate(r.Source, colSource-2)), colSource)

			icon := " "
			if iv, ok := installedVer[strings.ToLower(r.ID)]; ok {
				searchVer := ParseSemVer(r.Version)
				if !iv.IsValid() {
					// The resolved version of an open-ended request is unknown
					// here. A float resolves to its newest match, so it is
					// current when the latest release is inside the float.
					if requested, parsed := installedRange[strings.ToLower(r.ID)]; parsed && requested.IsFloating() {
						if requested.Satisfies(searchVer) && requested.Float.Satisfies(searchVer) {
							icon = styleGreen.Render("✓")
						} else if searchVer.IsNewerThan(requested.Float.Min) {
							icon = styleYellow.Render("↑")
						}
					}
				} else if searchVer.IsNewerThan(iv) {
					icon = styleYellow.Render("↑")
				} else if iv.IsNewerThan(searchVer) {
					icon = styleMuted.Render("↓")
				} else {
					icon = styleGreen.Render("✓")
				}
			}

			verText := truncate(r.Version, colVer-2)
			verPad := colVer - 2 - style.Width(verText)
			if verPad < 0 {
				verPad = 0
			}
			ver := icon + strings.Repeat(" ", verPad) + styleSubtle.Render(verText)

			line := prefix + pkgID + source + ver
			lines = append(lines, line)
			queryID := s.debounceID
			resultID, sourceID, version := r.ID, r.Source, r.Version
			regions = append(regions, mouseRegion{
				rect: mouseRect{x: overlayContentX, y: overlayContentY + len(lines) - 1, w: innerW, h: 1},
				click: func(ui.MouseEvent) ui.Effect {
					if s.debounceID != queryID {
						return nil
					}
					for index, current := range s.results {
						if strings.EqualFold(current.ID, resultID) && strings.EqualFold(current.Source, sourceID) && current.Version == version {
							s.cursor = index
							return s.HandleKey(ui.KeyPress(ui.Key{Code: ui.KeyEnter}))
						}
					}
					return nil
				},
			})
		}
	}

	box := styleOverlay.
		Width(w).
		Render(strings.Join(lines, "\n"))
	regions = append(regions, mouseRegion{
		rect:  mouseRect{x: 1, y: 1, w: w - 2, h: style.Height(box) - 2},
		wheel: verticalWheelHandler(s.HandleKey),
	})

	return s.centerOverlayInteractive(box, regions)
}
