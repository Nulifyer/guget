package ecosystem_test

import (
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/cargo"
	"github.com/nulifyer/guget/internal/ecosystem/gomod"
	"github.com/nulifyer/guget/internal/ecosystem/libman"
	"github.com/nulifyer/guget/internal/ecosystem/maven"
	"github.com/nulifyer/guget/internal/ecosystem/npm"
	"github.com/nulifyer/guget/internal/ecosystem/pypi"
)

func TestUpdateType(t *testing.T) {
	for _, tc := range []struct {
		name     string
		v        ecosystem.Versioning
		from, to string
		want     ecosystem.Change
	}{
		{"npm patch", npm.Versioning{}, "1.2.3", "1.2.4", ecosystem.ChangePatch},
		{"npm minor", npm.Versioning{}, "1.2.3", "1.3.0", ecosystem.ChangeMinor},
		{"npm major", npm.Versioning{}, "1.2.3", "2.0.0", ecosystem.ChangeMajor},
		{"npm 0.y minor is major", npm.Versioning{}, "0.2.3", "0.3.0", ecosystem.ChangeMajor},
		{"npm 0.y patch", npm.Versioning{}, "0.2.3", "0.2.9", ecosystem.ChangePatch},
		{"npm 0.0.z is major", npm.Versioning{}, "0.0.3", "0.0.4", ecosystem.ChangeMajor},
		{"npm 0.x to 1.0", npm.Versioning{}, "0.9.0", "1.0.0", ecosystem.ChangeMajor},
		{"npm prerelease to release", npm.Versioning{}, "1.2.0-beta.1", "1.2.0", ecosystem.ChangePatch},
		{"npm prerelease to prerelease", npm.Versioning{}, "2.0.0-rc.1", "2.0.0-rc.2", ecosystem.ChangePatch},
		{"npm downgrade", npm.Versioning{}, "2.0.0", "1.9.0", ecosystem.ChangeMajor},
		{"npm not a version", npm.Versioning{}, "latest", "1.0.0", ecosystem.ChangeUnknown},
		{"libman", npm.ExactVersioning{}, "3.6.0", "3.7.1", ecosystem.ChangeMinor},
		{"cargo minor", cargo.Versioning{}, "1.0.100", "1.1.0", ecosystem.ChangeMinor},
		{"cargo partial", cargo.Versioning{}, "1.2", "1.2.1", ecosystem.ChangePatch},
		{"cargo 0.y", cargo.Versioning{}, "0.4.19", "0.5.0", ecosystem.ChangeMajor},
		{"go patch", gomod.Versioning{}, "v1.2.3", "v1.2.4", ecosystem.ChangePatch},
		{"go incompatible", gomod.Versioning{}, "v2.0.0+incompatible", "v3.1.0+incompatible", ecosystem.ChangeMajor},
		{"go pseudo to release", gomod.Versioning{}, "v1.2.4-0.20230101000000-abcdefabcdef", "v1.2.4", ecosystem.ChangePatch},
		{"go no v", gomod.Versioning{}, "1.2.3", "v1.2.4", ecosystem.ChangeUnknown},
		{"python two parts", pypi.Versioning{}, "2.31", "2.32.1", ecosystem.ChangeMinor},
		{"python rc to final", pypi.Versioning{}, "2.0rc1", "2.0", ecosystem.ChangePatch},
		{"python post release", pypi.Versioning{}, "1.0", "1.0.post1", ecosystem.ChangePatch},
		{"python calendar", pypi.Versioning{}, "2023.7.22", "2024.2.2", ecosystem.ChangeMajor},
		{"maven qualifier", maven.Versioning{}, "31.1-jre", "32.0.0-jre", ecosystem.ChangeMajor},
		{"maven milestone to final", maven.Versioning{}, "2.0-M3", "2.0", ecosystem.ChangePatch},
		{"maven minor", maven.Versioning{}, "5.3.9", "5.4.0", ecosystem.ChangeMinor},
		{"maven range", maven.Versioning{}, "[1.0,2.0)", "1.5", ecosystem.ChangeUnknown},
	} {
		if got := ecosystem.UpdateType(tc.v, tc.from, tc.to); got != tc.want {
			t.Errorf("%s: UpdateType(%q, %q) = %s, want %s", tc.name, tc.from, tc.to, got, tc.want)
		}
	}
}

// TestUpdatePastSpec checks which ecosystems may update past the spec:
// every one but Go, whose require line is a minimum and whose next major
// is another module path.
func TestUpdatePastSpec(t *testing.T) {
	for _, tc := range []struct {
		a    ecosystem.Adapter
		want bool
	}{
		{&npm.Adapter{}, true},
		{&libman.Adapter{}, true},
		{&gomod.Adapter{}, false},
		{&cargo.Adapter{}, true},
		{&pypi.Adapter{}, true},
		{&maven.Adapter{}, true},
	} {
		if got := tc.a.Info().UpdatePastSpec; got != tc.want {
			t.Errorf("%s: UpdatePastSpec = %v, want %v", tc.a.Info().DisplayName, got, tc.want)
		}
	}
}
