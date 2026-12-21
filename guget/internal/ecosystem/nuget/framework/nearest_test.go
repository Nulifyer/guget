package framework

import "testing"

// Nearest picks the dependency group restore reads for a framework.
func TestNearestPicksRestoresGroup(t *testing.T) {
	for _, c := range []struct {
		target string
		groups []string
		want   int
	}{
		{"net8.0", []string{"netstandard2.0", "net6.0", "net462"}, 1},
		{"net8.0", []string{"netstandard2.0", "netstandard2.1"}, 1},
		{"net8.0", []string{"", "netstandard2.0"}, 1},
		{"net8.0", []string{""}, 0},
		{"net8.0", []string{"net462"}, -1},
		{"netstandard2.0", []string{"netstandard1.3", "netstandard2.1", "net8.0"}, 0},
		{"net472", []string{"netstandard2.0", "net461"}, 1},
		{"net11.0", []string{"net8.0", "net10.0", "netstandard2.0"}, 1},
	} {
		var candidates []TargetFramework
		for _, g := range c.groups {
			candidates = append(candidates, ParsePackageFramework(g))
		}
		got, err := Nearest(ParseTargetFramework(c.target).Restored(), candidates)
		if err != nil || got != c.want {
			t.Errorf("Nearest(%s, %v) = %d, %v; want %d", c.target, c.groups, got, err, c.want)
		}
	}
}

// With no compatible group, a .NET Core or .NET Standard 2.0+ framework
// takes the .NET Framework one restore falls back to.
func TestNearestWithFallbackTakesTheFrameworkGroup(t *testing.T) {
	candidates := []TargetFramework{ParsePackageFramework("net45"), ParsePackageFramework("net461")}
	got, err := NearestWithFallback(ParseTargetFramework("net8.0"), candidates)
	if err != nil || got != 1 {
		t.Fatalf("NearestWithFallback = %d, %v; want the net461 group", got, err)
	}
}
