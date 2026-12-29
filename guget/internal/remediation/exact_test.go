package remediation_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/remediation"
)

// A version the user names is the only one planned: in the lockfile when
// every parent allows it, else by an override, and never by a parent update.
func TestPlanExactGivesThatVersionOrNothing(t *testing.T) {
	reg := registry{
		"qs":      qsReleases,
		"express": {{version: "4.21.2", requires: map[string]string{"qs": "6.13.0"}}, {version: "4.17.1", requires: map[string]string{"qs": "6.7.0"}}},
	}
	lockOnly := []ecosystem.FixKind{ecosystem.FixLockMove, ecosystem.FixBumpParent}
	for _, c := range []struct {
		name, spec, exact string
		supports          []ecosystem.FixKind
		newest            bool
		below             ecosystem.LowOverride
		want, note, warns string
		toolPicks         bool
	}{
		{name: "allowed", spec: "^6.7.0", exact: "6.7.3", supports: allFixes, want: "move qs 6.7.0 → 6.7.3 in the lockfile; override qs 6.7.0 → 6.7.3"},
		{name: "the tool would pick a newer one", spec: "^6.7.0", exact: "6.13.0", supports: lockOnly, newest: true, want: "move qs 6.7.0 → 6.13.0 in the lockfile", toolPicks: true},
		{name: "the tool would pick it", spec: "^6.7.0", exact: "6.14.0", supports: lockOnly, newest: true, want: "move qs 6.7.0 → 6.14.0 in the lockfile"},
		{name: "not allowed", spec: "6.7.0", exact: "6.13.0", supports: allFixes, want: "override qs 6.7.0 → 6.13.0", note: "6.13.0 is not allowed by express 4.17.1 (6.7.0)"},
		{name: "not allowed, no override", spec: "6.7.0", exact: "6.13.0", supports: lockOnly, note: "6.13.0 is not allowed by express 4.17.1 (6.7.0)"},
		{name: "too low where the highest wins", spec: "6.7.3", exact: "6.7.0", supports: []ecosystem.FixKind{ecosystem.FixOverride}, below: ecosystem.LowOverrideIgnored, note: "express 4.17.1 needs qs 6.7.3, and the highest version asked for wins"},
		{name: "too low where restore refuses", spec: "6.7.3", exact: "6.7.0", supports: []ecosystem.FixKind{ecosystem.FixOverride}, below: ecosystem.LowOverrideRefused, want: "override qs 6.7.0 → 6.7.0", warns: "express 4.17.1 needs qs 6.7.3; restore may fail"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fixes, notes := remediation.Plan(remediation.Request{
				Graph: expressGraph(c.spec), V: npm.Versioning{}, Node: 1, Exact: c.exact, Supports: c.supports, NewestLockMove: c.newest, Below: c.below, Lookup: reg.lookup(),
			})
			if got := summary(fixes); got != c.want || strings.Join(notes, "; ") != c.note {
				t.Errorf("fixes %q, notes %q; want %q, %q", got, notes, c.want, c.note)
			}
			if len(fixes) > 0 && (fixes[0].ToolPicks != c.toolPicks || fixes[len(fixes)-1].Warning != c.warns) {
				t.Errorf("fixes %+v", fixes)
			}
		})
	}
}

// A lockfile move whose command would pick another version runs no command:
// it is refused where guget does not write the lockfile.
func TestPrepareRunsNoCommandThatPicksAnotherVersion(t *testing.T) {
	fix := remediation.Fix{Kind: ecosystem.FixLockMove, Package: "qs", To: "6.7.3", Exact: true, ToolPicks: true}
	steps := remediation.Prepare(context.Background(), nil, manager{}, ecosystem.Project{Tool: "npm"}, []remediation.Fix{fix}, nil)
	if want := "npm would move qs to another version"; steps[0].Refused != want || len(steps[0].Commands) != 0 {
		t.Errorf("step %+v, want refused %q", steps[0], want)
	}
}
