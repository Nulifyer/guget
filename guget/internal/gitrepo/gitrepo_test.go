package gitrepo

import (
	"crypto/sha1"
	"encoding/binary"
	"errors"
	"runtime"
	"slices"
	"testing"
)

type testEntry struct {
	name     string
	mode     uint32
	extended uint16
}

// buildIndex writes an index file the way git lays one out, with SHA-1
// hashes.
func buildIndex(version uint32, entries []testEntry, extensions ...[]byte) []byte {
	const hashSize = 20
	data := []byte("DIRC")
	data = binary.BigEndian.AppendUint32(data, version)
	data = binary.BigEndian.AppendUint32(data, uint32(len(entries)))
	previous := ""
	for _, e := range entries {
		start := len(data)
		data = append(data, make([]byte, 40+hashSize)...)
		mode := e.mode
		if mode == 0 {
			mode = 0o100644
		}
		binary.BigEndian.PutUint32(data[start+24:], mode)
		flags := uint16(min(len(e.name), ceNameMask))
		if e.extended != 0 {
			flags |= ceExtended
		}
		data = binary.BigEndian.AppendUint16(data, flags)
		if e.extended != 0 {
			data = binary.BigEndian.AppendUint16(data, e.extended)
		}
		if version == 4 {
			common := 0
			for common < len(previous) && common < len(e.name) && previous[common] == e.name[common] {
				common++
			}
			data = appendVarint(data, uint64(len(previous)-common))
			data = append(data, e.name[common:]...)
			data = append(data, 0)
			previous = e.name
			continue
		}
		data = append(data, e.name...)
		size := (len(data) - start + 8) &^ 7
		data = append(data, make([]byte, size-(len(data)-start))...)
	}
	for _, ext := range extensions {
		data = append(data, ext...)
	}
	sum := sha1.Sum(data)
	return append(data, sum[:]...)
}

// appendVarint is git's encode_varint.
func appendVarint(data []byte, value uint64) []byte {
	var buf [16]byte
	pos := len(buf) - 1
	buf[pos] = byte(value & 127)
	for value >>= 7; value != 0; value >>= 7 {
		value--
		pos--
		buf[pos] = 128 | byte(value&127)
	}
	return append(data, buf[pos:]...)
}

func extension(signature string, body []byte) []byte {
	ext := []byte(signature)
	ext = binary.BigEndian.AppendUint32(ext, uint32(len(body)))
	return append(ext, body...)
}

func TestParseIndexVersions(t *testing.T) {
	long := "dir/" + string(slices.Repeat([]byte("x"), 5000))
	entries := []testEntry{
		{name: "a.txt"},
		{name: "dir/b.txt"},
		{name: "dir/bc.txt", extended: 0x4000},
		{name: "dir/sub/c.txt", extended: 0x2000},
		{name: long},
		{name: "submodule", mode: 0o160000},
		{name: "z"},
	}
	for _, version := range []uint32{2, 3, 4} {
		list := entries
		if version == 2 {
			list = slices.DeleteFunc(slices.Clone(entries), func(e testEntry) bool { return e.extended != 0 })
		}
		idx, err := parseIndex(buildIndex(version, list, extension("TREE", []byte("ignored"))), 20)
		if err != nil {
			t.Fatalf("v%d: %v", version, err)
		}
		var want []string
		for _, e := range list {
			want = append(want, e.name)
		}
		if !slices.Equal(idx.names, want) {
			t.Fatalf("v%d names = %q", version, idx.names)
		}
	}
}

