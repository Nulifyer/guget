package npm

import (
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestDenoReleaseAgeGate(t *testing.T) {
	now := time.Date(2030, 5, 10, 12, 0, 0, 0, time.UTC)
	original := timeNow
	timeNow = func() time.Time { return now }
	t.Cleanup(func() { timeNow = original })
	const day = 24 * time.Hour
	for _, tc := range []struct {
		name, npmrc, config string
		want                time.Duration
		byDefault           bool
		exclude             []string
	}{
		{name: "default", want: day, byDefault: true},
		{name: "npmrc", npmrc: "min-release-age=3\n", want: 3 * day},
		{name: "npmrc off", npmrc: "min-release-age=0\n", want: 0},
		{name: "deno.json beats npmrc", npmrc: "min-release-age=3\n", config: `{"minimumDependencyAge": 60}`, want: time.Hour},
		{name: "null", config: `{"minimumDependencyAge": null}`, want: day, byDefault: true},
		{name: "false", config: `{"minimumDependencyAge": false}`, want: 0},
		{name: "zero", config: `{"minimumDependencyAge": 0}`, want: 0},
		{name: "minutes in a string", config: `{"minimumDependencyAge": "120"}`, want: 2 * time.Hour},
		{name: "duration", config: `{"minimumDependencyAge": "P2DT6H"}`, want: 54 * time.Hour},
		{name: "date", config: `{"minimumDependencyAge": "2030-05-09"}`, want: 36 * time.Hour},
		{name: "time", config: `{"minimumDependencyAge": "2030-05-10T11:00:00Z"}`, want: time.Hour},
		{name: "exclude alone", config: `{"minimumDependencyAge": {"exclude": ["npm:a", "jsr:@b/c", "npm:@d/*"]}}`, want: day, byDefault: true, exclude: []string{"a", "@d/*"}},
		{name: "comments", config: "{\n// two hours\n\"minimumDependencyAge\": {\"age\": 120,},\n}", want: 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{"deno.lock": "{}", "member/package.json": "{}"}
			if tc.npmrc != "" {
				files[".npmrc"] = tc.npmrc
			}
			if tc.config != "" {
				files["deno.json"] = tc.config
			}
			writeFiles(t, root, files)
			c := newRegistryClient(Options{Home: t.TempDir(), Env: envMap(nil)})
			for _, dir := range []string{root, filepath.Join(root, "member")} {
				gate := c.config(dir, flavorDeno).gate
				if gate.min != tc.want || gate.byDefault != "" != tc.byDefault || !slices.Equal(gate.exclude, tc.exclude) {
					t.Errorf("gate = %+v, want %v, by default %v, excluding %q", gate, tc.want, tc.byDefault, tc.exclude)
				}
			}
		})
	}
	// The gate is deno's alone.
	if got := newRegistryClient(Options{Home: t.TempDir(), Env: envMap(nil)}).config(t.TempDir(), flavorNPM).gate.min; got != 0 {
		t.Errorf("npm waits %v", got)
	}
}
