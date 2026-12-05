package npm

import (
	"encoding/json"
	"testing"
)

// recommended follows npm outdated's Latest column: the latest tag, unless
// that version is deprecated, when npm picks the highest version that is
// not.
func TestRecommendedSkipsADeprecatedLatestTag(t *testing.T) {
	deprecated := json.RawMessage(`"broken, use 1.1.0"`)
	doc := func(latest string, deprecatedVersions ...string) *packument {
		d := &packument{
			DistTags: map[string]string{"latest": latest},
			Versions: map[string]packumentVersion{"1.0.0": {}, "1.1.0": {}, "1.2.0": {}, "2.0.0-beta.1": {}},
		}
		for _, v := range deprecatedVersions {
			d.Versions[v] = packumentVersion{Deprecated: deprecated}
		}
		return d
	}
	tests := []struct {
		name string
		doc  *packument
		want string
	}{
		{"the tag", doc("1.2.0"), "1.2.0"},
		{"a tag below the highest", doc("1.1.0"), "1.1.0"},
		{"a deprecated tag", doc("1.2.0", "1.2.0"), "1.1.0"},
		{"a deprecated tag below a live version", doc("1.1.0", "1.1.0"), "1.2.0"},
		{"every version deprecated", doc("1.2.0", "1.0.0", "1.1.0", "1.2.0"), "1.2.0"},
		{"a tag naming no version", doc("9.9.9"), ""},
		{"no tag", doc(""), ""},
	}
	for _, tt := range tests {
		if got := recommended(tt.doc); got != tt.want {
			t.Errorf("%s: recommended = %q, want %q", tt.name, got, tt.want)
		}
	}
}