func TestParseIndexRejectsWhatGitWouldNotRead(t *testing.T) {
	cases := map[string][]byte{
		"version 5":               buildIndex(5, []testEntry{{name: "a"}}),
		"extended flags in v2":    buildIndex(2, []testEntry{{name: "a", extended: 0x4000}}),
		"unknown extended flag":   buildIndex(3, []testEntry{{name: "a", extended: 0x8000}}),
		"sparse directory":        buildIndex(3, []testEntry{{name: "dir/", mode: 0o040000, extended: 0x4000}}),
		"sparse index":            buildIndex(2, []testEntry{{name: "a"}}, extension("sdir", nil)),
		"unknown required ext":    buildIndex(2, []testEntry{{name: "a"}}, extension("abcd", nil)),
		"truncated":               buildIndex(2, []testEntry{{name: "a"}})[:30],
		"not an index":            []byte("not an index file at all, really not"),
		"count past end of file":  func() []byte { d := buildIndex(2, nil); binary.BigEndian.PutUint32(d[8:], 1000); return d }(),
		"truncated link":          buildIndex(2, nil, extension("link", []byte{1, 2, 3})),
		"v4 strip past the name":  func() []byte { d := buildIndex(4, []testEntry{{name: "a"}}); d[12+62] = 5; return d }(),
		"name without terminator": func() []byte { d := buildIndex(2, []testEntry{{name: "abcdefg"}}); d[12+62+7] = 'x'; return d }(),
	}
	for name, data := range cases {
		if _, err := parseIndex(data, 20); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
	// Optional extensions git doesn't know are skipped, as git does.
	if _, err := parseIndex(buildIndex(2, []testEntry{{name: "a"}}, extension("ZZZZ", []byte("x"))), 20); err != nil {
		t.Fatalf("unknown optional extension: %v", err)
	}
}

func TestReadEWAH(t *testing.T) {
	// One marker word with a run of one all-ones word and one literal word.
	var data []byte
	data = binary.BigEndian.AppendUint32(data, 130)
	data = binary.BigEndian.AppendUint32(data, 2)
	data = binary.BigEndian.AppendUint64(data, 1|1<<1|1<<33)
	data = binary.BigEndian.AppendUint64(data, 1<<0|1<<5)
	data = binary.BigEndian.AppendUint32(data, 0)
	set, n, err := readEWAH(data)
	if err != nil || n != len(data) {
		t.Fatalf("n = %d, err = %v", n, err)
	}
	if len(set) != 66 || set[0] != 0 || set[63] != 63 || set[64] != 64 || set[65] != 69 {
		t.Fatalf("set = %v", set)
	}
	if _, _, err := readEWAH(data[:20]); err == nil {
		t.Fatal("a truncated bitmap must fail")
	}
}

func TestMergeSplitIndex(t *testing.T) {
	base := &index{names: []string{"a", "b", "c"}}
	split := &index{names: []string{"", "d"}, deleted: []int{1}, replaced: []int{0}}
	got, err := split.merge(base)
	if err != nil || !slices.Equal(got, []string{"a", "c", "d"}) {
		t.Fatalf("merge = %q, %v", got, err)
	}
	for name, bad := range map[string]*index{
		"delete past base":      {deleted: []int{3}},
		"replaced and deleted":  {names: []string{""}, deleted: []int{0}, replaced: []int{0}},
		"named replacement":     {names: []string{"x"}, replaced: []int{0}},
		"unnamed addition":      {names: []string{""}},
		"too many replacements": {names: nil, replaced: []int{0}},
		"replacement past base": {names: []string{""}, replaced: []int{7}},
	} {
		if _, err := bad.merge(base); !errors.Is(err, ErrUncertain) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestWildmatch(t *testing.T) {
	for _, tc := range []struct {
		pattern, text string
		fold, want    bool
	}{
		{"**/work/**", "/home/u/work/repo/.git", false, true},
		{"**/work/**", "/home/u/Work/repo/.git", false, false},
		{"**/work/**", "/home/u/Work/repo/.git", true, true},
		{"/home/*/.git", "/home/u/.git", false, true},
		{"/home/*/.git", "/home/u/x/.git", false, false},
		{"/home/**/.git", "/home/u/x/.git", false, true},
		{"/home/**/.git", "/home/.git", false, true},
		{"/a/b?d", "/a/bcd", false, true},
		{"/a/b?d", "/a/b/d", false, false},
		{"feature/**", "feature/x/y", false, true},
		{"feature/*", "feature/x/y", false, false},
		{"ma*", "main", false, true},
		{"m\\*n", "m*n", false, true},
		{"m\\*n", "main", false, false},
		{"**", "anything/at/all", false, true},
		{"a**b", "a/x/b", false, false},
		{"a**b", "axxb", false, true},
	} {
		if got := wildmatch(tc.pattern, tc.text, true, tc.fold); got != tc.want {
			t.Errorf("wildmatch(%q, %q, fold %v) = %v", tc.pattern, tc.text, tc.fold, got)
		}
	}
}

func TestParseBool(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		value    *string
		want, ok bool
	}{
		{nil, true, true}, {str(""), false, true}, {str("TRUE"), true, true}, {str("off"), false, true},
		{str("1"), true, true}, {str("0"), false, true}, {str("2k"), true, true}, {str("-1"), true, true},
		{str("maybe"), false, false}, {str("0x1"), false, false},
	} {
		if got, ok := parseBool(tc.value); got != tc.want || ok != tc.ok {
			t.Errorf("parseBool(%v) = %v, %v", tc.value, got, ok)
		}
	}
}

func TestKnownSystemConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		read, possible, ok := knownSystemConfig(`C:\Program Files\Git\cmd\git.exe`)
		if !ok || !slices.Equal(read, []string{`C:\Program Files\Git\etc\gitconfig`}) || len(possible) == 0 {
			t.Fatalf("Git for Windows = %q, %q, %v", read, possible, ok)
		}
		return
	}
	read, _, ok := knownSystemConfig("/opt/homebrew/Cellar/git/2.50.0/bin/git")
	if !ok || !slices.Equal(read, []string{"/opt/homebrew/etc/gitconfig"}) {
		t.Fatalf("Homebrew = %q, %v", read, ok)
	}
	if _, _, ok := knownSystemConfig("/opt/custom/bin/git"); ok {
		t.Fatal("an unknown install must be left to git")
	}
	if runtime.GOOS == "linux" {
		read, possible, ok := knownSystemConfig("/usr/bin/git")
		if !ok || !slices.Equal(read, []string{"/etc/gitconfig"}) || possible != nil {
			t.Fatalf("distribution git = %q, %q, %v", read, possible, ok)
		}
	}
}
