package pypi

import "testing"

func TestHeldSpecs(t *testing.T) {
	for spec, want := range map[string]bool{
		"~=1.4.2": true, "~=1.4": true, "==1.4.*": true, "<2": true, "<=1.9": true, ">=1.2,<2": true,
		"~1.2": true, "1.2.*": true, ">=1.2,<2 || ~=3.1": true,
		"==1.2.3": false, ">=1.2": false, "^1.2": false, "===1.2.3": false, "": false, "*": false,
		">=1.2 || <0.5": false, "!=1.3": false,
	} {
		c, err := parseConstraint(spec)
		if err != nil {
			t.Fatalf("%q: %v", spec, err)
		}
		if got := c.held(); got != want {
			t.Errorf("held(%q) = %v, want %v", spec, got, want)
		}
	}
}
