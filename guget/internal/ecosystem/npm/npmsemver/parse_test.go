package npmsemver

import (
	"reflect"
	"regexp"
	"testing"
)

// strictRe is node-semver's FULL, which parseStrict reads by hand.
var strictRe = regexp.MustCompile(`^` + fullPlain + `$`)

// parseStrict reads what the regular expression it stands in for does.
func FuzzParseStrictAsTheExpression(f *testing.F) {
	for _, s := range []string{
		"1.2.3", "v1.2.3", "vv1.2.3", " 1.2.3 ", "=1.2.3", "01.2.3", "1.02.3", "1.2.03", "0.0.0", "1.2", "1.2.3.4", "1..3", "",
		"1.2.3-beta.1", "1.2.3-beta.01", "1.2.3-0", "1.2.3-00", "1.2.3-0a", "1.2.3--", "1.2.3-", "1.2.3-a..b", "1.2.3-a_b", "1.2.3-é",
		"1.2.3+b", "1.2.3+001.-", "1.2.3+", "1.2.3+a+b", "1.2.3-rc.1+b-c.2", "1.2-3.4", "9007199254740991.0.0", "9007199254740992.0.0",
		"99999999999999999999.0.0", "1.2.3\n", "1.2.3\x00",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got, gotErr := parseStrict(s)
		want, wantErr := parseWith(strictRe, s)
		if (gotErr == nil) != (wantErr == nil) || gotErr == nil && !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, %v; the expression reads %+v, %v", s, got, gotErr, want, wantErr)
		}
	})
}
