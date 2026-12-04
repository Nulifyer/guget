package main

import (
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/model"
	text "github.com/nulifyer/guget/internal/ui/text"
)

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

// The Package column breaks a name at / or : only when it has one; a dotted
// name, NuGet's or another ecosystem's, keeps its start as NuGet's always
// did.
func TestPackageColumnTruncatesOnlySlashAndColonNamesFromTheTail(t *testing.T) {
	for _, tc := range []struct {
		name string
		want string
	}{
		{"github.com/dop251/goja_nodejs", "…/goja_nodejs"},
		{"org.springframework:core", "…:core"},
		{"io.spring.dependency-management", "io.spring.depend..."},
		{"Microsoft.Extensions.Logging", "Microsoft.Extens..."},
	} {
		row := &model.Row{Name: tc.name, Dep: ecosystem.Dependency{Name: tc.name, Edit: ecosystem.EditSupport{Supported: true}}}
		if got := strings.TrimSpace(text.Strip(renderNameCell(row, 20, false))); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
