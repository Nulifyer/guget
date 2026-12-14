package main

import (
	"strings"

	style "github.com/nulifyer/guget/internal/ui/style"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// The detail panel's layout helpers: rows of styled cells in columns, a
// left and a right cell on one row, and text under a marker. Every line
// they return fits the width they are given.

// detailRow is one row of a detailTable: cells of styled text, and lines
// that go under it, indented.
type detailRow struct {
	cells []string
	under []string
}

// detailTable lays rows out in columns two cells apart. The last cell of
// a row does not widen its column. When a row does not fit, the columns
// close up to one cell apart, and then every row gives up its last cells,
// but never the first keep.
func detailTable(rows []detailRow, w, keep int) []string {
	most := 0
	for _, r := range rows {
		most = max(most, len(r.cells))
	}
	for n := most; ; n-- {
		for gap := 2; gap >= 1; gap-- {
			lines, fits := detailColumns(rows, n, gap, w)
			if !fits && (gap > 1 || n > keep) {
				continue
			}
			var out []string
			for i, line := range lines {
				out = append(out, text.Wrap(line, max(1, w))...)
				for _, under := range rows[i].under {
					out = append(out, detailIndent(under, 2, w)...)
				}
			}
			return out
		}
	}
}

// detailColumns is each row's first n cells in aligned columns, and
// whether every row fits in w.
func detailColumns(rows []detailRow, n, gap, w int) (lines []string, fits bool) {
	widths := make([]int, n)
	for _, r := range rows {
		cells := r.cells[:min(n, len(r.cells))]
		for i, cell := range cells {
			if i < len(cells)-1 {
				widths[i] = max(widths[i], style.Width(cell))
			}
		}
	}
	fits = true
	for _, r := range rows {
		cells := r.cells[:min(n, len(r.cells))]
		var line strings.Builder
		for i, cell := range cells {
			if i < len(cells)-1 {
				line.WriteString(padRight(cell, widths[i]+gap))
			} else {
				line.WriteString(cell)
			}
		}
		fits = fits && style.Width(line.String()) <= w
		lines = append(lines, line.String())
	}
	return lines, fits
}

// detailStack is detailTable when every row fits in w whole, and otherwise
// each row's first cell on a line of its own with the others indented
// under it, so that nothing is left out.
func detailStack(rows []detailRow, w int) []string {
	most := 0
	for _, r := range rows {
		most = max(most, len(r.cells))
	}
	if _, fits := detailColumns(rows, most, 2, w); fits {
		return detailTable(rows, w, most)
	}
	var out []string
	for _, r := range rows {
		out = append(out, text.Wrap(r.cells[0], max(1, w))...)
		if rest := strings.TrimSpace(strings.Join(r.cells[1:], " ")); rest != "" {
			wide := strings.Join(r.cells[1:], "  ")
			if style.Width(wide)+2 <= w {
				rest = wide
			}
			out = append(out, detailIndent(rest, 2, w)...)
		}
		for _, under := range r.under {
			out = append(out, detailIndent(under, 2, w)...)
		}
	}
	return out
}

// detailSides puts right at the end of left's row, or leaves it out when
// the two do not fit. A left that does not fit alone wraps.
func detailSides(left, right string, w int) []string {
	if right != "" {
		if gap := w - style.Width(left) - style.Width(right); gap >= 1 {
			return []string{left + strings.Repeat(" ", gap) + right}
		}
	}
	return text.Wrap(left, max(1, w))
}

// detailIndent wraps s to w with every line indented by indent cells.
func detailIndent(s string, indent, w int) []string {
	if w <= indent {
		indent = 0
	}
	lines := text.Wrap(s, max(1, w-indent))
	for i := range lines {
		lines[i] = strings.Repeat(" ", indent) + lines[i]
	}
	return lines
}

// detailMarked is s after a marker, such as "▲", with the lines that wrap
// aligned under its first one.
func detailMarked(marker, s string, w int) []string {
	indent := style.Width(marker) + 1
	lines := detailIndent(s, indent, w)
	if w > indent {
		lines[0] = marker + " " + strings.TrimPrefix(lines[0], strings.Repeat(" ", indent))
	}
	return lines
}

// joinBlocks puts a blank line between the blocks that have lines.
func joinBlocks(blocks ...[]string) []string {
	var out []string
	for _, block := range blocks {
		if len(block) == 0 {
			continue
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, block...)
	}
	return out
}

// breakName wraps a package name to w after a dot, slash, colon, or dash,
// so a part of a long name is cut only when it is wider than w itself.
func breakName(name string, w int) []string {
	var lines []string
	for style.Width(name) > w {
		at := 0
		for i, r := range name {
			if style.Width(name[:i+len(string(r))]) > w {
				break
			}
			if strings.ContainsRune("./:-_", r) {
				at = i + len(string(r))
			}
		}
		if at == 0 {
			break
		}
		lines = append(lines, name[:at])
		name = name[at:]
	}
	return append(lines, text.Wrap(name, max(1, w))...)
}
