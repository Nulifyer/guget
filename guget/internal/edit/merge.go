package edit

import (
	"bytes"
	"path/filepath"
	"slices"
)

// Merge combines changes planned from the same contents of one file into
// one change per file, so that several package updates of one manifest
// write together in one plan. Each change's edit is the words it replaces,
// a version counting as one word; edits of different changes must not
// overlap or touch, unless they are the same edit, which is written once. A
// change that was planned from other contents of its file, has another mode,
// deletes the file, or overlaps an earlier change's edit is left out:
// conflicts holds its index, and it can be planned again once the others
// are written. A change that repeats an earlier one (Same) is dropped as
// written. Guards
// and changes of other files pass through in order; a merged change takes
// the place of the first change of its file.
func Merge(changes []Change) (merged []Change, conflicts []int) {
	type pending struct {
		at    int // index in merged
		hunks []hunk
		// joined is set once a second change's hunks were added.
		joined bool
	}
	byPath := map[string]*pending{}
	var firsts []*pending
	for i, change := range changes {
		if change.ReadOnly {
			merged = append(merged, change)
			continue
		}
		key := mergeKey(change.Path)
		p, seen := byPath[key]
		if !seen {
			p = &pending{at: len(merged)}
			byPath[key] = p
			firsts = append(firsts, p)
			merged = append(merged, change)
			if !change.Delete {
				p.hunks = wordHunks(change.Before, change.After)
			}
			continue
		}
		first := merged[p.at]
		if slices.ContainsFunc(changes[:i], func(c Change) bool { return c.Same(change) }) {
			continue
		}
		if change.Delete || first.Delete || change.Create || first.Create || change.Mode != first.Mode || !bytes.Equal(change.Before, first.Before) {
			conflicts = append(conflicts, i)
			continue
		}
		hunks := slices.DeleteFunc(wordHunks(change.Before, change.After), func(h hunk) bool {
			return slices.ContainsFunc(p.hunks, func(o hunk) bool {
				return o.start == h.start && o.end == h.end && bytes.Equal(o.with, h.with)
			})
		})
		if slices.ContainsFunc(hunks, func(h hunk) bool { return overlaps(p.hunks, h) }) {
			conflicts = append(conflicts, i)
			continue
		}
		for _, h := range hunks {
			at, _ := slices.BinarySearchFunc(p.hunks, h, func(a, b hunk) int { return a.start - b.start })
			p.hunks = slices.Insert(p.hunks, at, h)
		}
		p.joined = true
	}
	for _, p := range firsts {
		if p.joined {
			merged[p.at].After = applyHunks(merged[p.at].Before, p.hunks)
		}
	}
	return merged, conflicts
}

func mergeKey(path string) string {
	if canonical, err := canonicalPath(path); err == nil {
		return ownerKey(canonical)
	}
	return filepath.Clean(path)
}

// hunk replaces before[start:end] with with.
type hunk struct {
	start, end int
	with       []byte
}

// overlaps reports whether h overlaps or touches one of hunks, which are
// sorted by start.
func overlaps(hunks []hunk, h hunk) bool {
	for _, o := range hunks {
		if h.start <= o.end && o.start <= h.end {
			return true
		}
	}
	return false
}

func applyHunks(before []byte, hunks []hunk) []byte {
	out := make([]byte, 0, len(before))
	at := 0
	for _, h := range hunks {
		out = append(out, before[at:h.start]...)
		out = append(out, h.with...)
		at = h.end
	}
	return append(out, before[at:]...)
}

// wordHunks are diffHunks widened to whole words, so that two changes of one
// version overlap whatever bytes they share: 7.0.0 to 7.6.0 and 7.0.0 to
// 7.0.5 edit different bytes, and joining them would write 7.6.5.
func wordHunks(before, after []byte) []hunk {
	hunks := diffHunks(before, after)
	var out []hunk
	for i := 0; i < len(hunks); {
		start, end := hunks[i].start, hunks[i].end
		for start > 0 && wordByte(before[start-1]) {
			start--
		}
		var inside []hunk
		for ; i < len(hunks) && hunks[i].start <= end; i++ {
			h := hunks[i]
			inside = append(inside, hunk{start: h.start - start, end: h.end - start, with: h.with})
			end = max(end, h.end)
			for end < len(before) && wordByte(before[end]) {
				end++
			}
		}
		out = append(out, hunk{start: start, end: end, with: applyHunks(before[start:end], inside)})
	}
	return out
}

// wordByte reports whether c can be part of a version.
func wordByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-' || c == '+' || c == '_' || c == '*'
}

// maxDiffEdits bounds the byte diff: a change that edits more bytes than
// this is one hunk from its first changed byte to its last.
const maxDiffEdits = 256

// diffHunks are the hunks that turn before into after: a shortest byte edit
// script (Myers' algorithm) between their common prefix and suffix, with
// neighbouring edits joined.
func diffHunks(before, after []byte) []hunk {
	prefix := 0
	for prefix < len(before) && prefix < len(after) && before[prefix] == after[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(before)-prefix && suffix < len(after)-prefix && before[len(before)-1-suffix] == after[len(after)-1-suffix] {
		suffix++
	}
	a, b := before[prefix:len(before)-suffix], after[prefix:len(after)-suffix]
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	hunks, ok := myers(a, b, maxDiffEdits)
	if !ok {
		return []hunk{{start: prefix, end: len(before) - suffix, with: slices.Clone(b)}}
	}
	for i := range hunks {
		hunks[i].start += prefix
		hunks[i].end += prefix
	}
	return hunks
}

// myers is the shortest edit script from a to b as hunks of a, or false
// when it needs more than limit insertions and deletions.
func myers(a, b []byte, limit int) ([]hunk, bool) {
	n, m := len(a), len(b)
	maxD := min(n+m, limit)
	off := maxD + 1
	v := make([]int, 2*off+1)
	var trace [][]int
	found := -1
	for d := 0; d <= maxD && found < 0; d++ {
		trace = append(trace, slices.Clone(v))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1] // down: an insertion
			} else {
				x = v[off+k-1] + 1 // right: a deletion
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[off+k] = x
			if x >= n && y >= m {
				found = d
				break
			}
		}
	}
	if found < 0 {
		return nil, false
	}
	// Walk back from (n, m), collecting each deletion of a[x] and insertion
	// of b[y] in reverse.
	type op struct {
		del  bool
		x, y int
	}
	var ops []op
	x, y := n, m
	for d := found; d > 0; d-- {
		v := trace[d]
		k := x - y
		var prevK int
		if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
			prevK = k + 1
		} else {
			prevK = k - 1
		}
		prevX := v[off+prevK]
		prevY := prevX - prevK
		for x > prevX && y > prevY {
			x, y = x-1, y-1
		}
		if x == prevX {
			ops = append(ops, op{del: false, x: x, y: prevY})
		} else {
			ops = append(ops, op{del: true, x: prevX, y: y})
		}
		x, y = prevX, prevY
	}
	slices.Reverse(ops)
	var hunks []hunk
	for _, o := range ops {
		at := o.x
		if len(hunks) > 0 && hunks[len(hunks)-1].end == at {
			h := &hunks[len(hunks)-1]
			if o.del {
				h.end++
			} else {
				h.with = append(h.with, b[o.y])
			}
			continue
		}
		h := hunk{start: at, end: at}
		if o.del {
			h.end++
		} else {
			h.with = []byte{b[o.y]}
		}
		hunks = append(hunks, h)
	}
	return hunks, true
}
