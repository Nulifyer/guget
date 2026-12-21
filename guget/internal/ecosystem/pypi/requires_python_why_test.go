package pypi

import (
	"strings"
	"testing"
)

// The why names the spec it cannot read, or that there is none.
func TestRequiresPythonWhy(t *testing.T) {
	if got := requiresPythonWhy("~=3.9", ">=X.Y"); !strings.Contains(got, "~=3.9") || !strings.Contains(got, ">=X.Y") {
		t.Errorf("got %q", got)
	}
	if got := requiresPythonWhy(" ", ">=X.Y"); got != "the project sets no requires-python" {
		t.Errorf("got %q", got)
	}
}
