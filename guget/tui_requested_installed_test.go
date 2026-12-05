package main

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
)

// A bare requirement whose lockfile installs a newer version shows both,
// so a ✓ row never reads as "1.5.4, up to date at 1.13.2".
func TestRequestedShowsTheInstalledVersionWhenTheLockfileMovedPastIt(t *testing.T) {
	cases := []struct {
		spec, resolved, current string
		lockBehind              bool
		want                    string
	}{
		{"1.5.4", "1.13.2", "1.13.2", false, "1.5.4 → 1.13.2"},
		{"1.13.2", "1.13.2", "1.13.2", false, "1.13.2"},
		{"^4.17.0", "4.17.21", "4.17.21", false, "^4.17.0"}, // the range says it
		{">=1.0, <2", "1.4.0", "1.4.0", false, ">=1.0, <2"}, // so does this one
		{"2.0.0", "1.5.0", "1.5.0", true, "2.0.0"},          // a stale lockfile is not an upgrade
		{"1.5.4", "", "1.5.4", false, "1.5.4"},              // nothing installed
	}
	for _, tc := range cases {
		r := &model.Row{Dep: ecosystem.Dependency{Spec: tc.spec, EffectiveSpec: tc.spec, Resolved: tc.resolved, Edit: ecosystem.EditSupport{Supported: true}}, Current: tc.current, LockBehind: tc.lockBehind}
		if got, _ := requestedText(r); got != tc.want {
			t.Errorf("%s with %q installed: got %q, want %q", tc.spec, tc.resolved, got, tc.want)
		}
	}
}
