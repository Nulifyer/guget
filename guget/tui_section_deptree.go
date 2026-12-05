package main

import (
	"context"
	"strings"

	"github.com/nulifyer/guget/internal/toolrun"
	ui "github.com/nulifyer/guget/internal/ui"
	style "github.com/nulifyer/guget/internal/ui/style"
	viewport "github.com/nulifyer/guget/internal/ui/viewport"
)

func newDepTreeOverlay(m *App, title string, loading bool) depTreeOverlay {
	m.depTree.closeOverlay()
	parent := m.lifecycle
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	// Every tool the tree starts (dotnet list, an adapter's graph command)
	// ends within the tool-timeout setting.
	ctx = toolrun.WithLimit(ctx, m.toolTimeout)
	dt := depTreeOverlay{
		ctx: ctx, cancel: cancel,
		sectionBase: sectionBase{app: m, basePct: 80, minWidth: 40, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		title:       title,
		loading:     loading,
	}
	m.depTree = dt // assign so depTreeOverlaySize() reads the correct Width()
	overlayW, overlayH := m.depTreeOverlaySize()
	dt.vp = viewport.New(viewport.WithWidth(overlayW-6), viewport.WithHeight(max(1, overlayH-2)))
	return dt
}

func (s *depTreeOverlay) closeOverlay() {
	if s.cancel != nil {
		s.cancel()
	}
	if s.app != nil {
		s.sectionBase.closeOverlay()
	}
}

func (m *App) depTreeOverlaySize() (w, h int) {
	w = m.depTree.Width()
	h = m.overlayHeight() - 4
	return
}

func (s *depTreeOverlay) refreshContent() {
	if s.ecoRender != nil {
		s.content = s.ecoRender()
	}
	s.vp.SetContent(s.buildContent())
}

func (s *depTreeOverlay) buildContent() string {
	if s.err != nil {
		// Wrapped, not cut at the edge: a tool's error ends with why it
		// stopped (a timeout, a missing SDK).
		msg := styleRed.Render("Error: " + s.err.Error())
		if s.vp.Width() > 0 {
			msg = style.NewStyle().Width(s.vp.Width()).Render(msg)
		}
		return msg
	}
	if s.loading {
		return "Loading..."
	}
	return s.content
}

func (s *depTreeOverlay) FooterKeys() []kv {
	return []kv{{"↑↓", "scroll"}, {"esc", "close"}}
}

func (s *depTreeOverlay) HandleKey(msg ui.KeyEvent) ui.Effect {
	switch msg.String() {
	case "[":
		if s.Resize(-4) {
			s.app.relayout()
			s.refreshContent()
		}
		return nil
	case "]":
		if s.Resize(4) {
			s.app.relayout()
			s.refreshContent()
		}
		return nil
	case "esc", "q":
		s.closeOverlay()
		return nil
	default:
		var cmd ui.Effect
		s.vp, cmd = s.vp.Update(msg)
		return cmd
	}
}

func (s *depTreeOverlay) Render() string {
	overlayW, overlayH := s.app.depTreeOverlaySize()
	innerW := overlayW - 6

	var lines []string
	lines = append(lines,
		overlayTitleLine(s.title, innerW),
	)
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
	)

	if s.loading {
		lines = append(lines,
			s.app.ctx.Spinner.View()+" "+
				styleSubtle.Render("Loading dependency tree..."),
		)
		// pad to fill viewport height
		vpH := max(1, overlayH-2)
		for i := 1; i < vpH; i++ {
			lines = append(lines, "")
		}
	} else {
		lines = append(lines, s.vp.View())
	}

	box := styleOverlay.
		Width(overlayW).
		Render(strings.Join(lines, "\n"))
	regions := []mouseRegion{
		overlayCloseRegion(overlayW, s.HandleKey),
		{
			rect:  mouseRect{x: 1, y: 1, w: overlayW - 2, h: style.Height(box) - 2},
			wheel: verticalWheelHandler(s.HandleKey),
		},
	}

	return s.centerOverlayInteractive(box, regions)
}
