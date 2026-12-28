package npm

import (
	"context"
	"strings"
	"testing"
)

func TestHoldForms(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want holdForm
	}{
		{"~5.4.2", tildeHold}, {"~>5.4.2", tildeHold}, {"~1.2", tildeHold}, {"~1", tildeHold},
		{"1.2.x", partialHold}, {"1.x", partialHold}, {"1.2.*", partialHold}, {"1.2", partialHold}, {"1", partialHold}, {"18.X", partialHold},
		{">=3.0.0 <3.3.0", boundedHold}, {"1.2 - 1.4", boundedHold}, {"<4", boundedHold}, {"<=4.1.0", boundedHold},
		{"~1.2.3 || <1.0.0", boundedHold}, {">=1 <2 || >=3 <4", boundedHold},
		{"^18.2.0", noHold}, {"18.2.0", noHold}, {"=18.2.0", noHold}, {">=1.2.3", noHold}, {"*", noHold}, {"x", noHold},
		{"latest", noHold}, {"next", noHold}, {"workspace:*", noHold}, {"git+https://x/y.git", noHold}, {"file:../a", noHold},
		{"^1.0.0 || <0.5.0", noHold}, {">=1.0.0", noHold}, {"", noHold},
	} {
		if got := holdOf(tc.spec); got != tc.want {
			t.Errorf("holdOf(%q) = %v, want %v", tc.spec, got, tc.want)
		}
	}
}

func TestTildeIsNoHoldUnderTildeSavePrefix(t *testing.T) {
	if held("~5.4.2", "~") || held("~1.2", "~") {
		t.Fatal("a tilde the tool writes by default is no hold")
	}
	if !held("~5.4.2", "^") || !held("~5.4.2", "") || !held("5.4.x", "~") || held("^5.4.2", "^") {
		t.Fatal("hold under the default save-prefix")
	}
}

// Load marks holds by the project's save-prefix.
func TestLoadMarksHolds(t *testing.T) {
	manifest := `{"name":"p","dependencies":{"a":"~5.4.2","b":"18.x","c":"^18.2.0","d":">=3.0.0 <3.3.0","e":"3","f":"18.2.0"}}`
	_, p := toolProject(t, "npm", map[string]string{"package.json": manifest})
	want := map[string]bool{"a": true, "b": true, "c": false, "d": true, "e": true, "f": false}
	for _, d := range p.Dependencies {
		if d.Held != want[d.Name] {
			t.Errorf("%s %q Held = %v", d.Name, d.Spec, d.Held)
		}
		if !d.Edit.Supported {
			t.Errorf("%s %q is read-only: %s", d.Name, d.Spec, d.Edit.Reason)
		}
	}
	_, p = toolProject(t, "npm", map[string]string{"package.json": manifest, ".npmrc": "save-prefix=~\n"})
	for _, d := range p.Dependencies {
		if d.Name == "a" && d.Held {
			t.Error("~5.4.2 under save-prefix ~ is a hold")
		}
	}
}

func TestRewriteKeepsTheHoldsForm(t *testing.T) {
	v := Versioning{}
	for _, tc := range []struct{ spec, version, want string }{
		{"~5.4.2", "7.0.2", "~7.0.2"}, {"~5.4.2", "5.4.5", "~5.4.5"},
		{"5.4.x", "7.0.2", "7.0.x"}, {"18.x", "19.3.1", "19.x"}, {"18", "19.3.1", "19"}, {"5.4", "7.0.2", "7.0"},
		{"1.2.*", "2.1.0", "2.1.*"}, {"~1.2", "2.1.0", "~2.1"}, {"5.4.x", "5.4.5", "5.4.x"},
	} {
		if got, ok := v.Rewrite(tc.spec, tc.version); !ok || got != tc.want {
			t.Errorf("Rewrite(%q, %s) = %q %v, want %q", tc.spec, tc.version, got, ok, tc.want)
		}
	}
	for _, spec := range []string{">=3.0.0 <3.3.0", "1.2 - 1.4", "<4"} {
		if got, ok := v.Rewrite(spec, "3.4.0"); ok {
			t.Errorf("Rewrite(%q) = %q, want no form to keep", spec, got)
		}
	}
}

// Past a bounded range the edit says to change the range by hand.
func TestEditRefusesToCrossABoundedRange(t *testing.T) {
	a, p := toolProject(t, "npm", map[string]string{"package.json": `{"name":"p","dependencies":{"prettier":">=3.0.0 <3.3.0","vue":"3"}}`})
	_, err := a.UpdateVersion(context.Background(), nil, p, 0, "3.4.0")
	if err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("err = %v", err)
	}
	up, err := a.UpdateVersion(context.Background(), nil, p, 1, "4.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if got := applied(t, up.Changes)["package.json"]; !strings.Contains(got, `"vue":"4"`) {
		t.Fatalf("package.json = %s", got)
	}
}
