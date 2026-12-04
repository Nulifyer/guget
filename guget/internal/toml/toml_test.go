package toml

import (
	"reflect"
	"strings"
	"testing"
)

func paths(doc *Doc) []string {
	var out []string
	for _, v := range doc.Values {
		out = append(out, strings.Join(v.Path, "."))
	}
	return out
}

func TestParseFlattensEveryWayOfWritingAKey(t *testing.T) {
	doc, err := Parse([]byte(`
top = 'literal'
a.b = 1
[deps]
serde = { version = "1", features = ["derive"] }
"quoted.key" = "x\tyé"
[deps.tokio]
version = "1.2"
[target.'cfg(unix)'.deps]
libc = "0.2"
[[bin]]
name = "one"
[[bin]]
name = "two"
[empty]
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"top", "a.b",
		"deps.serde.version", "deps.serde.features", "deps.serde.features.[0]",
		"deps.quoted.key",
		"deps.tokio.version",
		"target.cfg(unix).deps.libc",
		"bin.[0].name", "bin.[1].name",
	}
	if got := paths(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("paths = %q\nwant %q", got, want)
	}
	if v, ok := doc.Get("deps", "quoted.key"); !ok || v.Text != "x\tyé" || v.Verbatim() {
		t.Errorf("quoted key = %+v", v)
	}
	if v, _ := doc.Get("deps", "serde", "features"); v.Kind != Array || !reflect.DeepEqual(v.Strings, []string{"derive"}) {
		t.Errorf("features = %+v", v)
	}
	if v, _ := doc.Get("a", "b"); v.Kind != Integer || v.Text != "1" {
		t.Errorf("a.b = %+v", v)
	}
	if !doc.Has("empty") || !doc.Has("target") || doc.Has("missing") {
		t.Error("Has: empty and target are defined, missing is not")
	}
	wantTables := [][]string{{"deps"}, {"deps", "tokio"}, {"target", "cfg(unix)", "deps"}, {"bin", "[0]"}, {"bin", "[1]"}, {"empty"}}
	if !reflect.DeepEqual(doc.Tables, wantTables) {
		t.Errorf("tables = %q", doc.Tables)
	}
}

func TestTablesInsideArraysOfTables(t *testing.T) {
	doc, err := Parse([]byte(`
[[package]]
name = "a"
[package.optional-dependencies]
x = ["one"]
[[package.wheels]]
url = "a1"
[[package.wheels]]
url = "a2"
[[package]]
name = "b"
[[package.wheels]]
url = "b1"
[package.metadata]
k = "v"
`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"package.[0].name",
		"package.[0].optional-dependencies.x", "package.[0].optional-dependencies.x.[0]",
		"package.[0].wheels.[0].url", "package.[0].wheels.[1].url",
		"package.[1].name",
		"package.[1].wheels.[0].url",
		"package.[1].metadata.k",
	}
	if got := paths(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("paths = %q\nwant %q", got, want)
	}
}

func TestParseArraysListEachElement(t *testing.T) {
	doc, err := Parse([]byte(`deps = [
  "a>=1",   # comment
  { name = "b", version = "2" },
  [true, 3.5],
]`))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"deps", "deps.[0]", "deps.[1].name", "deps.[1].version", "deps.[2]", "deps.[2].[0]", "deps.[2].[1]"}
	if got := paths(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("paths = %q\nwant %q", got, want)
	}
	if v, _ := doc.Get("deps"); !reflect.DeepEqual(v.Strings, []string{"a>=1"}) || v.Start != -1 {
		t.Errorf("deps = %+v", v)
	}
	if v, _ := doc.Get("deps", "[2]", "[0]"); !v.Bool() {
		t.Errorf("deps[2][0] = %+v", v)
	}
	if v, _ := doc.Get("deps", "[2]", "[1]"); v.Kind != Float || v.Text != "3.5" {
		t.Errorf("deps[2][1] = %+v", v)
	}
}

func TestStringLocations(t *testing.T) {
	src := "a = \"1.0\"\nb = '1.0'\nc = \"\"\"\n1.0\"\"\"\nd = '''1.0'''\ne = \"\\u0031.0\"\nf = \"\"\"1.\\\n  0\"\"\"\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for key, verbatim := range map[string]bool{"a": true, "b": true, "c": true, "d": true, "e": false, "f": false} {
		v, _ := doc.Get(key)
		if v.Text != "1.0" {
			t.Errorf("%s text = %q", key, v.Text)
		}
		if src[v.Start] != '"' && src[v.Start] != '\'' || src[v.End-1] != src[v.Start] {
			t.Errorf("%s span = %q", key, src[v.Start:v.End])
		}
		if v.Verbatim() != verbatim {
			t.Errorf("%s verbatim = %v", key, v.Verbatim())
		} else if verbatim && src[v.Body:v.Body+len(v.Text)] != "1.0" {
			t.Errorf("%s body = %q", key, src[v.Body:])
		}
		if v.Multiline != (key == "c" || key == "d" || key == "f") {
			t.Errorf("%s multiline = %v", key, v.Multiline)
		}
	}
}

func TestReplaceString(t *testing.T) {
	for _, tt := range []struct{ src, value, want string }{
		{`v = "1.0" # keep`, "2.0.0", `v = "2.0.0" # keep`},
		{`v = '1.0'`, "2.0.0", `v = '2.0.0'`},
		{`v = """1.0"""`, "2.0.0", `v = """2.0.0"""`},
		{"v = '''\n1.0'''", "2.0.0", "v = '''\n2.0.0'''"},
		{`v = "\u0031.0"`, "2.0.0", `v = "2.0.0"`},
		{`v = "1.0"`, `say "hi" \o/`, `v = "say \"hi\" \\o/"`},
		{`v = '1.0'`, "it's", `v = "it's"`},
		{`v = '1.0'`, `C:\path`, `v = 'C:\path'`},
		{`v = "1.0"`, "a\x01b", `v = "a\u0001b"`},
	} {
		doc, err := Parse([]byte(tt.src))
		if err != nil {
			t.Fatal(err)
		}
		v, _ := doc.Get("v")
		got, err := ReplaceString(doc.Data, v, tt.value)
		if err != nil || string(got) != tt.want {
			t.Errorf("ReplaceString(%s, %q) = %s, %v; want %s", tt.src, tt.value, got, err, tt.want)
			continue
		}
		// What was written reads back as the value.
		again, err := Parse(got)
		if err != nil {
			t.Errorf("%s does not parse: %v", got, err)
			continue
		}
		if v, _ := again.Get("v"); v.Text != tt.value {
			t.Errorf("%s reads back as %q", got, v.Text)
		}
	}
	doc, _ := Parse([]byte("n = 1"))
	n, _ := doc.Get("n")
	if _, err := ReplaceString(doc.Data, n, "2"); err == nil {
		t.Error("an integer is not a string")
	}
}

func TestParseHoldsTheDocumentToTheSpec(t *testing.T) {
	for _, src := range []string{
		"a = 1\na = 2",
		"[t]\nx = 1\n[t]\ny = 2",
		"t = { x = 1 }\n[t]\ny = 2",
		"a = \"unterminated",
		"[deps]\nserde = { version = \"1\"\n",
		"x = 1 y = 2",
	} {
		if _, err := Parse([]byte(src)); err == nil {
			t.Errorf("Parse(%q) accepted an invalid document", src)
		} else if !strings.HasPrefix(err.Error(), "line ") {
			t.Errorf("Parse(%q) error %q has no position", src, err)
		}
	}
}

func TestParseKeepsWhatCameBeforeASyntaxError(t *testing.T) {
	doc, err := Parse([]byte("[package]\nname = \"x\"\n[dependencies]\nserde = \n"))
	if err == nil {
		t.Fatal("want an error")
	}
	if v, ok := doc.Get("package", "name"); !ok || v.Text != "x" {
		t.Errorf("package.name = %+v", v)
	}
	if !strings.HasPrefix(err.Error(), "line 4,") {
		t.Errorf("error = %v", err)
	}
}

func TestDecode(t *testing.T) {
	var doc map[string]any
	if err := Decode([]byte("[install]\nregistry = \"https://r\"\nminimumReleaseAge = 60\nlist = [1, 'two']\n"), &doc); err != nil {
		t.Fatal(err)
	}
	install, _ := doc["install"].(map[string]any)
	if install["registry"] != "https://r" || install["minimumReleaseAge"] != int64(60) || !reflect.DeepEqual(install["list"], []any{int64(1), "two"}) {
		t.Errorf("install = %#v", install)
	}
	var s struct {
		Package []struct {
			Name string `toml:"name"`
		} `toml:"package"`
	}
	if err := Decode([]byte("[[package]]\nname = \"a\"\n[[package]]\nname = \"b\"\n"), &s); err != nil || len(s.Package) != 2 || s.Package[1].Name != "b" {
		t.Errorf("packages = %+v, %v", s, err)
	}
	if err := Decode([]byte("a = 1\na = 2"), &doc); err == nil || !strings.HasPrefix(err.Error(), "line 2,") {
		t.Errorf("duplicate key error = %v", err)
	}
}

func TestReadString(t *testing.T) {
	for _, tt := range []struct{ in, value, err string }{
		{`"a\tb" # c`, "a\tb", ""},
		{`'C:\x "y"' rest`, `C:\x "y"`, ""},
		{`"say \"hi\""`, `say "hi"`, ""},
		{`"\u00e9\U0001F600"`, "é😀", ""},
		{`"open`, "", "unterminated string"},
		{`"ends with \"`, "", "unterminated string"},
		{`"\q"`, "", "invalid escape character U+0071 'q'"},
		{"\"bell\x07\"", "", "basic strings cannot have control characters"},
		{`"\uD800"`, "", "escape sequence is not a valid unicode code point"},
		{`"\u00"`, "", "unicode escape sequence is too short"},
		{`"""x"""`, "", "multi-line strings are not supported"},
		{`x`, "", "expected a quoted string"},
	} {
		value, n, err := ReadString(tt.in)
		switch {
		case tt.err != "" && (err == nil || err.Error() != tt.err):
			t.Errorf("ReadString(%s) error = %v, want %s", tt.in, err, tt.err)
		case tt.err == "" && (err != nil || value != tt.value):
			t.Errorf("ReadString(%s) = %q, %v; want %q", tt.in, value, err, tt.value)
		case tt.err == "" && Quote(value) != tt.in[:n] && tt.in[0] == '"' && !strings.Contains(tt.in, `\u`):
			t.Errorf("ReadString(%s) length %d", tt.in, n)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{"a = 1", "[t]\nx = 'y'", "a = [{b = \"\"\"c\"\"\"}]", "[[x]]\n[x.y]\n", "a = \"\\u00e9\""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, src string) {
		doc, err := Parse([]byte(src))
		if doc == nil {
			t.Fatal("nil doc")
		}
		if err != nil {
			return
		}
		for _, v := range doc.Values {
			if v.Kind == String {
				if v.Start < 0 || v.End > len(src) || v.Start >= v.End {
					t.Fatalf("%q: bad span %+v", src, v)
				}
				if v.Verbatim() && src[v.Body:v.Body+len(v.Text)] != v.Text {
					t.Fatalf("%q: body does not hold %q", src, v.Text)
				}
				out, err := ReplaceString(doc.Data, v, "x\"y'z\\")
				if err != nil {
					t.Fatal(err)
				}
				again, err := Parse(out)
				if err != nil {
					t.Fatalf("%q -> %q: %v", src, out, err)
				}
				if w, _ := again.Get(v.Path...); w.Text != "x\"y'z\\" {
					t.Fatalf("%q -> %q reads %q", src, out, w.Text)
				}
			}
		}
	})
}
