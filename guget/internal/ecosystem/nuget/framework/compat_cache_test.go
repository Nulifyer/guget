package framework

import (
	"sync"
	"testing"

	"github.com/nulifyer/guget/internal/set"
)

// A package version as a registry lists it, against a project's targets:
// the check the assessment makes for every version of every package.
func BenchmarkCompatibilityFor(b *testing.B) {
	var frameworks []TargetFramework
	for _, raw := range []string{".NETFramework4.6.2", ".NETStandard2.0", ".NETStandard2.1", "net6.0", "net8.0", "net9.0", "net10.0"} {
		frameworks = append(frameworks, ParsePackageFramework(raw))
	}
	targets := set.New[TargetFramework]()
	targets.Add(ParseTargetFramework("net10.0"))
	targets.Add(ParseTargetFramework("net10.0-android"))
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if CompatibilityFor(frameworks[:3], targets) != FrameworkCompatible {
				b.Fatal("incompatible")
			}
		}
	})
}

// The cache answers as the uncached check does, from many goroutines at
// once, and publishes its answers once they are asked for again.
func TestCompatibilityCacheAnswersAsTheCheck(t *testing.T) {
	var frameworks []TargetFramework
	for _, raw := range []string{"net462", "netstandard2.0", "netstandard2.1", "net6.0", "net8.0", "net8.0-windows10.0.19041", "net10.0-android", "monoandroid10", "portable-net45+win8", "netcoreapp3.1", "uap10.0", "any", "unsupported-thing"} {
		frameworks = append(frameworks, ParseTargetFramework(raw), ParsePackageFramework(raw))
	}
	p := &compatibilityProvider{}
	want := map[[2]TargetFramework]bool{}
	for _, a := range frameworks {
		for _, b := range frameworks {
			want[[2]TargetFramework{a, b}] = p.isCompatibleCore(a, b)
		}
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 3 {
				for key, answer := range want {
					if got := p.isCompatible(key[0], key[1]); got != answer {
						t.Errorf("%s with %s: %v, want %v", key[0], key[1], got, answer)
					}
				}
			}
		})
	}
	wg.Wait()
	published := p.published.Load()
	if published == nil || len(*published) == 0 {
		t.Fatal("no answer was published")
	}
	// The portable checks ask about the frameworks a profile expands to,
	// so the cache holds pairs the test did not ask about too.
	for key, answer := range *published {
		if answer != (&compatibilityProvider{}).isCompatibleCore(key[0], key[1]) {
			t.Fatalf("published %v for %s with %s", answer, key[0], key[1])
		}
	}
}
