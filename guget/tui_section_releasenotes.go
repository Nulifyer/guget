package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	viewport "github.com/nulifyer/guget/internal/ui/viewport"
)

const releaseListWidth = 22 // width of the left release/version list panel

func newReleaseNotesOverlay(m *App, title string) releaseNotesOverlay {
	parent := m.lifecycle
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	rn := releaseNotesOverlay{
		ctx: ctx, cancel: cancel,
		sectionBase: sectionBase{app: m, basePct: 100, minWidth: 60, maxMargin: 0, active: true, requestID: m.nextRequestID()},
		title:       title,
	}
	_, rightW := rn.panelWidths()
	_, overlayH := rn.overlaySize()
	vpH := max(1, overlayH-rn.headerLines())
	rn.vp = viewport.New(viewport.WithWidth(rightW), viewport.WithHeight(vpH))
	return rn
}

func (s *releaseNotesOverlay) closeOverlay() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.app != nil {
		s.sectionBase.closeOverlay()
	}
}

func (m *App) openReleaseNotes() ui.Effect {
	if m.packages.cursor >= len(m.packages.rows) {
		return nil
	}
	row := m.packages.rows[m.packages.cursor]
	if row.info == nil {
		return nil
	}

	// The NuSpec tab reads from the one source that answered for the
	// package, which source mapping allowed to hear its name. Until NuGet
	// rows load through nuget.Adapter, the TUI's own services stand in for
	// the adapter's VersionNotes.
	var answered []*NugetService
	for _, s := range m.ctx.NugetServices {
		if strings.EqualFold(s.SourceName(), row.source) {
			answered = append(answered, s)
			break
		}
	}
	req := releaseNotesRequest{
		name:         row.info.ID,
		repositories: []string{row.info.RepositoryURL},
		latest:       row.info.LatestVersion,
	}
	if req.repositories[0] == "" {
		req.repositories[0] = row.info.ProjectURL
	}
	for _, v := range row.info.Versions {
		req.versions = append(req.versions, v.SemVer.String())
	}
	if len(answered) > 0 {
		req.notes = nuget.FeedNotes(answered)
	}
	return m.showReleaseNotes(req)
}

// releaseNotesRequest is what the release-notes overlay shows for one
// package, whatever its ecosystem.
type releaseNotesRequest struct {
	// name is the package's name as its registry spells it.
	name string
	// repositories are where to look for GitHub releases, in order: the
	// first that names a GitHub repository is used.
	repositories []string
	// versions are the published versions, newest first, for the
	// registry's own notes.
	versions []string
	// latest is the version whose notes are read to discover a GitHub
	// repository when the registry has no version list.
	latest string
	// notes reads the registry's own notes; nil when the ecosystem's
	// registries publish none, and the overlay then shows GitHub releases
	// alone.
	notes   ecosystem.NotesSource
	project ecosystem.Project
}

