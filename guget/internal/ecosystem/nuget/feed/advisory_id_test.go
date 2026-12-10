package feed

import "testing"

// NuGet's vulnerability data has no advisory id; the GHSA id comes from
// the advisory URL, written as GitHub writes it.
func TestAdvisoryIDFromURL(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/advisories/GHSA-5crp-9r3c-p9vr":  "GHSA-5crp-9r3c-p9vr",
		"https://github.com/advisories/ghsa-5CRP-9r3c-p9vr/": "GHSA-5crp-9r3c-p9vr",
		"https://github.com/dotnet/announcements/issues/1":   "",
		"https://example.com/GHSA-5crp-9r3c-p9vr-extra":      "",
		"": "",
	} {
		if got := (PackageVulnerability{AdvisoryURL: url}).AdvisoryID(); got != want {
			t.Errorf("AdvisoryID(%q) = %q, want %q", url, got, want)
		}
	}
}
