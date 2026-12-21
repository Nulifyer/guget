package bunlock

import (
	"errors"
	"slices"
	"testing"
)

// A bun after the ones compared writes as the newest compared; bun before
// 1.3 and another major are left to bun.
func TestReleasesFollowPackageManager(t *testing.T) {
	for _, c := range []struct {
		pm   string
		want []release
	}{
		{"bun@1.3.4", []release{bun13}},
		{"bun@1.4.0", []release{bun14}},
		{"bun@1.5.2", []release{bun14}},
		{"bun@1.6.0", []release{bun14}},
		{"bun@1.12.1+sha512.abc", []release{bun14}},
		{"bun@1.2.23", nil},
		{"bun@2.0.0", nil},
	} {
		got, err := releases(Input{Root: []byte(`{"packageManager": "` + c.pm + `"}`)}, &Lockfile{Version: 1})
		if c.want == nil {
			if !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s: want a refusal, got %v %v", c.pm, got, err)
			}
			continue
		}
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v %v, want %v", c.pm, got, err, c.want)
		}
	}
}
