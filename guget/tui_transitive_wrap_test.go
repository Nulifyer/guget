package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/remediation"
	text "github.com/nulifyer/guget/internal/ui/text"
)

// In a narrow T overlay, why a fix cannot be made and the notes wrap
// whole; a line that must stay one line ends in "…" where it is cut.
func TestTransitiveReportWrapsReasonsAndMarksCuts(t *testing.T) {
	initTheme("auto-dark", false)
	refused := "the lockfile pins the parent and the package manager cannot move it without a manifest edit"
	note := "the resolved graph does not say what requires very.long.package.name, so no parent update can be planned"
	r := ecoTransitiveReport{assessed: 3, findings: []ecoTransitiveFinding{{
		name: "very.long.package.name.that.goes.on.and.on", version: "1.2.3", severity: "high",
		paths: []string{"app → parent.package.with.a.long.name 2.0.0 → very.long.package.name.that.goes.on.and.on 1.2.3"},
		steps: []remediation.Step{{Fix: remediation.Fix{Kind: ecosystem.FixLockMove, Package: "very.long.package.name", From: "1.2.3", To: "1.2.4"}, Refused: refused}},
		notes: []string{note},
	}}}
	const width = 50
	out := text.Strip(renderEcoTransitive(r, ecosystem.NPM, width))
	for i, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if w := text.StringWidth(line); w > width {
			t.Errorf("line %d is %d wide: %q", i, w, line)
		}
	}
	flat := strings.Join(strings.Fields(out), " ")
	for _, whole := range []string{refused, note} {
		if !strings.Contains(flat, whole) {
			t.Errorf("%q was cut:\n%s", whole, out)
		}
	}
	if !strings.Contains(out, "via app → parent") || !strings.Contains(out, "…\n") {
		t.Errorf("the cut path does not end in …:\n%s", out)
	}
}
