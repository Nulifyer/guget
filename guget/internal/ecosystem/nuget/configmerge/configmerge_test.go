package configmerge

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRecorded compares each case of testdata with what NuGet makes of it
// (TestRecord), byte for byte but for the line endings: NuGet writes those of
// the system, and this package those of the file.
func TestRecorded(t *testing.T) {
	targets, err := filepath.Glob("testdata/*/target.xml")
	if err != nil || len(targets) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, target := range targets {
		dir := filepath.Dir(target)
		t.Run(filepath.Base(dir), func(t *testing.T) {
			read := func(name string) []byte {
				data, err := os.ReadFile(filepath.Join(dir, name+".xml"))
				if err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				return data
			}
			before := read("target")
			var got []byte
			var err error
			if part := read("merge"); part != nil {
				got, err = Merge(before, part)
			} else if part := read("except"); part != nil {
				var others [][]byte
				if other := read("other"); other != nil {
					others = append(others, other)
				}
				got, err = Remove(before, part, others)
			} else if to, readErr := os.ReadFile(filepath.Join(dir, "redirect.txt")); readErr == nil {
				var a Assembly
				if _, err := fmt.Sscan(string(to), &a.Name, &a.Version, &a.Culture, &a.Token); err != nil {
					t.Fatal(err)
				}
				var found bool
				if got, found, err = Redirect(before, a); !found {
					t.Error("no redirect found")
				}
			} else {
				got, err = Transform(before, read("xdt"))
			}
			if err != nil {
				t.Fatal(err)
			}
			crlf := bytes.Contains(before, []byte("\r\n"))
			if crlf && bytes.Count(got, []byte("\n")) != bytes.Count(got, []byte("\r\n")) {
				t.Errorf("mixed line endings: %q", got)
			}
			lines := func(data []byte) string { return strings.ReplaceAll(string(data), "\r\n", "\n") }
			if want := lines(read("want")); lines(got) != want {
				t.Errorf("got\n%s\nNuGet\n%s", got, want)
			}
		})
	}
}

// The lines of a comment in a file with CRLF end as Visual Studio leaves them:
// in CRLF, but in LF after an XDT transform (the samples 05-ef-web and
// 18-ef-uninstall-web).
func TestCommentLines(t *testing.T) {
	const before = "<c>\r\n  <!-- a\r\n b -->\r\n  <d />\r\n</c>"
	merged, err := Merge([]byte(before), []byte("<c><e /></c>"))
	if err != nil || !strings.Contains(string(merged), "<!-- a\r\n b -->\r\n") {
		t.Errorf("%v: %q", err, merged)
	}
	transformed, err := Transform([]byte(before), []byte(`<c xmlns:xdt="http://schemas.microsoft.com/XML-Document-Transform"><e xdt:Transform="Insert" /></c>`))
	if err != nil || !strings.Contains(string(transformed), "<!-- a\n b -->\r\n") {
		t.Errorf("%v: %q", err, transformed)
	}
}

// What this package does not do as NuGet does is refused.
func TestRefused(t *testing.T) {
	xdt := func(body string) string {
		return `<c xmlns:xdt="http://schemas.microsoft.com/XML-Document-Transform">` + body + `</c>`
	}
	many := "<c><s>" + strings.Repeat(`<a k="1" />`, 17) + "</s></c>"
	for _, c := range []struct{ name, target, part, want string }{
		{"doctype", "<!DOCTYPE c><c />", "<c />", "DOCTYPE"},
		{"cdata", "<c><![CDATA[a]]></c>", "<c />", "CDATA"},
		{"encoding", `<?xml version="1.0" encoding="utf-16"?><c />`, "<c />", "utf-16"},
		{"root", "<d />", "<c />", "its root is d"},
		{"line break", "<c a=\"1\n2\" />", "<c />", "line break"},
		{"alike", many, `<c><s><a k="1"><b /></a></s></c>`, "17 elements a"},
		{"SetAttributes", "<c><a /></c>", xdt(`<a k="1" xdt:Transform="SetAttributes" />`), "the transform SetAttributes"},
		{"XPath", "<c><a /></c>", xdt(`<a xdt:Transform="Remove" xdt:Locator="XPath(//a)" />`), "the locator XPath(//a)"},
		{"Import", "<c><a /></c>", xdt(`<xdt:Import path="a.dll" namespace="A" />`), "xdt:Import"},
		{"no parent", "<c />", xdt(`<a><b xdt:Transform="Insert" /></a>`), "it has no a for a b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			edit := Merge
			if strings.Contains(c.part, "xdt") {
				edit = Transform
			}
			if out, err := edit([]byte(c.target), []byte(c.part)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("%v, want %q\n%s", err, c.want, out)
			}
		})
	}
}

// Only a redirect of the assembly itself moves. Not compared with Visual
// Studio.
func TestRedirectLeaves(t *testing.T) {
	json := Assembly{Name: "Newtonsoft.Json", Version: "13.0.0.0", Culture: "neutral", Token: "30ad4fe6b2a6aeed"}
	entry := func(identity, redirect string) string {
		return `<dependentAssembly><assemblyIdentity ` + identity + ` />` + redirect + `</dependentAssembly>`
	}
	const own, old = `name="newtonsoft.json" publicKeyToken="30AD4FE6B2A6AEED"`, `<bindingRedirect oldVersion="0.0.0.0-12.0.0.0" newVersion="12.0.0.0" />`
	for _, c := range []struct {
		name, body     string
		found, changed bool
	}{
		{"its own", entry(own, old), true, true},
		{"at the version", entry(own, `<bindingRedirect oldVersion="1.0.0.0-13.0.0.0" newVersion="13.0.0.0" />`), true, false},
		{"another name", entry(`name="Other" publicKeyToken="30ad4fe6b2a6aeed"`, old), false, false},
		{"another key", entry(`name="Newtonsoft.Json" publicKeyToken="b77a5c561934e089"`, old), false, false},
		{"another culture", entry(own+` culture="de"`, old), false, false},
		{"one processor", entry(own+` processorArchitecture="x86"`, old), false, false},
		{"twice", entry(own, old) + entry(own, old), false, false},
		{"no redirect", entry(own, ""), false, false},
		{"none", "", false, false},
	} {
		before := []byte(`<configuration><runtime><assemblyBinding xmlns="` + bindingSpace + `">` + c.body + `</assemblyBinding></runtime></configuration>`)
		after, found, err := Redirect(before, json)
		if err != nil || found != c.found || bytes.Equal(before, after) == c.changed || c.changed && !strings.Contains(string(after), `oldVersion="0.0.0.0-13.0.0.0" newVersion="13.0.0.0"`) {
			t.Errorf("%s: found %v, %v\n%s", c.name, found, err, after)
		}
	}
}