// showReleaseNotes opens the release-notes overlay: GitHub releases of the
// package's repository, and the registry's own notes when its adapter is a
// NotesSource. When no repository is a GitHub one, the newest version's
// notes are read for the repository they name. Every fetch runs in an
// effect, ended when the overlay closes.
func (m *App) showReleaseNotes(req releaseNotesRequest) ui.Effect {
	m.ctx.StatusLine = ""
	m.releaseNotes.closeOverlay()
	rn := newReleaseNotesOverlay(m, req.name+" — Release Notes")
	rn.notes, rn.notesProject, rn.nsPkgID = req.notes, req.project, req.name

	var owner, repo string
	for _, candidate := range req.repositories {
		if owner, repo = parseGitHubRepo(candidate); owner != "" && repo != "" {
			break
		}
	}

	var cmds []ui.Effect
	if owner != "" && repo != "" {
		rn.ghOwner = owner
		rn.ghRepo = repo
		rn.ghLoading = true
		cmds = append(cmds, fetchGitHubReleasesCmd(rn.ctx, owner, repo, rn.requestID))
	}

	notes, project, pkgID, requestID, ctx := rn.notes, rn.notesProject, rn.nsPkgID, rn.requestID, rn.ctx
	switch {
	case notes != nil && len(req.versions) > 0:
		// Start with the newest version's notes.
		rn.nsVersions = req.versions
		rn.nsLoading = true
		latestVer := req.versions[0]
		if owner == "" {
			// No GitHub repository in the metadata: one read of the
			// newest version gives its notes and the repository it names.
			rn.ghLoading = true
			cmds = append(cmds, func() ui.Event {
				found, err := notes.VersionNotes(ctx, project, pkgID, latestVer)
				msg := releaseListReadyMsg{requestID: requestID, nuspecNotes: found.Text, nuspecErr: err, nuspecVer: latestVer}
				if nuspecOwner, nuspecRepoName := parseGitHubRepo(found.Repository); nuspecOwner != "" && nuspecRepoName != "" {
					logging.Trace("openReleaseNotes: %s → nuspec has GitHub repo %s/%s", pkgID, nuspecOwner, nuspecRepoName)
					msg.releases, msg.err = FetchGitHubReleasesContext(ctx, nuspecOwner, nuspecRepoName, 20)
					msg.owner, msg.repo = nuspecOwner, nuspecRepoName
					return msg
				}
				msg.err = fmt.Errorf("no repository found")
				return msg
			})
		} else {
			cmds = append(cmds, fetchVersionNotesCmd(ctx, notes, project, pkgID, latestVer, requestID))
		}
	case notes != nil && owner == "":
		// No versions, but the registry's notes may still name a GitHub
		// repository.
		rn.ghLoading = true
		version := req.latest
		cmds = append(cmds, func() ui.Event {
			found, _ := notes.VersionNotes(ctx, project, pkgID, version)
			if nuspecOwner, nuspecRepoName := parseGitHubRepo(found.Repository); nuspecOwner != "" && nuspecRepoName != "" {
				logging.Trace("openReleaseNotes: %s → nuspec has GitHub repo %s/%s", pkgID, nuspecOwner, nuspecRepoName)
				releases, err := FetchGitHubReleasesContext(ctx, nuspecOwner, nuspecRepoName, 20)
				return releaseListReadyMsg{requestID: requestID, releases: releases, err: err, owner: nuspecOwner, repo: nuspecRepoName}
			}
			return releaseListReadyMsg{requestID: requestID, err: fmt.Errorf("no repository found")}
		})
	}

	if len(cmds) == 0 {
		rn.ghErr = fmt.Errorf("no release notes available")
		rn.nsErr = fmt.Errorf("no release notes available")
	}

	// Default to the GitHub tab if it is being fetched, otherwise the
	// registry's notes.
	if rn.ghLoading || rn.notes == nil {
		rn.activeTab = tabReleases
	} else {
		rn.activeTab = tabNuSpec
	}

	m.releaseNotes = rn
	return ui.Batch(cmds...)
}

func fetchGitHubReleasesCmd(ctx context.Context, owner, repo string, requestID int) ui.Effect {
	return func() ui.Event {
		releases, err := FetchGitHubReleasesContext(ctx, owner, repo, 20)
		return releaseListReadyMsg{requestID: requestID, releases: releases, err: err}
	}
}

// fetchVersionNotesCmd reads the registry's notes of one version.
func fetchVersionNotesCmd(ctx context.Context, notes ecosystem.NotesSource, project ecosystem.Project, pkgID, version string, requestID int) ui.Effect {
	return func() ui.Event {
		found, err := notes.VersionNotes(ctx, project, pkgID, version)
		return nuspecVersionNotesReadyMsg{requestID: requestID, version: version, notes: found.Text, err: err}
	}
}

// versionNotesReady records the registry's notes of version, or why they
// could not be read; a failure is not cached, so selecting the version
// again retries it. It reports whether version is the one selected.
func (s *releaseNotesOverlay) versionNotesReady(version, notes string, err error) bool {
	if err == nil {
		if notes != "" {
			s.nsAvailable = true
		}
		if s.nsNotesCache == nil {
			s.nsNotesCache = make(map[string]string)
		}
		s.nsNotesCache[version] = notes
	}
	if version != s.selectedNuSpecVersion() {
		return false
	}
	s.nsLoading = false
	s.nsNotes, s.nsNotesErr = notes, err
	return true
}

func (s *releaseNotesOverlay) fetchReleaseNotesCmd(rel GitHubRelease) ui.Effect {
	requestID := s.requestID
	return func() ui.Event {
		return releaseNotesReadyMsg{requestID: requestID, tag: rel.TagName, body: rel.Body, htmlURL: rel.HTMLURL}
	}
}

