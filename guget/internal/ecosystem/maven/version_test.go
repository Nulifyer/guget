package maven

import (
	"slices"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{"1", "1.1", -1},
		{"1.0", "1", 0},
		{"1.0.0", "1", 0},
		{"1.0.0.Final", "1.0.0", 0},
		{"1.0.0.RELEASE", "1.0.0", 0},
		{"1-ga", "1", 0},
		{"1.9", "1.10", -1},
		{"1.0-alpha", "1.0-beta", -1},
		{"1.0-beta", "1.0-milestone", -1},
		{"1.0.0-M3", "1.0.0-RC1", -1},
		{"1.0-rc", "1.0-cr", 0},
		{"1.0-RC1", "1.0-SNAPSHOT", -1},
		{"1.0-SNAPSHOT", "1.0", -1},
		{"1.0", "1.0-sp", -1},
		{"1.0-alpha-2", "1.0-alpha-10", -1},
		{"1.0a1", "1.0-alpha-1", 0},
		{"2.0.0.CR1", "2.0.0.Final", -1},
		{"31.1-jre", "32.1.3-jre", -1},
		{"32.1.3-android", "32.1.3-jre", -1},
		{"1.0.0-alpha01", "1.0.0", -1},
		{"1.9.20-Beta2", "1.9.20-RC", -1},
		{"1.9.20-RC", "1.9.20", -1},
		{"2.16.1", "2.16.0", 1},
		{"20230227", "20231013", -1},
		{"1.0.01", "1.0.1", 0},
		{"1.0-foo", "1.0", 1}, // unknown qualifiers sort after a release
		{"12345678901234567890", "12345678901234567891", -1},
		// Maven 3.9 treats ".X" like "-X" for a qualifier after items.
		{"1.0.sp1", "1.0-sp1", 0},
		{"1.0.sp1", "1.0-SP2", -1},
		{"1.0.x", "1.0-1", -1},
		{"1.0-x1", "1.0.x", 1},
		{"1-1.foo", "1-1-foo", 0},
		{"1-1abc", "1-1.foo", -1},
		// A sub-list is compared whole against nothing (MNG-6964).
		{"1-0.1", "1", 1},
	}
	for _, tt := range tests {
		if got := compareVersions(tt.a, tt.b); got != tt.want {
			t.Errorf("compare(%q, %q) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
		if got := compareVersions(tt.b, tt.a); got != -tt.want {
			t.Errorf("compare(%q, %q) = %d, want %d", tt.b, tt.a, got, -tt.want)
		}
	}
}

func TestSortOrder(t *testing.T) {
	want := []string{"1.0-alpha-1", "1.0-beta-2", "1.0-M1", "1.0-RC1", "1.0-SNAPSHOT", "1.0", "1.0-sp1", "1.0.1", "1.1", "1.10", "2.0.0-M3", "2.0.0"}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortFunc(got, compareVersions)
	if !slices.Equal(got, want) {
		t.Fatalf("sorted = %v\nwant     %v", got, want)
	}
}

func TestIsPrerelease(t *testing.T) {
	pre := []string{"1.0-alpha", "1.0.0-M3", "6.0.0-RC1", "2.0-CR2", "1.0-SNAPSHOT", "1.9.20-Beta2", "1.0.0-alpha01", "3.0.0-preview1", "21-ea", "1.0b2", "2.0.0-dev-123", "1.8.0-RC"}
	stable := []string{"1.0", "1.0.0.Final", "32.1.3-jre", "32.1.3-android", "2.0.0.RELEASE", "1.0-sp1", "5.10.2", "2024.02.00", "1.0-m"}
	for _, v := range pre {
		if !isPrerelease(v) {
			t.Errorf("isPrerelease(%q) = false", v)
		}
	}
	for _, v := range stable {
		if isPrerelease(v) {
			t.Errorf("isPrerelease(%q) = true", v)
		}
	}
}

func TestVersioning(t *testing.T) {
	v := Versioning{}
	for _, tt := range []struct {
		spec, floor string
		rewrite     string // Rewrite(spec, "9.9.9"); empty means 9.9.9
	}{
		{"1.2.3", "1.2.3", ""},
		{"32.1.3-jre", "32.1.3-jre", ""},
		{"1.0.0.Final", "1.0.0.Final", ""},
		{"[1.0,2.0)", "", ""},
		{"1.+", "1", ""},
		{"+", "", ""},
		{"latest.release", "", ""},
		{"RELEASE", "", ""},
		{"${guava.version}", "", ""},
		{"$kotlinVersion", "", ""},
		// A pin is its version, and a rewrite keeps its form.
		{"1.0!!", "1.0", "9.9.9!!"},
		{"[1.0]", "1.0", "[9.9.9]"},
		{"[ 1.0 ]", "1.0", "[9.9.9]"},
		{"[1.0,2.0)!!1.5", "", ""},
		{"", "", ""},
	} {
		if got := v.Floor(tt.spec); got != tt.floor {
			t.Errorf("Floor(%q) = %q, want %q", tt.spec, got, tt.floor)
		}
		want := tt.rewrite
		if want == "" {
			want = "9.9.9"
		}
		if prefixSpec(tt.spec) {
			// A held prefix keeps its form.
			want = "9.+"
		}
		got, ok := v.Rewrite(tt.spec, "9.9.9")
		if ok != (tt.floor != "" || prefixSpec(tt.spec)) || (ok && got != want) {
			t.Errorf("Rewrite(%q) = %q, %v", tt.spec, got, ok)
		}
	}
	if c, ok := v.Compare("1.0", "[1,2)"); ok {
		t.Errorf("Compare with a range = %d, ok", c)
	}
	if c, ok := v.Compare("2.0", "1.9"); !ok || c <= 0 {
		t.Errorf("Compare(2.0, 1.9) = %d, %v", c, ok)
	}
}

func TestVersionReason(t *testing.T) {
	for spec, want := range map[string]string{
		"1.0":            "",
		"[1.0,2.0)":      "version range [1.0,2.0)",
		"1.+":            "",
		"+":              "dynamic version +",
		"latest.release": "dynamic version latest.release",
		"1.0!!":          "",
		"[1.0]":          "",
		"1.+!!":          "strict version 1.+!!",
		"$v-jre":         "version comes from a build script expression",
		"":               "no version declared",
	} {
		if got := versionReason(spec); got != want {
			t.Errorf("versionReason(%q) = %q, want %q", spec, got, want)
		}
	}
}

func TestPinnedSpec(t *testing.T) {
	for spec, want := range map[string]bool{
		"[1.2.3]":     true,
		"[ 1.2.3 ]":   true,
		"1.2.3!!":     true,
		"1.2.3":       false,
		"[1.0,2.0)":   false,
		"[1.0,)":      false,
		"[1.0,2.0)!!": false,
		"1.+!!":       false,
		"${v}!!":      false,
		"":            false,
	} {
		if got := pinnedSpec(spec); got != want {
			t.Errorf("pinnedSpec(%q) = %v, want %v", spec, got, want)
		}
	}
}

func TestLoadMarksExactPins(t *testing.T) {
	a, _ := newTestAdapter(t, &fakeRepos{t: t, hits: map[string]int{}, versions: map[string][]string{}, statuses: map[string][]int{}})
	root := writeTree(t, map[string]string{
		"pom.xml": `<project><groupId>g</groupId><artifactId>app</artifactId><version>1</version><dependencies>
  <dependency><groupId>com.example</groupId><artifactId>pinned</artifactId><version>[1.2.3]</version></dependency>
  <dependency><groupId>com.example</groupId><artifactId>ranged</artifactId><version>[1.0,2.0)</version></dependency>
  <dependency><groupId>com.example</groupId><artifactId>plain</artifactId><version>1.2.3</version></dependency>
</dependencies></project>`,
		"gradle-app/build.gradle": "dependencies {\n    implementation 'com.example:strict:1.2.3!!'\n    implementation 'com.example:loose:1.2.3'\n}\n",
	})
	pinned := map[string]bool{}
	for _, p := range loadTree(t, a, root) {
		for _, d := range p.Dependencies {
			pinned[d.Name] = d.Pinned
		}
	}
	want := map[string]bool{"com.example:pinned": true, "com.example:ranged": false, "com.example:plain": false, "com.example:strict": true, "com.example:loose": false}
	for name, w := range want {
		if got, ok := pinned[name]; !ok || got != w {
			t.Errorf("%s: Pinned = %v (loaded %v), want %v", name, got, ok, w)
		}
	}
}

func TestHeldSpecs(t *testing.T) {
	for spec, want := range map[string]bool{
		"1.2.+": true, "1.+": true, "[1.0,2.0)": true, "(,2.0)": true, "[1.0,2.0),[3.0,4.0)": true,
		"1.2.3": false, "+": false, "[1.0,)": false, "[1.2.3]": false, "1.2.3!!": false, "latest.release": false, "(,1.0],[1.2,)": false,
	} {
		if got := heldSpec(spec); got != want {
			t.Errorf("heldSpec(%q) = %v, want %v", spec, got, want)
		}
	}
	if got, ok := (Versioning{}).Rewrite("1.2.+", "2.1.0"); !ok || got != "2.1.+" {
		t.Errorf("Rewrite(1.2.+) = %q %v", got, ok)
	}
}
