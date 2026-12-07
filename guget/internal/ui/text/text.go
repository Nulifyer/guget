// Package text measures and clips styled terminal text by grapheme cells.
package text

import (
	"strings"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

type token struct {
	s      string
	width  int
	escape bool
}

func tokens(s string) []token {
	out := make([]token, 0, len(s))
	walk(s, func(t token) bool {
		out = append(out, t)
		return true
	})
	return out
}

// escapeLen is the length of the escape sequence at the start of s, which
// starts with ESC.
func escapeLen(s string) int {
	n := 1
	if len(s) > 1 {
		switch s[1] {
		case '[':
			n = 2
			for n < len(s) {
				b := s[n]
				n++
				if b >= 0x40 && b <= 0x7e {
					break
				}
			}
		case ']':
			n = 2
			for n < len(s) {
				if s[n] == 7 {
					n++
					break
				}
				if s[n] == 27 && n+1 < len(s) && s[n+1] == '\\' {
					n += 2
					break
				}
				n++
			}
		default:
			n = 2
		}
	}
	return n
}

// walk calls yield with each escape sequence and grapheme of s in order,
// until yield returns false. It allocates nothing: rendering measures and
// cuts every cell of the screen on each frame.
func walk(s string, yield func(token) bool) {
	for len(s) > 0 {
		if s[0] == 27 {
			n := escapeLen(s)
			if !yield(token{s[:n], 0, true}) {
				return
			}
			s = s[n:]
			continue
		}
		end := strings.IndexByte(s, 27)
		if end < 0 {
			end = len(s)
		}
		if !walkGraphemes(s[:end], yield) {
			return
		}
		s = s[end:]
	}
}

// asciiRun is the length of the run of printable ASCII bytes at the start of
// s that are certain to be one cell and one grapheme each: a printable ASCII
// byte followed by another ASCII byte (or nothing).
func asciiRun(s string) int {
	n := 0
	for n < len(s) && s[n] >= 0x20 && s[n] < 0x7f && (n+1 == len(s) || s[n+1] < 0x80) {
		n++
	}
	return n
}

// segmentEnd is where the stretch of s that needs full segmentation ends:
// before the next two adjacent printable ASCII bytes that follow an ASCII
// byte, the first of which is certain to start a grapheme.
func segmentEnd(s string) int {
	for i := 1; i+1 < len(s); i++ {
		if plainASCII(s[i]) && plainASCII(s[i+1]) && s[i-1] < 0x80 {
			return i
		}
	}
	return len(s)
}

// walkGraphemes yields the grapheme tokens of text without escapes. A
// printable ASCII byte followed by another ASCII byte is always one cell and
// one grapheme, so only the stretches around other characters, where a
// combining mark or joiner may attach, pay for full segmentation.
func walkGraphemes(s string, yield func(token) bool) bool {
	for len(s) > 0 {
		n := asciiRun(s)
		for i := 0; i < n; i++ {
			if !yield(token{s[i : i+1], 1, false}) {
				return false
			}
		}
		s = s[n:]
		if len(s) == 0 {
			break
		}
		end := segmentEnd(s)
		state := -1
		rest := s[:end]
		for len(rest) > 0 {
			var cluster string
			var boundaries int
			cluster, rest, boundaries, state = uniseg.StepString(rest, state)
			if !yield(token{cluster, boundaries >> uniseg.ShiftWidth, false}) {
				return false
			}
		}
		s = s[end:]
	}
	return true
}

// width is the cells of text without escapes.
func width(s string) int {
	w := 0
	for len(s) > 0 {
		n := asciiRun(s)
		w += n
		s = s[n:]
		if len(s) == 0 {
			break
		}
		end := segmentEnd(s)
		w += uniseg.StringWidth(s[:end])
		s = s[end:]
	}
	return w
}

func plainASCII(b byte) bool { return b >= 0x20 && b < 0x7f }

func Strip(s string) string {
	if strings.IndexByte(s, 27) < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for len(s) > 0 {
		if s[0] == 27 {
			s = s[escapeLen(s):]
			continue
		}
		end := strings.IndexByte(s, 27)
		if end < 0 {
			end = len(s)
		}
		b.WriteString(s[:end])
		s = s[end:]
	}
	return b.String()
}
func StringWidth(s string) int {
	w := 0
	for len(s) > 0 {
		if s[0] == 27 {
			s = s[escapeLen(s):]
			continue
		}
		end := strings.IndexByte(s, 27)
		if end < 0 {
			end = len(s)
		}
		w += width(s[:end])
		s = s[end:]
	}
	return w
}
func Truncate(s string, width int, tail string) string {
	if width <= 0 {
		return ""
	}
	if StringWidth(s) <= width {
		return s
	}
	if StringWidth(tail) > width {
		tail = ""
	}
	return Cut(s, 0, width-StringWidth(tail)) + tail
}

// Cut retains style transitions before the first visible cell, preventing a
// scrolled viewport from losing its color or OSC 8 hyperlink target.
func Cut(s string, start, end int) string {
	if end <= start {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	pos := 0
	walk(s, func(t token) bool {
		if t.escape {
			if pos < end {
				b.WriteString(t.s)
			}
			return true
		}
		if pos >= end {
			return false
		}
		if pos >= start && pos+t.width <= end {
			b.WriteString(t.s)
		}
		pos += t.width
		return true
	})
	b.WriteString("\x1b[0m\x1b]8;;\x1b\\")
	return b.String()
}

func cutTokens(ts []token, start, end int) string {
	var b strings.Builder
	pos := 0
	for _, t := range ts {
		if t.escape {
			if pos < end {
				b.WriteString(t.s)
			}
			continue
		}
		if pos >= end {
			break
		}
		if pos >= start && pos+t.width <= end {
			b.WriteString(t.s)
		}
		pos += t.width
	}
	b.WriteString("\x1b[0m\x1b]8;;\x1b\\")
	return b.String()
}

// Normalize converts external text to terminal layout characters. CRLF release
// notes must not emit carriage returns that move the cursor through panel borders.
func Normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.ReplaceAll(s, "\t", "    ")
}

// Wrap prefers word boundaries while retaining indentation and ANSI state.
func Wrap(s string, width int) []string {
	if width < 1 {
		return []string{""}
	}
	var out []string
	for _, line := range strings.Split(Normalize(s), "\n") {
		// Tokenize once per line: a long line is cut several times, and
		// grapheme segmentation is the expensive part.
		ts := tokens(line)
		total := 0
		for _, t := range ts {
			if !t.escape {
				total += t.width
			}
		}
		if total <= width {
			out = append(out, line)
			continue
		}
		start := 0
		for start < total {
			if total-start <= width {
				out = append(out, cutTokens(ts, start, total))
				break
			}
			pos, lastFit, lastSpace := 0, start, -1
			for _, t := range ts {
				if t.escape {
					continue
				}
				if pos >= start && pos+t.width <= start+width {
					lastFit = pos + t.width
					if t.s == " " && pos > start {
						lastSpace = pos
					}
				}
				if pos+t.width > start+width {
					if t.s == " " && pos > start {
						lastSpace = pos
					}
					break
				}
				pos += t.width
			}
			end := lastFit
			if lastSpace > start {
				end = lastSpace
			}
			if end <= start {
				start++
				continue
			}
			out = append(out, cutTokens(ts, start, end))
			start = end
			pos = 0
			for _, t := range ts {
				if t.escape {
					continue
				}
				if pos == start && t.s == " " {
					start += t.width
				}
				pos += t.width
				if pos > start {
					break
				}
			}
		}
	}
	return out
}

func Sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteByte(' ')
		} else if r >= 32 && r != 127 && !(r >= 128 && r < 160) && r != utf8.RuneError {
			b.WriteRune(r)
		}
	}
	return b.String()
}
