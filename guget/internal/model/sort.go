package model

import (
	"cmp"
	"slices"
	"strings"
)

// SortMode is the column a list is sorted by.
type SortMode int

const (
	SortStatus SortMode = iota
	SortName
	SortSource
	// SortCurrent sorts by when Current was published.
	SortCurrent
	// SortAvailable sorts by when the newest offered version was
	// published.
	SortAvailable
)

// Sort orders rows by mode, by name within equal keys, and reverses the
// order unless asc. The status sort then moves each row another row's
// update waits for (Blockers) to just before the first row that needs it,
// in either direction, so updating the list from the top reaches a
// dependency before its dependents.
func Sort(rows []Row, mode SortMode, asc bool) {
	SortFunc(rows, func(r *Row) *Row { return r }, mode, asc)
}

// SortFunc is Sort for a list whose items each hold a Row, which row
// returns.
func SortFunc[T any](items []T, row func(*T) *Row, mode SortMode, asc bool) {
	by := func(key func(a, b *Row) int) func(a, b T) int {
		return func(a, b T) int { return key(row(&a), row(&b)) }
	}
	slices.SortStableFunc(items, by(func(a, b *Row) int { return strings.Compare(a.Name, b.Name) }))
	switch mode {
	case SortSource:
		slices.SortStableFunc(items, by(func(a, b *Row) int { return strings.Compare(a.Source, b.Source) }))
	case SortCurrent:
		slices.SortStableFunc(items, by(func(a, b *Row) int { return a.CurrentPublished.Compare(b.CurrentPublished) }))
	case SortAvailable:
		slices.SortStableFunc(items, by(func(a, b *Row) int { return a.TargetPublished.Compare(b.TargetPublished) }))
	case SortStatus:
		slices.SortStableFunc(items, by(func(a, b *Row) int { return cmp.Compare(a.Rank(), b.Rank()) }))
	}
	if !asc {
		slices.Reverse(items)
	}
	if mode == SortStatus {
		hoistBlockers(items, row)
	}
}

// hoistBlockers moves each row that another row's update waits for to just
// before the first row that needs it. A blocker brings its own blockers
// along. Every other row keeps its place, and rows that wait for each other
// keep their order.
func hoistBlockers[T any](items []T, row func(*T) *Row) {
	rows := make([]*Row, len(items))
	for i := range items {
		rows[i] = row(&items[i])
	}
	key := func(r *Row, name string) string { return string(r.Ecosystem) + "\x00" + nameKey(r.Ecosystem, name) }
	index := make(map[string]int, len(rows))
	blocked := false
	for i := range rows {
		k := key(rows[i], rows[i].Name)
		if _, seen := index[k]; !seen {
			index[k] = i
		}
		blocked = blocked || len(rows[i].Blockers) > 0
	}
	if !blocked {
		return
	}
	// A blocker counts only when its package has a row here that an
	// update can change; one without a row, or already at its target,
	// would not help by moving.
	needs := make([][]int, len(rows))
	for i := range rows {
		for _, b := range rows[i].Blockers {
			j, found := index[key(rows[i], b.Name)]
			if found && j != i && rows[j].Update != "" && !slices.Contains(needs[i], j) {
				needs[i] = append(needs[i], j)
			}
		}
	}
	// A requirement inside a cycle orders nothing: drop i -> j when j leads
	// back to i. What remains has no cycle, so the placement below ends.
	reaches := func(from, to int) bool {
		seen := make([]bool, len(rows))
		stack := []int{from}
		for len(stack) > 0 {
			at := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if at == to {
				return true
			}
			if seen[at] {
				continue
			}
			seen[at] = true
			stack = append(stack, needs[at]...)
		}
		return false
	}
	before := make([][]int, len(rows))
	moved := false
	for i := range rows {
		for _, j := range needs[i] {
			if !reaches(j, i) {
				before[i] = append(before[i], j)
				moved = moved || j > i
			}
		}
	}
	if !moved {
		return
	}
	ordered := make([]T, 0, len(items))
	placed := make([]bool, len(rows))
	var place func(i int)
	place = func(i int) {
		if placed[i] {
			return
		}
		placed[i] = true
		for _, j := range before[i] {
			place(j)
		}
		ordered = append(ordered, items[i])
	}
	for i := range rows {
		place(i)
	}
	copy(items, ordered)
}
