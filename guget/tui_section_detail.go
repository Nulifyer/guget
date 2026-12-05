package main

import (
	"strings"

	"github.com/nulifyer/guget/internal/ui"
	text "github.com/nulifyer/guget/internal/ui/text"

	style "github.com/nulifyer/guget/internal/ui/style"
)

// advisoryLabel extracts a short display label from an advisory URL.
func advisoryLabel(url string) string {
	if i := strings.LastIndex(url, "/"); i >= 0 && i < len(url)-1 {
		return url[i+1:]
	}
	return url
}

func wordWrap(s string, width int) string {
	return strings.Join(text.Wrap(s, max(1, width)), "\n")
}

func (p *detailPanel) Draw(r ui.Rect) string {
	m := p.app
	w := r.W
	s := stylePanel
	if m.focus == focusDetail {
		s = s.BorderForeground(colorAccent)
	}

	title := styleSubtleBold.Render("Package Detail")
	divider := styleBorder.Render(strings.Repeat("─", w-4))

	content := style.JoinVertical(style.Left, title, divider, m.detail.vp.View())

	return renderToPanel(s, w, r.H, content)
}

func (m *App) renderDetail(row packageRow) string {
	if row.eco == nil {
		return ""
	}
	return strings.Join(text.Wrap(m.renderEcoDetail(row), max(1, m.detail.vp.Width())), "\n")
}
