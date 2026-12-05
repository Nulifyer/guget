package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ui"
	"github.com/nulifyer/guget/internal/ui/style"
)

func (p *projectPanel) Draw(r ui.Rect) string {
	m := p.app
	w := r.W
	focused := m.focus == focusProjects
	innerW := w - 2 // border only, no padding
	visibleH := m.projectListHeight()
	sections := m.multiEcosystem()

	var lines []string

	// Title
	title := " " + styleSubtleBold.Render("Projects")
	if label := m.ecosystemFilterLabel(); sections && m.eco.filter != "" && style.Width(title)+len(" []")+style.Width(label) <= innerW {
		// A filter in effect hides projects; the footer's scope strip
		// shows the rest.
		title += styleMuted.Render(" [") + styleAccentBold.Render(label) + styleMuted.Render("]")
	}
	lines = append(lines, title)
	lines = append(lines,
		styleBorder.Render(strings.Repeat("─", innerW)),
	)

	end := m.projects.scroll + visibleH
	if end > len(m.projects.items) {
		end = len(m.projects.items)
	}

	for i := m.projects.scroll; i < end; i++ {
		item := m.projects.items[i]
		selected := i == m.projects.cursor
		if i > m.projects.scroll {
			lines = append(lines, m.projectSeparator(i, innerW, sections))
		}

		glyph, descIndent := projectTreeGlyphs(item)
		title := glyph + projectTitle(item, innerW-3-style.Width(glyph))
		desc := truncate(item.Description(), innerW-3-style.Width(descIndent))

		if selected {
			lines = append(lines, " "+styleAccentBold.Render(title))
		} else {
			lines = append(lines, " "+styleText.Render(title))
		}
		if strings.TrimSpace(descIndent) != "" {
			descIndent = styleBorder.Render(descIndent)
		}
		if problem := m.projectProblem(item.eco); problem != "" {
			// Until its next restore or lockfile update succeeds.
			lines = append(lines, " "+descIndent+styleRed.Render(truncate("✗ "+problem, innerW-3-style.Width(descIndent))))
			continue
		}
		lines = append(lines, " "+descIndent+styleSubtle.Render(desc))
	}

	content := strings.Join(lines, "\n")

	s := stylePanelNoPad
	if focused {
		s = s.BorderForeground(colorAccent)
	}
	return renderToPanel(s, w, r.H, content)
}

// projectSeparator is the line above item i: a section rule where the
// ecosystem changes, a tree line inside a workspace, or a blank line.
func (m *App) projectSeparator(i, innerW int, sections bool) string {
	item, prev := m.projects.items[i], m.projects.items[i-1]
	if sections && item.ecosystem != prev.ecosystem && item.ecosystem != "" {
		count := 0
		for _, other := range m.projects.items {
			if other.ecosystem == item.ecosystem {
				count++
			}
		}
		return " " + renderRule(m.ecosystemName(item.ecosystem), innerW-2, styleSubtle.Render(fmt.Sprint(count)))
	}
	if item.eco != nil && (item.eco.tree == treeMember || item.eco.tree == treeLast) {
		return " " + styleBorder.Render("│")
	}
	return ""
}

// projectTreeGlyphs returns the tree prefix of a workspace project's title
// and the indent of its description line.
func projectTreeGlyphs(item projectItem) (glyph, descIndent string) {
	if item.eco == nil {
		return "", "  "
	}
	switch item.eco.tree {
	case treeRoot:
		return "", "│ "
	case treeMember:
		return "├ ", "│   "
	case treeLast:
		return "└ ", "    "
	}
	return "", "  "
}

// Keep project identities distinguishable when a compact panel cannot fit the
// extension. Middle truncation retains distinguishing suffixes such as Lib/Worker.
func projectTitle(item projectItem, width int) string {
	title := item.Title()
	if style.Width(title) <= width {
		return title
	}
	if item.isAll() {
		return truncate(glyphAllProjects+" All", width)
	}
	name := strings.TrimSuffix(item.name, filepath.Ext(item.name))
	return "◦ " + truncateMiddle(name, max(0, width-2))
}
