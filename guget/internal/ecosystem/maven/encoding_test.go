package maven

import (
	"context"
	"github.com/nulifyer/guget/internal/ecosystem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/osv"
)

func TestParseMetadataEncodings(t *testing.T) {
	body := "<metadata><groupId>g</groupId><versioning><versions>\n<version>1.0</version>\n<version> 2.0 </version></versions></versioning></metadata>"
	for _, prolog := range []string{
		// The Gradle Plugin Portal's prolog, exactly.
		"<?xml version='1.0' encoding='US-ASCII'?>",
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<?xml version="1.0" encoding="ISO-8859-1"?>`,
		`<?xml version="1.0" encoding="latin1"?>`,
		`<?xml version="1.0" encoding="windows-1252"?>`,
		`<?xml version="1.0"?>`,
		"",
	} {
		got, err := parseMetadata([]byte(prolog + "\n" + body))
		if err != nil || !slices.Equal(got, []string{"1.0", "2.0"}) {
			t.Errorf("%s: versions %v, err %v", prolog, got, err)
		}
	}
	if _, err := parseMetadata([]byte(`<?xml version="1.0" encoding="EBCDIC-US"?><metadata/>`)); err == nil {
		t.Error("an unsupported encoding parsed")
	}
}

func TestAssessReadsPluginPortalMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/portal/org/springframework/boot/org.springframework.boot.gradle.plugin/maven-metadata.xml" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		w.Write([]byte("<?xml version='1.0' encoding='US-ASCII'?>\n<metadata>\n  <groupId>org.springframework.boot</groupId>\n" +
			"  <artifactId>org.springframework.boot.gradle.plugin</artifactId>\n  <versioning>\n    <latest>3.3.0</latest>\n" +
			"    <versions>\n      <version>3.2.2</version>\n      <version>3.3.0</version>\n    </versions>\n  </versioning>\n</metadata>\n"))
	}))
	defer srv.Close()
	a := New(Options{
		HTTP: srv.Client(), Central: srv.URL + "/central/", PluginPortal: srv.URL + "/portal/",
		OSV: osv.New(osv.Options{HTTP: srv.Client(), API: srv.URL + "/osv/"}),
	})
	projects := loadTree(t, a, writeTree(t, map[string]string{
		"build.gradle.kts": `plugins { id("org.springframework.boot") version "3.2.2" }`,
	}))
	got := ecosystem.AssessAll(context.Background(), a, projects)[0][0]
	if got.Err != "" || latestFor(got) != "3.3.0" {
		t.Errorf("assessment = %+v", got)
	}
}

func TestSingleByteEncodedPOM(t *testing.T) {
	// "Andrés" in Latin-1 (é = 0xE9) and "€" in Windows-1252 (0x80): not
	// UTF-8, so a raw parse would fail; the edit must keep those bytes.
	latin1 := "<?xml version=\"1.0\" encoding=\"ISO-8859-1\"?>\n<project>\n  <!-- maintained by Andr\xe9s -->\n" +
		"  <name>Caf\xe9</name>\n  <artifactId>latin</artifactId>\n" +
		"  <dependencies><dependency><groupId>g</groupId><artifactId>a</artifactId><version>1.0</version></dependency></dependencies>\n</project>\n"
	cp1252 := "<?xml version='1.0' encoding='windows-1252'?>\n<project>\n  <description>costs \x80 5 \x93quoted\x94</description>\n" +
		"  <artifactId>cp</artifactId>\n  <properties><b.version>2.0</b.version></properties>\n" +
		"  <dependencies><dependency><groupId>g</groupId><artifactId>b</artifactId><version>${b.version}</version></dependency></dependencies>\n</project>\n"
	root := writeTree(t, map[string]string{"latin/pom.xml": latin1, "cp/pom.xml": cp1252})
	a := New(Options{})
	projects := loadTree(t, a, root)
	for _, tc := range []struct {
		project, dep, version, file, old, new string
	}{
		{"latin", "g:a", "1.1", "latin/pom.xml", "<version>1.0</version>", "<version>1.1</version>"},
		{"cp", "g:b", "2.1", "cp/pom.xml", "<b.version>2.0</b.version>", "<b.version>2.1</b.version>"},
	} {
		p := findProject(t, projects, tc.project)
		d := findDep(t, p, tc.dep, "")
		if !d.Edit.Supported {
			t.Fatalf("%s: %+v", tc.dep, d)
		}
		change, err := manifestChange(a.UpdateVersion(context.Background(), nil, p, depIndex(t, p, tc.dep), tc.version))
		if err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadFile(filepath.Join(root, tc.file))
		if want := strings.Replace(string(before), tc.old, tc.new, 1); string(change.After) != want {
			t.Errorf("%s: After = %q", tc.file, change.After)
		}
	}
}
