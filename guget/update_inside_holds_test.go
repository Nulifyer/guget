package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
)

var (
	boundedInOne = cratesOf(">=1.0.0, <1.1.0", "^1.0.0")
	newMajor     = map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.0")}
	insideTilde  = map[string]ecosystem.Assessment{"a": listing("2.0.0", "1.0.4", "1.0.0")}
)

// cratesOf are the crates one and two, each with a at its spec.
func cratesOf(specs ...string) map[string]string {
	files := map[string]string{}
	for i, spec := range specs {
		name := []string{"one", "two"}[i]
		files[name+"/Cargo.toml"] = crate(name, `a = "`+spec+`"`)
	}
	return files
}

// update PACKAGE treats the declarations in scope as u treats its row: while
// one of them has something newer inside its hold, no hold is crossed.
// --include-pinned moves every hold past itself that has a form to keep.
func TestUpdateStaysInsideHoldsAsUDoes(t *testing.T) {
	for _, tc := range []struct {
		bulkCase
		args []string
		code ExitCode
		want []string
		says string
	}{
		{bulkCase{name: "inside, pins included", files: cratesOf("~1.0.0", "~1.0.0"), answers: insideTilde}, []string{"--include-pinned"},
			ExitSuccess, []string{"one a ~2.0.0", "two a ~2.0.0"}, ""},
		{bulkCase{name: "past it with nothing inside", files: cratesOf("~1.0.4", "~1.0.4"), answers: insideTilde}, []string{"--include-pinned"},
			ExitSuccess, []string{"one a ~2.0.0", "two a ~2.0.0"}, ""},
		{bulkCase{name: "a bounded range beside a caret", files: boundedInOne, answers: newMajor}, []string{"--include-pinned"},
			ExitSuccess, []string{"two a ^2.0.0"}, ""},
		{bulkCase{name: "a bounded range alone", files: boundedInOne, answers: newMajor}, []string{"--file", "one/Cargo.toml", "--include-pinned"},
			ExitRefused, nil, "by hand"},
		{bulkCase{name: "one at the newest inside", files: cratesOf("~1.0.4", "~1.0.0"), answers: insideTilde}, []string{"--file", "one/Cargo.toml", "--file", "two/Cargo.toml"},
			ExitSuccess, []string{"two a ~1.0.4"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.serve(t)
			root := tc.write(t)
			before := declaredIn(t, root)
			code, _, stderr := runHermetic(t, append([]string{"update", "a", "--project", root}, tc.args...)...)
			if moved := movedIn(t, root, before, nil); code != tc.code || !slices.Equal(moved, tc.want) || !strings.Contains(stderr, tc.says) {
				t.Errorf("exit %d, moved %q; want exit %d, %q\n%s", code, moved, tc.code, tc.want, stderr)
			}
		})
	}
}
