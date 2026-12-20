package main

import (
	"context"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/history"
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
	// The trees are read from files, so nothing should run; any tool that
	// does still ends within the tool-timeout setting.
	ctx = toolrun.WithLimit(ctx, m.toolTimeout)
	dt := depTreeOverlay{
		ctx: ctx, cancel: cancel,
		sectionBase: sectionBase{app: m, basePct: 80, minWidth: 40, maxMargin: 4, active: true, requestID: m.nextRequestID()},
		title:       title,
		loading:     loading,
		since:       m.timeNow(),
	}
	if loading && m.send != nil {
		send, id := m.send, dt.requestID
		dt.ctx = toolrun.WithStart(ctx, func(c toolrun.Command) {
			send(depTreeCommandMsg{requestID: id, command: toolCommandText(c.Argv)})
		})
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
	if s.action != nil && s.app != nil {
		s.app.endTreeAction(s, history.Stopped, "stopped")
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
	if s.app != nil {
		w, h := s.app.depTreeOverlaySize()
		s.vp.SetWidth(w - 6)
		s.vp.SetHeight(max(1, h-2))
	}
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
		if s.notice {
			msg = styleYellow.Render(s.err.Error())
		}
		if s.vp.Width() > 0 {
			msg = style.NewStyle().Width(s.vp.Width()).Render(msg)
		}
		return msg
	}
	if s.loading {
		return s.app.ctx.Spinner.View() + " " + styleSubtle.Render("Loading dependency tree...")
	}
	return s.content
}

// depTreeCommandMsg says which command T's tree runs.
type depTreeCommandMsg struct {
	requestID int
	command   string
}

// loadingLine is the overlay's line while the tree loads, as a restore's
// running line: "⠸ Loading dependency tree · tools/worker · 6s · esc to stop".
func (s *depTreeOverlay) loadingLine(width int) string {
	sep := styleMuted.Render(" · ")
	what := "Loading dependency tree"
	if s.command != "" {
		what = s.command
	}
	parts := []string{styleAccent.Render(what)}
	if s.target != "" {
		parts = append(parts, styleAccent.Render(s.target))
	}
	if !s.since.IsZero() {
		if elapsed := s.app.timeNow().Sub(s.since); elapsed >= jobElapsedAfter {
			parts = append(parts, styleAccent.Render(toolrun.FormatDuration(elapsed.Truncate(time.Second))))
		}
	}
	parts = append(parts, styleAccentBold.Render("esc")+styleSubtle.Render(" to stop"))
	line := s.app.ctx.Spinner.View() + " " + strings.Join(parts, sep)
	if style.Width(line) > width && s.command != "" {
		parts[0] = styleAccent.Render(shortCommand(s.command))
		line = s.app.ctx.Spinner.View() + " " + strings.Join(parts, sep)
	}
	return truncateStyled(line, width)
}

func (s *depTreeOverlay) FooterKeys() []kv {
	if s.showGraph() {
		return s.graphFooterKeys()
	}
	if s.gv != nil && s.textMode {
		return []kv{{"↑↓", "scroll"}, {"t", "graph"}, {"esc", "close"}}
	}
	return []kv{{"↑↓", "scroll"}, {"esc", "close"}}
}

func (s *depTreeOverlay) HandleKey(msg ui.KeyEvent) ui.Effect {
	key := msg.String()
	if s.showGraph() {
		if s.gv.handleKey(key, msg.Key()) {
			return nil
		}
		switch key {
		case "t":
			s.setTextMode(true)
		case "esc", "q":
			s.closeOverlay()
		}
		return nil
	}
	if s.gv != nil && s.textMode && key == "t" {
		s.setTextMode(false)
		return nil
	}
	switch key {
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
	if s.showGraph() {
		return s.renderGraph()
	}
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
		lines = append(lines, s.loadingLine(innerW))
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
