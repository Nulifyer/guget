package main

import "testing"

func TestTruncateNameKeepsTheDistinguishingTail(t *testing.T) {
	for _, tc := range []struct {
		name  string
		width int
		want  string
	}{
		{"github.com/dop251/goja", 30, "github.com/dop251/goja"},
		{"github.com/dop251/goja_nodejs", 20, "…/dop251/goja_nodejs"},
		{"github.com/dop251/goja_nodejs", 15, "…/goja_nodejs"},
		{"github.com/dop251/goja", 20, "…/dop251/goja"},
		{"org.springframework.boot:spring-boot-starter-web", 30, "….boot:spring-boot-starter-web"},
		{"org.springframework.boot:spring-boot-starter-web", 26, "…:spring-boot-starter-web"},
		{"org.springframework.boot:spring-boot-starter-actuator", 21, "spring-bo...-actuator"},
		{"org.springframework.boot:spring-boot-maven-plugin", 14, "spring-boot-m…"},
		{"io.spring.dependency-management", 20, "dependenc...nagement"},
		{"a-very-long-package-name-without-separators", 20, "a-very-lo...eparators"[:20]},
	} {
		got := truncateName(tc.name, tc.width)
		if tc.name == "a-very-long-package-name-without-separators" {
			if len([]rune(got)) > tc.width {
				t.Errorf("truncateName(%q, %d) = %q, too wide", tc.name, tc.width, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("truncateName(%q, %d) = %q, want %q", tc.name, tc.width, got, tc.want)
		}
	}
}

func TestShortVersionAbbreviatesPseudoVersions(t *testing.T) {
	for in, want := range map[string]string{
		"v0.0.0-20240102150405-abcdef123456":              "v0.0.0-20240102…",
		"v1.2.4-0.20240102150405-abcdef123456":            "v1.2.4-20240102…",
		"v1.3.0-beta.0.20240102150405-abcdef123456":       "v1.3.0-beta-20240102…",
		"v2.0.0-20240102150405-abcdef123456+incompatible": "v2.0.0-20240102…",
		"v1.2.3":   "v1.2.3",
		"^18.2.0":  "^18.2.0",
		"1.0.0-rc": "1.0.0-rc",
	} {
		if got := shortVersion(in); got != want {
			t.Errorf("shortVersion(%q) = %q, want %q", in, got, want)
		}
	}
}