func (s *releaseNotesOverlay) selectedGitHubTag() string {
	if s.ghCursor < 0 || s.ghCursor >= len(s.ghReleases) {
		return ""
	}
	return s.ghReleases[s.ghCursor].TagName
}

func (s *releaseNotesOverlay) selectedNuSpecVersion() string {
	if s.nsCursor < 0 || s.nsCursor >= len(s.nsVersions) {
		return ""
	}
	return s.nsVersions[s.nsCursor]
}

func (s *releaseNotesOverlay) FooterKeys() []kv {
	return []kv{
		{"1/2", "tab"},
		{"tab", "focus"},
		{"↑↓", "nav/scroll"},
		{"esc", "close"},
	}
}

func (s *releaseNotesOverlay) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
		s.resizeViewport()
		return nil
	case "]":
		s.Resize(4)
		s.resizeViewport()
		return nil
	case "esc", "q":
		s.closeOverlay()
		return nil
	case "1":
		if s.ghAvailable || s.ghLoading || len(s.ghReleases) > 0 {
			s.activeTab = tabReleases
			s.updateViewportContent()
		}
		return nil
	case "2":
		if s.notes != nil && (s.nsAvailable || s.nsLoading || len(s.nsVersions) > 0) {
			s.activeTab = tabNuSpec
			s.updateViewportContent()
		}
		return nil
	case "tab", "shift+tab":
		s.focusRight = !s.focusRight
		return nil
	case "up", "k":
		if s.focusRight {
			var cmd ui.Effect
			s.vp, cmd = s.vp.Update(msg)
			return cmd
		}
		return s.moveCursor(-1)
	case "down", "j":
		if s.focusRight {
			var cmd ui.Effect
			s.vp, cmd = s.vp.Update(msg)
			return cmd
		}
		return s.moveCursor(1)
	default:
		var cmd ui.Effect
		s.vp, cmd = s.vp.Update(msg)
		return cmd
	}
}

func (s *releaseNotesOverlay) moveCursor(delta int) ui.Effect {
	switch s.activeTab {
	case tabReleases:
		return s.selectCursor(s.ghCursor + delta)
	case tabNuSpec:
		return s.selectCursor(s.nsCursor + delta)
	}
	return nil
}

func (s *releaseNotesOverlay) selectCursor(index int) ui.Effect {
	s.focusRight = false
	switch s.activeTab {
	case tabReleases:
		if index < 0 || index >= len(s.ghReleases) || index == s.ghCursor {
			return nil
		}
		s.ghCursor = index
		s.ghLoading = true
		s.ghNotes = ""
		return s.fetchReleaseNotesCmd(s.ghReleases[index])
	case tabNuSpec:
		if index < 0 || index >= len(s.nsVersions) || index == s.nsCursor {
			return nil
		}
		s.nsCursor = index
		ver := s.nsVersions[index]
		if cached, ok := s.nsNotesCache[ver]; ok {
			s.nsLoading = false
			s.nsNotes, s.nsNotesErr = cached, nil
			s.updateViewportContent()
			return nil
		}
		s.nsLoading = true
		s.nsNotes, s.nsNotesErr = "", nil
		if s.notes != nil {
			return fetchVersionNotesCmd(s.ctx, s.notes, s.notesProject, s.nsPkgID, ver, s.requestID)
		}
	}
	return nil
}

func (s *releaseNotesOverlay) isLoading() bool {
	switch s.activeTab {
	case tabReleases:
		return s.ghLoading
	case tabNuSpec:
		return s.nsLoading
	}
	return false
}

func (s *releaseNotesOverlay) compact() bool { return s.app.overlayHeight() < 12 }
func (s *releaseNotesOverlay) headerLines() int {
	if s.compact() {
		return 3
	}
	return 5
}
func (s *releaseNotesOverlay) contentY() int {
	if s.compact() {
		return 1
	}
	return overlayContentY
}
func (s *releaseNotesOverlay) boxStyle() style.Style {
	if s.compact() {
		return styleOverlay.Padding(0, 2)
	}
	return styleOverlay
}

