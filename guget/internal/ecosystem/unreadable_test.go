package ecosystem

import (
	"errors"
	"fmt"
	"io/fs"
	"testing"
)

func TestUnreadableWarningNamesThePathOnce(t *testing.T) {
	const path = "/w/badnpm/package.json"
	for _, test := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%s: invalid character '}'", path), "invalid character '}'"},
		{&fs.PathError{Op: "open", Path: path, Err: fs.ErrPermission}, "permission denied"},
		{fmt.Errorf("%s:3: unknown directive: bogus", path), "line 3: unknown directive: bogus"},
		{fmt.Errorf("%s:3:5: unexpected", path), "line 3: unexpected"},
		{fmt.Errorf("failed to parse %s: EOF", path), "EOF"},
		{errors.New("XML syntax error on line 1"), "XML syntax error on line 1"},
	} {
		warning := UnreadableWarning(path, test.err)
		gotPath, reason, ok := UnreadableFile(warning)
		if !ok || gotPath != path || reason != test.want {
			t.Errorf("UnreadableWarning(%v) = %q, parsed (%q, %q, %v), want reason %q", test.err, warning, gotPath, reason, ok, test.want)
		}
	}
	if _, _, ok := UnreadableFile("no npm projects found in this workspace"); ok {
		t.Error("an ordinary warning parsed as unreadable")
	}
}
