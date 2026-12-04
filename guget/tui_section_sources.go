package main

import (
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// sourcesReadyMsg carries the registries of the projects outside NuGet.
type sourcesReadyMsg struct {
	requestID int
	eco       []ecoRegistry
}

// openSources shows the sources overlay. NuGet's sources are already
// resolved; other ecosystems' registries come from each adapter's
// Registries, which reads configuration files, so they are read in an
// effect while the overlay shows that they are loading.
func (m *App) openSources() ui.Effect {
	m.sources.requestID = m.nextRequestID()
	m.sources.eco, m.sources.loading = nil, false
	m.ctx.StatusLine = ""
	if len(m.eco.projects) == 0 {
		return nil
	}
	// The effect reads copies, so a reload replacing the projects meanwhile
	// does not race with it.
	projects := make([]*ecoProject, len(m.eco.projects))
	for i, p := range m.eco.projects {
		projects[i] = &ecoProject{adapter: p.adapter, project: p.project}
	}
	m.sources.loading = true
	requestID := m.sources.requestID
	return func() ui.Event {
		return sourcesReadyMsg{requestID: requestID, eco: ecoRegistries(projects)}
	}
}

func (s *sourcesOverlay) FooterKeys() []kv {
	return []kv{{"↑↓", "scroll"}, {"esc", "close"}}
}

func (s *sourcesOverlay) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		s.Resize(-4)
	case "]":
		s.Resize(4)
	case "esc", "s", "q":
		s.closeOverlay()
	default:
		var cmd ui.Effect
		s.vp, cmd = s.vp.Update(msg)
		return cmd
	}
	return nil
}

func (s *sourcesOverlay) Render() string {
	w := s.Width()
	innerW := w - 6 // border (2) + padding (2*2)

	// A workspace with projects outside NuGet lists every ecosystem's
	// sources, NuGet's first when it has .NET projects.
	mixed := len(s.app.eco.projects) > 0
	nuget := !mixed || len(s.app.ctx.ParsedProjects) > 0 || len(s.app.ctx.PropsProjects) > 0
	title := "NuGet Sources"
	if mixed {
		title = "Sources"
	}
	var lines []string
	lines = append(lines,
		overlayTitleLine(title, innerW),
	)
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
	)
	if mixed && nuget {
		lines = append(lines, styleAccentBold.Render("NuGet"), "")
	}

	if nuget && len(s.app.ctx.Sources) == 0 {
		lines = append(lines,
			styleMuted.Render("No sources detected"),
		)
	} else if nuget {
		for _, src := range s.app.ctx.Sources {
			nameStyle := styleTextBold
			nameW := innerW
			if src.Username != "" {
				nameW = max(1, innerW/2)
			}
			name := nameStyle.Render(truncate(src.Name, nameW))
			auth := ""
			if src.Username != "" {
				auth = "  " + styleSubtle.Render(truncate("[auth] "+src.Username, max(1, innerW-style.Width(name)-2)))
			}
			lines = append(lines, name+auth)
			displayURL := logging.RedactURL(src.URL)
			lines = append(lines,
				"  "+hyperlink(displayURL, styleSubtle.Render(truncate(displayURL, innerW-2))),
			)
			lines = append(lines, "")
		}
	}
	if mixed {
		lines = append(lines, s.ecoSourceLines(innerW)...)
	}

	s.vp.SetWidth(innerW)
	s.vp.SetHeight(max(1, min(len(lines)-2, s.app.overlayHeight()-6)))
	s.vp.SetContent(strings.Join(lines[2:], "\n"))
	box := styleOverlay.
		Width(w).
		Render(strings.Join(lines[:2], "\n") + "\n" + s.vp.View())

	return s.centerOverlayInteractive(box, []mouseRegion{
		overlayCloseRegion(w, s.HandleKey),
		{rect: mouseRect{x: 1, y: 1, w: w - 2, h: style.Height(box) - 2}, wheel: verticalWheelHandler(s.HandleKey)},
	})
}

// ecoSourceLines list the registries of the projects outside NuGet, one
// section per ecosystem. Credentials never show: only whether Guget found
// some.
func (s *sourcesOverlay) ecoSourceLines(innerW int) []string {
	if s.loading {
		return []string{s.app.ctx.Spinner.View() + " " + styleSubtle.Render("Loading other ecosystems' sources..."), ""}
	}
	var lines []string
	var section ecosystem.ID
	for _, r := range s.eco {
		if r.ecosystem != section {
			section = r.ecosystem
			lines = append(lines, styleAccentBold.Render(s.app.ecosystemName(section)), "")
		}
		var tags []string
		if r.Public {
			tags = append(tags, "public")
		}
		if r.Authenticated {
			tags = append(tags, "[auth]")
		}
		name := styleTextBold.Render(truncate(registryName(r.Registry), max(1, innerW/2)))
		if len(tags) > 0 {
			name += "  " + styleSubtle.Render(truncate(strings.Join(tags, " "), max(1, innerW-style.Width(name)-2)))
		}
		lines = append(lines, name)
		displayURL := logging.RedactURL(r.URL)
		lines = append(lines, "  "+hyperlink(displayURL, styleSubtle.Render(truncate(displayURL, innerW-2))))
		var about []string
		if r.Scope != "" {
			about = append(about, "for "+r.Scope)
		}
		if r.ConfiguredIn != "" {
			about = append(about, "from "+s.app.relativePath(r.ConfiguredIn))
		}
		if len(about) > 0 {
			lines = append(lines, "  "+styleMuted.Render(truncate(strings.Join(about, " · "), innerW-2)))
		}
		lines = append(lines, "")
	}
	if len(s.eco) == 0 {
		lines = append(lines, styleMuted.Render("No other ecosystem names a source"), "")
	}
	return lines
}