func (s *releaseNotesOverlay) overlaySize() (w, h int) {
	w = s.Width()
	h = s.app.overlayHeight() - s.boxStyle().GetVerticalFrameSize()
	return
}

func (s *releaseNotesOverlay) panelWidths() (listW, rightW int) {
	overlayW, _ := s.overlaySize()
	innerW := overlayW - 6 // subtract styleOverlay border(2) + padding(4)
	listW = releaseListWidth
	if listW > innerW/3 {
		listW = innerW / 3
	}
	rightW = innerW - listW - 3 // 3 = column border(1) + right column padding(2)
	if rightW < 20 {
		rightW = 20
	}
	return
}

func (s *releaseNotesOverlay) layoutViewport() {
	_, rightW := s.panelWidths()
	_, overlayH := s.overlaySize()
	vpH := max(1, overlayH-s.headerLines())
	s.vp.SetWidth(rightW)
	s.vp.SetHeight(vpH)
}

func (s *releaseNotesOverlay) resizeViewport() {
	s.layoutViewport()
	if !s.isLoading() {
		s.updateViewportContent()
	}
}

func (s *releaseNotesOverlay) updateViewportContent() {
	s.vp.SetContent(s.buildContent())
}

func (s *releaseNotesOverlay) buildContent() string {
	switch s.activeTab {
	case tabReleases:
		return s.buildGitHubContent()
	case tabNuSpec:
		return s.buildNuSpecContent()
	}
	return ""
}

func (s *releaseNotesOverlay) buildGitHubContent() string {
	if s.ghErr != nil && len(s.ghReleases) == 0 {
		return " " + styleRed.Render("Error: "+s.ghErr.Error())
	}
	if len(s.ghReleases) == 0 {
		return " " + styleMuted.Render("(no releases found)")
	}

	var sb strings.Builder
	rel := s.ghReleases[s.ghCursor]

	if s.vp.Height() > 4 {
		title := rel.TagName
		if rel.Name != "" && rel.Name != rel.TagName {
			title = rel.Name + " (" + rel.TagName + ")"
		}
		sb.WriteString(styleAccentBold.Render(title))

		if rel.PublishedAt != "" {
			if t, err := time.Parse(time.RFC3339, rel.PublishedAt); err == nil {
				sb.WriteString("  " + styleMuted.Render(t.Format("2006-01-02")))
			}
		}

		if s.ghNotesURL != "" {
			sb.WriteString("  " + hyperlink(s.ghNotesURL, styleSubtle.Render("view on GitHub")))
		}

		sb.WriteString("\n")
		sb.WriteString(styleBorder.Render(strings.Repeat("─", s.vp.Width())) + "\n")

	}

	body := s.ghNotes
	if body == "" {
		body = styleMuted.Render("(no release notes)")
	}
	if s.vp.Width() > 0 {
		body = style.NewStyle().Width(s.vp.Width()).Render(body)
	}
	sb.WriteString(body)
	return sb.String()
}

func (s *releaseNotesOverlay) buildNuSpecContent() string {
	if s.nsErr != nil && len(s.nsVersions) == 0 {
		return styleRed.Render("Error: " + s.nsErr.Error())
	}
	if len(s.nsVersions) == 0 {
		return styleMuted.Render("(no versions found)")
	}

	var sb strings.Builder
	if s.vp.Height() > 4 {
		ver := s.nsVersions[s.nsCursor]
		sb.WriteString(styleAccentBold.Render(ver))
		sb.WriteString("\n")
		sb.WriteString(styleBorder.Render(strings.Repeat("─", s.vp.Width())) + "\n")

	}

	body := s.nsNotes
	if s.nsNotesErr != nil {
		body = styleRed.Render("Error: " + logging.RedactCredentials(s.nsNotesErr.Error()))
	} else if body == "" {
		body = styleMuted.Render("(no release notes for this version)")
	}
	if s.vp.Width() > 0 {
		body = style.NewStyle().Width(s.vp.Width()).Render(body)
	}
	sb.WriteString(body)
	return sb.String()
}

