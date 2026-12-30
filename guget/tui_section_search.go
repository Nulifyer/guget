package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/feed"
	"github.com/nulifyer/guget/internal/logging"
	"github.com/nulifyer/guget/internal/model"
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
	m.eco.placesRequest = 0 // an add still looking for its places ends
	m.search.input.Reset()
	m.search.active = true
	m.ctx.StatusLine = ""
	return m.search.input.Focus()
}

// reopenSearch goes back to the search that an add came from, with what it
// found. Sources that had not answered when it closed are asked again.
func (m *App) reopenSearch() ui.Effect {
	s := &m.search
	s.active, s.fetchingVersion = true, false
	if len(s.pending) > 0 {
		return ui.Batch(s.input.Focus(), s.researchQuery())
	}
	return s.input.Focus()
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
	if len(s.ecoProjects) == 0 {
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
	s.ecoResults, s.cursor, s.err, s.pending, s.notes = nil, 0, nil, nil, nil
	if s.lastQuery == "" {
		s.loading = false
		s.debounceID++
		return nil
	}
	s.loading = true
	return s.debounceCmd(s.lastQuery)
}

// searchesPrereleases reports whether ctrl+t applies: the ecosystem
// searched leaves prereleases out unless asked (ecosystem.PrereleaseSearcher).
func (s *packageSearch) searchesPrereleases() bool {
	if len(s.ecoProjects) == 0 {
		return false
	}
	_, ok := s.ecoProjects[0].adapter.(ecosystem.PrereleaseSearcher)
	return ok
}

// searchEcosystems are the ecosystems / can search, and the one it starts
// with. A selected project searches its own ecosystem; All Projects offers
// each, starting with the ecosystem filter's or the first.
func (m *App) searchEcosystems() (choices []ecosystem.ID, first ecosystem.ID) {
	if eco := m.selectedEco(); eco != nil {
		return []ecosystem.ID{eco.project.Ecosystem}, eco.project.Ecosystem
	}
	present := m.presentEcosystems()
	if len(present) == 0 {
		return nil, ""
	}
	first = present[0]
	if m.eco.filter != "" && slices.Contains(present, m.eco.filter) {
		first = m.eco.filter
	}
	return present, first
}

// searchProjects are the projects whose registries a search of id asks:
// the selected project, or every project of id.
func (m *App) searchProjects(id ecosystem.ID) []*ecoProject {
	if id == "" {
		return nil
	}
	if eco := m.selectedEco(); eco != nil {
		return []*ecoProject{eco}
	}
	var out []*ecoProject
	for _, p := range m.eco.projects {
		if p.project.Ecosystem == id && !p.project.Imported {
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

func (s *packageSearch) resultCount() int { return len(s.ecoResults) }

// chooseEcoResult adds the result under the cursor: its projects or its
// versions next (chooseAddTargets). When
// the selected project has the package, it can only go to another section, so
// the project's places come first. AddPlaces may read the manifest, so it runs
// in an effect.
func (s *packageSearch) chooseEcoResult() ui.Effect {
	selected := s.ecoResults[s.cursor]
	s.fetchingVersion = true
	s.err = nil
	s.app.eco.placesRequest = 0
	if eco := s.app.selectedEco(); eco != nil && declares(eco, selected.Name) {
		pm, err := packageManagerOf(eco.adapter)
		if err != nil {
			return s.alreadyInProject(selected.Name)
		}
		s.app.eco.placesRequest = s.app.nextRequestID()
		msg := ecoPlacesMsg{requestID: s.app.eco.placesRequest, declared: &selected}
		return func() ui.Event {
			msg.places = pm.AddPlaces(eco.project)
			return msg
		}
	}
	return s.versionsOf(selected)
}

// alreadyInProject closes the search: the project has name, and no other
// place for it.
func (s *packageSearch) alreadyInProject(name string) ui.Effect {
	s.fetchingVersion = false
	s.closeOverlay()
	s.input.Blur()
	return s.app.errorStatus("▲ " + name + " is in project")
}

// versionsOf goes on to the projects and versions of a chosen result.
func (s *packageSearch) versionsOf(selected ecoSearchResult) ui.Effect {
	s.app.eco.addFrom = s.chosenSource()
	s.app.eco.addSource, s.app.eco.addSourceName = selected.Source, selected.SourceName
	return s.app.chooseAddTargets(selected.Name, selected.Source, selected.project.project.Ecosystem)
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
		if !s.searchesPrereleases() || s.fetchingVersion {
			return nil
		}
		s.prerelease = !s.prerelease
		return s.researchQuery()

	case "enter":
		if s.loading || s.fetchingVersion || s.cursor < 0 || s.cursor >= s.resultCount() {
			return nil
		}
		return s.chooseEcoResult()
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
		s.ecoResults, s.pending, s.notes = nil, nil, nil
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
		s.ecoResults, s.pending, s.notes = nil, nil, nil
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

// searchNotes say where the versions a finished search of projects for query
// found come from, when that is not the registry they install from (Go's
// search reads pkg.go.dev), each once.
func searchNotes(projects []*ecoProject, query string) []string {
	var notes []string
	for _, p := range projects {
		if noter, ok := p.adapter.(interface {
			SearchNote(query string) string
		}); ok {
			if note := noter.SearchNote(query); note != "" && !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
	}
	return notes
}

// doSearchCmd searches the registries of the search's projects. Each
// source's results show as it answers (ecoSearchStream), so a slow private
// feed does not hold back nuget.org's.
func (s *packageSearch) doSearchCmd(query string) ui.Effect {
	projects, name, source, prerelease := s.ecoProjects, s.app.ecosystemName(s.eco), s.chosenSource(), s.prerelease && s.searchesPrereleases()
	requestID, id := s.requestID, s.debounceID
	ctx, cancel := context.WithCancel(s.app.ecoContext())
	s.cancel = cancel
	return func() ui.Event {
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
			cancel()
			return searchResultsMsg{requestID: requestID, id: id, query: query, err: fmt.Errorf("no %s project to search from", name)}
		}
		reports := make(chan ecoSearchProgress)
		go func() {
			defer close(reports)
			defer cancel()
			ecoSearchStream(ctx, projects, source, query, 50, prerelease, func(p ecoSearchProgress) {
				p.notes = searchNotes(projects, query)
				select {
				case reports <- p:
				case <-ctx.Done():
				}
			})
		}()
		return searchReportCmd(ctx, reports, name, searchResultsMsg{requestID: requestID, id: id, query: query})()
	}
}

// searchReportCmd waits for a streamed search's next report and turns it
// into the search's results: msg stamped with what was found so far. It
// returns nothing once the search ended without a last report, as a
// canceled one does.
func searchReportCmd(ctx context.Context, reports <-chan ecoSearchProgress, name string, msg searchResultsMsg) ui.Effect {
	return func() ui.Event {
		p, ok := <-reports
		if !ok {
			return nil
		}
		msg.ecoResults, msg.pending, msg.notes = p.results, p.pending, p.notes
		if !p.done {
			msg.next = searchReportCmd(ctx, reports, name, msg)
			return msg
		}
		var failed []string
		if ctx.Err() == nil {
			// A canceled search's sources fail for that alone.
			for _, err := range p.failures {
				source, problem := searchFailure(err)
				if source != "" && !slices.Contains(failed, source) {
					failed = append(failed, source)
				}
				logging.Warn("%s search: %s", name, problem)
			}
		}
		switch {
		case len(p.results) == 0 && len(p.failures) > 0:
			msg.err = fmt.Errorf("%s", logging.RedactCredentials(p.failures[0].Error()))
			msg.ecoResults = nil
		case len(failed) > 0:
			// The others' results stand; a row says which sources failed.
			msg.err = &searchSourcesFailed{sources: failed}
		}
		return msg
	}
}

// searchSourcesFailed reports sources that failed in a search other
// sources answered: the results show, with a row naming the failed ones.
type searchSourcesFailed struct{ sources []string }

func (e *searchSourcesFailed) Error() string { return strings.Join(e.sources, ", ") + " failed" }

// partialSearch is the failure of a search whose results still show.
func partialSearch(err error) (*searchSourcesFailed, bool) {
	failed, ok := err.(*searchSourcesFailed)
	return failed, ok
}

func isPartialSearch(err error) bool {
	_, ok := partialSearch(err)
	return ok
}

// searchFailure names the source a search failure came from, by its
// configured key or its host, and words the failure for the log: "company
// did not answer". source is "" when the failure does not say.
func searchFailure(err error) (source, problem string) {
	var named *feed.SourceError
	var registry *fetch.Error
	inner := err
	switch {
	case errors.As(err, &named):
		source, inner = named.Source, named.Err
	case errors.As(err, &registry):
		source, inner = registry.Host, registry
	default:
		return "", logging.RedactCredentials(err.Error())
	}
	raw := logging.RedactCredentials(inner.Error())
	if worded := sourceProblem(source, raw); worded != raw {
		return source, worded
	}
	return source, source + " failed: " + raw
}

// showResults shows a report of the current search. The result under the
// cursor stays under it as more sources answer. When its source turned out
// not to have it, the cursor goes to the next result left, or the last.
func (s *packageSearch) showResults(msg searchResultsMsg) {
	s.err, s.pending, s.notes = msg.err, msg.pending, msg.notes
	_, partial := partialSearch(msg.err)
	s.loading = msg.err == nil && len(msg.ecoResults) == 0 && len(msg.pending) > 0
	if msg.err != nil && !partial {
		s.cursor = 0
		return
	}
	cursor := 0
	if s.cursor >= 0 && s.cursor < len(s.ecoResults) {
		at := func(old ecoSearchResult) int {
			return slices.IndexFunc(msg.ecoResults, func(r ecoSearchResult) bool { return sameResult(r, old) })
		}
		cursor = -1
		for i := s.cursor; i < len(s.ecoResults) && cursor < 0; i++ {
			cursor = at(s.ecoResults[i])
		}
		for i := s.cursor - 1; i >= 0 && cursor < 0; i-- {
			cursor = at(s.ecoResults[i])
		}
		cursor = max(cursor, 0)
	}
	s.ecoResults, s.cursor = msg.ecoResults, cursor
}

// sameResult reports whether two results are one package on one source,
// found for one project.
func sameResult(a, b ecoSearchResult) bool {
	return a.project == b.project && a.Name == b.Name && a.Source == b.Source
}

// renderEcoResults draws an ecosystem search's results as the NuGet ones
// are drawn: name, source, and the latest version, marked against the
// selected project's declaration. A spinner stands for the version of a
// result its source has yet to confirm.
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
			prefix, idStyle = styleAccent.Render(glyph("▶")+" "), styleAccentBold
		}
		source := ""
		if r.Source != "" {
			source = model.SourceLabel(r.project.adapter, ecosystem.Dependency{Source: r.Source, SourceName: r.SourceName})
		}
		icon := " "
		if current, ok := installed[strings.ToLower(r.Name)]; ok && v != nil && !r.Unconfirmed {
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
		verText := styleSubtle.Render(truncate(r.Latest, colVer-2))
		switch {
		case r.Unconfirmed:
			verText = s.app.ctx.Spinner.View()
		case r.Latest == "":
			verText = styleMuted.Render("-")
		}
		ver := icon + strings.Repeat(" ", max(0, colVer-2-style.Width(verText))) + verText
		line := prefix + padRight(idStyle.Render(truncate(r.Name, colID-1)), colID) + padRight(styleMuted.Render(truncate(source, colSource-2)), colSource) + ver
		lines = append(lines, line)
		// A click handled after the results changed chooses the result
		// that was drawn here, wherever it is now, or nothing when it is
		// gone; never whatever moved into its row.
		queryID, clicked := s.debounceID, r
		regions = append(regions, mouseRegion{
			rect: mouseRect{x: overlayContentX, y: overlayContentY + len(lines) - 1, w: innerW, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				if s.debounceID != queryID {
					return nil
				}
				index := slices.IndexFunc(s.ecoResults, func(e ecoSearchResult) bool {
					return sameResult(e, clicked) && (clicked.Unconfirmed || e.Latest == clicked.Latest)
				})
				if index < 0 {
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
	title := "Add Package"
	if eco := s.app.selectedEco(); eco != nil {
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
	if s.prerelease && s.searchesPrereleases() {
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
	// The notes on what the search found follow it.
	var notes []string
	if !s.fetchingVersion && !s.loading && (s.err == nil || isPartialSearch(s.err)) {
		notes = s.notes
		maxVisible = max(1, maxVisible-len(notes))
	}
	switch {
	case s.fetchingVersion:
		lines = append(lines,
			s.app.ctx.Spinner.View()+" "+
				styleAccent.Render("Fetching package info..."))

	case s.loading:
		searching := "Searching..."
		if len(s.pending) > 0 {
			searching = "Searching " + strings.Join(s.pending, ", ") + "..."
		}
		lines = append(lines,
			s.app.ctx.Spinner.View()+" "+
				styleSubtle.Render(truncate(searching, max(1, innerW-2))))

	case s.err != nil && !isPartialSearch(s.err):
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

	case s.resultCount() == 0:
		lines = append(lines,
			styleMuted.Render("Type to search "+s.app.ecosystemName(s.eco)+"..."))

	case len(s.pending) > 0:
		// The sources still searching get the last row; their results
		// join the list as they answer.
		lines, regions = s.renderEcoResults(lines, regions, innerW, colID, colSource, colVer, max(1, maxVisible-1))
		lines = append(lines, s.app.ctx.Spinner.View()+" "+
			styleSubtle.Render(truncate("Still searching "+strings.Join(s.pending, ", ")+"...", max(1, innerW-2))))

	case isPartialSearch(s.err):
		// The sources that failed get the last row.
		lines, regions = s.renderEcoResults(lines, regions, innerW, colID, colSource, colVer, max(1, maxVisible-1))
		lines = append(lines, styleRed.Render(truncate("✗ "+s.err.Error(), max(1, innerW-2))))

	default:
		lines, regions = s.renderEcoResults(lines, regions, innerW, colID, colSource, colVer, maxVisible)

	}
	for _, note := range notes {
		lines = append(lines, styleSubtle.Render(truncate(note, innerW)))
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
