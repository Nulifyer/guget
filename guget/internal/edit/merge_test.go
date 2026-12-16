package edit

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mergeFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func replaceChange(t *testing.T, path, before, old, new string) Change {
	t.Helper()
	if !strings.Contains(before, old) {
		t.Fatalf("%q not in %q", old, before)
	}
	c, err := NewChange(path, []byte(before), []byte(strings.Replace(before, old, new, 1)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Two package updates on one line of one manifest write as one change, and
// the plan applies both.
func TestMergeJoinsUpdatesOfOneFile(t *testing.T) {
	before := `{"name":"web","dependencies":{"left-pad":"^1.0.0","react":"^18.0.0","lodash":"4.17.20"}}`
	path := mergeFile(t, before)
	other := mergeFile(t, "x")
	changes := []Change{
		replaceChange(t, path, before, `"^1.0.0"`, `"^1.3.0"`),
		replaceChange(t, other, "x", "x", "y"),
		replaceChange(t, path, before, `"^18.0.0"`, `"^19.10.0"`),
		replaceChange(t, path, before, `"4.17.20"`, `"4.18.1"`),
	}
	merged, conflicts := Merge(changes)
	if len(conflicts) != 0 || len(merged) != 2 {
		t.Fatalf("merged %d, conflicts %v", len(merged), conflicts)
	}
	want := `{"name":"web","dependencies":{"left-pad":"^1.3.0","react":"^19.10.0","lodash":"4.18.1"}}`
	if string(merged[0].After) != want || merged[1].Path != other {
		t.Fatalf("merged %q", merged[0].After)
	}
	plan, err := NewPlan(merged...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Apply(); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != want {
		t.Fatalf("wrote %q", data)
	}
}

// Edits that overlap, or a change planned from other contents, are left
// for another plan; a repeated change is written once; guards pass.
func TestMergeLeavesOutConflicts(t *testing.T) {
	before := `{"a":"^1.0.0","b":"^2.0.0"}`
	path := mergeFile(t, before)
	first := replaceChange(t, path, before, `"^1.0.0"`, `"^1.5.0"`)
	changes := []Change{
		first,
		replaceChange(t, path, before, `"a":"^1.0.0"`, `"a":"^1.6.0"`),
		replaceChange(t, path, `{"a":"^1.0.0","b":"^2.1.0"}`, `"^2.1.0"`, `"^2.2.0"`),
		first,
		Guard(path, first.hash),
	}
	merged, conflicts := Merge(changes)
	if len(conflicts) != 2 || conflicts[0] != 1 || conflicts[1] != 2 {
		t.Fatalf("conflicts %v", conflicts)
	}
	if len(merged) != 2 || !merged[0].Same(first) || !merged[1].ReadOnly {
		t.Fatalf("merged %+v", merged)
	}
}

// Two changes of one version join only when they write the same one. Their
// edits can differ in separate bytes, which joined would be a third version.
func TestMergeReadsAVersionWhole(t *testing.T) {
	before := "<v>7.0.0</v><w>1.0</w>"
	path := mergeFile(t, before)
	minor := replaceChange(t, path, before, "7.0.0", "7.6.0")
	if merged, conflicts := Merge([]Change{minor, replaceChange(t, path, before, "7.0.0", "7.0.5")}); len(conflicts) != 1 || !merged[0].Same(minor) {
		t.Errorf("merged %q, conflicts %v", merged[0].After, conflicts)
	}
	both := replaceChange(t, path, before, before, "<v>7.6.0</v><w>1.1</w>")
	if merged, conflicts := Merge([]Change{minor, both}); len(conflicts) != 0 || !bytes.Equal(merged[0].After, both.After) {
		t.Errorf("merged %q, conflicts %v", merged[0].After, conflicts)
	}
}

// Merging non-overlapping replacements gives what applying them one after
// another gives.
func TestMergeMatchesSequentialEdits(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	alphabet := []byte("ab\"{}:,. 0123456789")
	random := func(n int) []byte {
		out := make([]byte, n)
		for i := range out {
			out[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return out
	}
	checked := 0
	for round := 0; round < 500; round++ {
		before := random(20 + rng.Intn(200))
		// Up to four disjoint spans, each replaced by random bytes, with a
		// gap between them so no two touch.
		var spans [][2]int
		at := 0
		for len(spans) < 4 {
			start := at + 1 + rng.Intn(20)
			end := start + rng.Intn(6)
			if end+1 >= len(before) {
				break
			}
			spans = append(spans, [2]int{start, end})
			at = end + 1
		}
		var changes []Change
		want := append([]byte(nil), before...)
		for i := len(spans) - 1; i >= 0; i-- {
			s := spans[i]
			with := random(rng.Intn(6))
			after := append(append(append([]byte(nil), before[:s[0]]...), with...), before[s[1]:]...)
			changes = append(changes, Change{Path: "f", Before: before, After: after})
			want = append(append(append([]byte(nil), want[:s[0]]...), with...), want[s[1]:]...)
		}
		merged, conflicts := Merge(changes)
		if len(merged) == 0 && len(spans) == 0 {
			continue
		}
		if len(conflicts) > 0 {
			// A random replacement can equal its neighbour's bytes, so the
			// shortest edits may touch; such a change is left out.
			continue
		}
		checked++
		if !bytes.Equal(merged[0].After, want) {
			t.Fatalf("round %d: merged %q, want %q", round, merged[0].After, want)
		}
	}
	if checked < 250 {
		t.Fatalf("only %d of 500 rounds merged", checked)
	}
}

func TestDiffHunksAreMinimal(t *testing.T) {
	for _, tc := range []struct{ before, after string }{
		{"^1.9.0", "^1.10.0"},
		{"abc", "abc"},
		{"", "x"},
		{"x", ""},
		{"kitten", "sitting"},
	} {
		got := applyHunks([]byte(tc.before), diffHunks([]byte(tc.before), []byte(tc.after)))
		if string(got) != tc.after {
			t.Errorf("%q to %q: %q", tc.before, tc.after, got)
		}
	}
}
