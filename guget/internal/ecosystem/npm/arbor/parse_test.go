package arbor

import (
	"reflect"
	"strings"
	"testing"
)

// checkParse fails unless Parse reads data as json.Decoder's tokens do.
func checkParse(t *testing.T, data []byte) {
	t.Helper()
	want, wantErr := parseTokens(data)
	got, err := Parse(data)
	if (err == nil) != (wantErr == nil) || err != nil && err.Error() != wantErr.Error() {
		t.Fatalf("err = %v; tokens: %v\n%q", err, wantErr, data)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("parsed\n%#v\ntokens\n%#v\n%q", got, want, data)
	}
}

func TestParseMatchesTokens(t *testing.T) {
	for _, doc := range []string{
		`{}`, `[]`, `null`, `true`, `false`, `0`, `-1.5e+3`, `"x"`, ` { } `,
		`{"a":1,"b":[1,"2",{"c":null}],"d":{"e":true,"f":false}}`,
		` { "a" : [ ] , "b" : { } , "c" : [ 1 , 2 ] } `,
		`{"a":1,"b":2,"a":3}`,
		`{"a":"caf\u00e9 \"q\" \\ \/ \n \ud83d\ude00 \ud800"}`,
		`{"caf\u00e9":"x","\\":"y"}`,
		"{\"a\":\"\xff\xfe\",\"\xc3\xa9\":\"\xc3\xa9\"}",
		`{"a":"\\\\"}`, `{"a":"\\\""}`,
		`{"lockfileVersion":3,"packages":{"":{"name":"x"},"node_modules/a":{"version":"1.0.0","resolved":"https://r/a.tgz"}}}`,
		`{"n":1E400,"m":0.10,"z":-0}`,
		"{\r\n\t\"a\": 1\r\n}\r\n",
		`{"a":1} x`, `{"a":1} {}`, `{"a":`, `{"a":1,}`, ``, `   `, "\ufeff{}", `{'a':1}`, `[1,]`, `{"a" 1}`,
		`"` + strings.Repeat(`\"`, 50) + `"`,
	} {
		checkParse(t, []byte(doc))
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(`{"a":[1,"x",{"b":null,"c":true}],"d":"\u00e9\\"}`))
	f.Add([]byte(`{"a":1,"a":{"b":-2.5e1}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		checkParse(t, data)
	})
}

// localeCompareRunes is LocaleCompare as it was written first, over rune
// slices.
func localeCompareRunes(a, b string) int {
	ar, br := []rune(a), []rune(b)
	for i := 0; i < len(ar) && i < len(br); i++ {
		if wa, wb := weight(ar[i]), weight(br[i]); wa != wb {
			return wa - wb
		}
	}
	if len(ar) != len(br) {
		return len(ar) - len(br)
	}
	for i := range ar {
		ua, ub := ar[i] >= 'A' && ar[i] <= 'Z', br[i] >= 'A' && br[i] <= 'Z'
		if ua != ub {
			if ua {
				return 1
			}
			return -1
		}
	}
	return strings.Compare(a, b)
}

func FuzzLocaleCompare(f *testing.F) {
	for _, p := range [][2]string{{"a", "b"}, {"a", "A"}, {"node_modules/@a/b", "node_modules/a"}, {"é", "e"}, {"\xff", "\xfe\xff"}, {"a-b", "a_b"}, {"", "x"}, {"ab", "aB"}} {
		f.Add(p[0], p[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		if got, want := LocaleCompare(a, b), localeCompareRunes(a, b); got != want {
			t.Fatalf("LocaleCompare(%q, %q) = %d, want %d", a, b, got, want)
		}
	})
}

// pruned is v with only what pick names, as ParseObjectPick keeps it.
func pruned(v any, pick Pick) any {
	o, ok := v.(*Object)
	if !ok || pick == nil {
		return v
	}
	out := NewObject()
	for _, k := range o.Keys() {
		sub, ok := pick[k]
		if !ok {
			sub, ok = pick["*"]
		}
		if ok {
			out.Set(k, pruned(o.Get(k), sub))
		}
	}
	return out
}

var testPick = Pick{"a": nil, "v": {"*": {"x": nil, "y": {"z": nil}}}}

func checkPick(t *testing.T, data []byte) {
	t.Helper()
	full, fullErr := ParseObject(data)
	got, err := ParseObjectPick(data, testPick)
	if (err == nil) != (fullErr == nil) || err != nil && err.Error() != fullErr.Error() {
		t.Fatalf("err = %v; ParseObject: %v\n%q", err, fullErr, data)
	}
	if err != nil {
		return
	}
	if want := pruned(full, testPick); !reflect.DeepEqual(any(got), want) {
		t.Fatalf("picked\n%#v\nwant\n%#v\n%q", got, want, data)
	}
}

func TestParseObjectPick(t *testing.T) {
	for _, doc := range []string{
		`{}`, `[]`, `null`, `{"a":1`,
		`{"a":{"deep":[1,{"b":2}]},"b":{"x":1},"v":{"1":{"x":"s","y":{"z":1,"w":2},"w":[{"x":1}]},"2":[{"x":1}],"3":null}}`,
		`{"v":{"1":{"x":1,"x":2,"q":"a\"}b"}},"a":"x","a":"y","c":"\u00e9 {"}`,
		`{"v":5,"b":[{"}":"]"}]}`,
	} {
		checkPick(t, []byte(doc))
	}
}

func FuzzParseObjectPick(f *testing.F) {
	f.Add([]byte(`{"a":{"deep":[1]},"b":{"x":1},"v":{"1":{"x":"s","y":{"z":1,"w":2},"w":[{"x":"\""}]}}}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		checkPick(t, data)
	})
}
