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

	divider := styleBorder.Render(strings.Repeat("─", max(0, w-4)))
	content := style.JoinVertical(style.Left, strings.Join(m.detailHeadRows(), "\n"), divider, m.detail.vp.View())

	return renderToPanel(s, w, r.H, content)
}

// detailHeadRows are the rows above the divider.
func (m *App) detailHeadRows() []string {
	if len(m.detail.head) == 0 {
		return []string{styleSubtleBold.Render("Package")}
	}
	return m.detail.head
}

// setDetailHead puts head above the content, which gets the rows left.
func (m *App) setDetailHead(head []string) {
	m.detail.head = head
	m.detail.vp.SetHeight(max(1, m.panelContentHeight()-len(m.detailHeadRows())-1))
}

// renderDetail is the scrolling content for row, wrapped to the panel.
func (m *App) renderDetail(row packageRow) string {
	if row.eco == nil {
		return ""
	}
	return strings.Join(text.Wrap(m.renderEcoDetail(row), max(1, m.detail.vp.Width())), "\n")
}