func (s *releaseNotesOverlay) tabLabel(tab releaseNotesTab) string {
	switch tab {
	case tabReleases:
		label := "Releases"
		if s.ghLoading && len(s.ghReleases) == 0 {
			return label + " " + s.app.ctx.Spinner.View()
		}
		if s.ghErr != nil && !s.ghAvailable {
			return label + " ✗"
		}
		return label
	case tabNuSpec:
		label := "Notes"
		if s.notes != nil {
			label = s.notes.NotesLabel()
		}
		if s.nsLoading && len(s.nsVersions) == 0 {
			return label + " " + s.app.ctx.Spinner.View()
		}
		if s.nsErr != nil && !s.nsAvailable {
			return label + " ✗"
		}
		return label
	}
	return ""
}

func (s *releaseNotesOverlay) Render() string {
	s.layoutViewport()
	overlayW, overlayH := s.overlaySize()
	innerW := overlayW - 6
	listW, rightW := s.panelWidths()
	focusLeft := !s.focusRight
	div := styleBorder.Render("│")

	// bodyH = overlayH minus title(1) + tabBar(1) + divider(1) + colHeaders(1) + colDivider(1)
	headerH := s.headerLines()
	bodyH := overlayH - headerH
	if bodyH < 1 {
		bodyH = 1
	}

	// ── Title ──
	title := overlayTitleLine(s.title, innerW)

	// ── Tab bar ──
	ghLabel := s.tabLabel(tabReleases)
	nsLabel := s.tabLabel(tabNuSpec)
	if s.activeTab == tabReleases {
		ghLabel = styleMuted.Render("[1] ") + styleAccentBold.Render(ghLabel)
		nsLabel = styleMuted.Render("[2] " + nsLabel)
	} else {
		ghLabel = styleMuted.Render("[1] " + ghLabel)
		nsLabel = styleMuted.Render("[2] ") + styleAccentBold.Render(nsLabel)
	}
	tabBar := ghLabel + styleBorder.Render(" │ ") + nsLabel
	if s.notes == nil {
		// GitHub releases are the only notes this package has.
		tabBar = ghLabel
	}
	close := overlayCloseRegion(overlayW, s.HandleKey)
	close.rect.y = s.contentY()
	regions := []mouseRegion{close}
	ghWidth := style.Width(ghLabel)
	nsWidth := style.Width(nsLabel)
	regions = append(regions,
		mouseRegion{
			rect: mouseRect{x: overlayContentX, y: s.contentY() + 1, w: ghWidth, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				return s.HandleKey(ui.KeyPress(ui.Key{Code: '1'}))
			},
		},
		mouseRegion{
			rect: mouseRect{x: overlayContentX + ghWidth + 3, y: s.contentY() + 1, w: nsWidth, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				return s.HandleKey(ui.KeyPress(ui.Key{Code: '2'}))
			},
		},
	)

	titleDivider := styleBorder.Render(strings.Repeat("─", innerW))

	// ── Column headers ──
	var leftHdr, rightHdr string
	if s.activeTab == tabReleases {
		leftHdr = "Releases"
	} else {
		leftHdr = "Versions"
	}
	rightHdr = " Notes"
	if focusLeft {
		leftHdr = styleAccentBold.Render(leftHdr)
		rightHdr = style.NewStyle().Foreground(colorSubtle).Bold(true).Render(rightHdr)
	} else {
		leftHdr = style.NewStyle().Foreground(colorSubtle).Bold(true).Render(leftHdr)
		rightHdr = styleAccentBold.Render(rightHdr)
	}
	headerLine := padRight(leftHdr, listW) + div + padRight(rightHdr, rightW+2)
	headerDivider := styleBorder.Render(strings.Repeat("─", listW) + "┼" + strings.Repeat("─", rightW+2))
	if !s.compact() {
		regions = append(regions,
			mouseRegion{
				rect: mouseRect{x: overlayContentX, y: s.contentY() + 3, w: listW, h: 1},
				click: func(ui.MouseEvent) ui.Effect {
					s.focusRight = false
					return nil
				},
			},
			mouseRegion{
				rect: mouseRect{x: overlayContentX + listW + 1, y: s.contentY() + 3, w: rightW + 2, h: 1},
				click: func(ui.MouseEvent) ui.Effect {
					s.focusRight = true
					return nil
				},
			},
		)
	}

	// ── Left panel ──
	maxTagW := listW - 3 // prefix "▶ " (2) + left margin (1)
	if maxTagW < 5 {
		maxTagW = 5
	}
	var allLeft []string
	loading := s.isLoading()

	switch s.activeTab {
	case tabReleases:
		if s.ghLoading && len(s.ghReleases) == 0 {
			allLeft = append(allLeft, s.app.ctx.Spinner.View()+" "+styleSubtle.Render("Loading..."))
		}
		for i, rel := range s.ghReleases {
			tag := truncate(rel.TagName, maxTagW)
			if i == s.ghCursor {
				allLeft = append(allLeft, styleAccent.Render("▶ "+tag))
			} else {
				allLeft = append(allLeft, styleSubtle.Render("  "+tag))
			}
		}
	case tabNuSpec:
		if s.nsLoading && len(s.nsVersions) == 0 {
			allLeft = append(allLeft, s.app.ctx.Spinner.View()+" "+styleSubtle.Render("Loading..."))
		}
		for i, ver := range s.nsVersions {
			tag := truncate(ver, maxTagW)
			if i == s.nsCursor {
				allLeft = append(allLeft, styleAccent.Render("▶ "+tag))
			} else {
				allLeft = append(allLeft, styleSubtle.Render("  "+tag))
			}
		}
	}

	// Scroll window: keep cursor visible
	cursor := 0
	if s.activeTab == tabReleases {
		cursor = s.ghCursor
	} else {
		cursor = s.nsCursor
	}
	scrollStart := 0
	if cursor >= bodyH {
		scrollStart = cursor - bodyH + 1
	}
	var leftLines []string
	for i := scrollStart; i < len(allLeft) && i < scrollStart+bodyH; i++ {
		leftLines = append(leftLines, padRight(allLeft[i], listW))
		index := i
		regions = append(regions, mouseRegion{
			rect: mouseRect{x: overlayContentX, y: s.contentY() + s.headerLines() + i - scrollStart, w: listW, h: 1},
			click: func(ui.MouseEvent) ui.Effect {
				return s.selectCursor(index)
			},
		})
	}
	for len(leftLines) < bodyH {
		leftLines = append(leftLines, strings.Repeat(" ", listW))
	}

	// ── Right panel ──
	var rightLines []string
	if loading {
		line := " " + s.app.ctx.Spinner.View() + " " + styleSubtle.Render("Loading...")
		rightLines = append(rightLines, padRight(line, rightW))
		for len(rightLines) < bodyH {
			rightLines = append(rightLines, strings.Repeat(" ", rightW))
		}
	} else {
		vpView := s.vp.View()
		rightLines = strings.Split(vpView, "\n")
	}

	// ── Join left + divider + right line by line ──
	var bodyLines []string
	for i := 0; i < bodyH; i++ {
		left := ""
		if i < len(leftLines) {
			left = leftLines[i]
		}
		right := ""
		if i < len(rightLines) {
			right = " " + rightLines[i]
		}
		bodyLines = append(bodyLines, left+div+right)
	}

	parts := []string{title, tabBar, titleDivider}
	if !s.compact() {
		parts = append(parts, headerLine, headerDivider)
	}
	parts = append(parts, strings.Join(bodyLines, "\n"))
	content := style.JoinVertical(style.Left, parts...)
	box := s.boxStyle().Width(overlayW).Render(content)
	bodyY := s.contentY() + s.headerLines()
	regions = append(regions,
		mouseRegion{
			rect: mouseRect{x: overlayContentX, y: bodyY, w: listW, h: bodyH},
			wheel: func(event ui.MouseEvent) ui.Effect {
				switch event.Mouse().Button {
				case ui.MouseWheelUp:
					return s.moveCursor(-1)
				case ui.MouseWheelDown:
					return s.moveCursor(1)
				default:
					return nil
				}
			},
		},
		mouseRegion{
			rect: mouseRect{x: overlayContentX + listW + 1, y: bodyY, w: rightW + 2, h: bodyH},
			click: func(ui.MouseEvent) ui.Effect {
				s.focusRight = true
				return nil
			},
			wheel: func(event ui.MouseEvent) ui.Effect {
				s.focusRight = true
				var cmd ui.Effect
				s.vp, cmd = s.vp.Update(event)
				return cmd
			},
		},
	)

	return s.centerOverlayInteractive(box, regions)
}
