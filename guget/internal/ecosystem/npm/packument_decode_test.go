package npm

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// checkDecode fails unless decodePackument reads data as json.Unmarshal
// does, and reports whether the scan read it without json.Unmarshal.
func checkDecode(t *testing.T, data []byte) bool {
	t.Helper()
	var want packument
	wantErr := json.Unmarshal(data, &want)
	got, err := decodePackument(data)
	if (err != nil) != (wantErr != nil) {
		t.Fatalf("err = %v; json.Unmarshal: %v\n%s", err, wantErr, data)
	}
	if err != nil {
		return false
	}
	if !reflect.DeepEqual(got, &want) {
		t.Fatalf("decoded\n%#v\njson.Unmarshal\n%#v\n%s", got, &want, data)
	}
	_, scanned := scanPackument(data)
	return json.Valid(data) && scanned
}

func TestDecodePackumentMatchesUnmarshal(t *testing.T) {
	scanned := []string{
		`{}`,
		` { "name" : "a" , "dist-tags" : { "latest" : "1.0.0" } , "versions" : { "1.0.0" : { "name" : "a" , "dependencies" : { "b" : "^1" , "c" : 2 } } } } `,
		`{"name":"a","versions":null,"time":null,"dist-tags":null}`,
		`{"versions":{"1.0.0":null,"2.0.0":{}}}`,
		`{"versions":{"1.0.0":{"deprecated":null,"engines":{"node":">=8"},"description":null}}}`,
		`{"versions":{"1.0.0":{"deprecated":"use b","peerDependencies":{"x":"*"},"peerDependenciesMeta":{"x":{"optional":true}}}}}`,
		`{"versions":{"1.0.0":{"deprecated":true,"license":"MIT","homepage":"h","repository":{"url":"u"},"author":{"name":"n"}}}}`,
		`{"versions":{"1.0.0":{"description":"caf\u00e9 \"q\"","scripts":{"x":"a \\ b"},"bin":["a"],"n":-1.5e3,"t":true,"f":false,"z":null}}}`,
		`{"description":"d","license":{"type":"MIT"},"homepage":null,"repository":"r","author":"a","maintainers":[{"name":"m"}],"time":{"created":"2020-01-01T00:00:00Z","1.0.0":"2020-01-02T00:00:00.000Z"}}`,
		`{"versions":{"1.0.0":{"dependencies":null,"optionalDependencies":[],"peerDependencies":"x"}}}`,
		`{"other":{"versions":{"x":1}},"versions":{}}`,
		`{"_id":"a","_rev":"1","readme":"` + strings.Repeat("x\\n", 100) + `","versions":{"1.0.0":{"dist":{"tarball":"t","integrity":"i"}}}}`,
		`{"versions":{"1.0.0":{"description":"` + "caf\xc3\xa9" + `"}}}`,
	}
	for _, doc := range scanned {
		if !checkDecode(t, []byte(doc)) {
			t.Errorf("not scanned: %s", doc)
		}
	}
	// Each of these takes json.Unmarshal, which decides as it always has.
	unmarshaled := []string{
		`null`,
		`[]`,
		`"x"`,
		`{"versions":5}`,
		`{"versions":{"1.0.0":5}}`,
		`{"versions":{"1.0.0":[]}}`,
		`{"Versions":{"1.0.0":{}}}`,
		`{"versions":{"1.0.0":{}},"VERSIONS":{"2.0.0":{}}}`,
		`{"versions":{"1.0.0":{}},"versions":{"2.0.0":{}}}`,
		`{"versions":{"1.0.0":{"deprecated":"a"},"1.0.0":{"engines":{}}}}`,
		`{"versions":{"1.0.0":{"Deprecated":"a"}}}`,
		`{"versions":{"1.0.0":{"deprecated":"a","deprecated":"b"}}}`,
		`{"versions":{"1.0.0":{"dependencies":{"a":"1"},"dependencies":{"b":"2"}}}}`,
		`{"vers\u0069ons":{"1.0.0":{}}}`,
		`{"versions":{"1.0\u002e0":{}}}`,
		`{"versions":{"1.0.0":{"d\u0065precated":"a"}}}`,
		`{"versions":{"1.0.0":{"deprecated":"a","\u017Fcripts":1}}}`,
		`{"name":5}`,
		`{"description":{"x":1}}`,
		`{"dist-tags":{"latest":1}}`,
		`{"dist-tags":[]}`,
		`{"time":[]}`,
		`{"versions":{"1.0.0":{"description":5}}}`,
		`{"versions":{"1.0.0":{"peerDependenciesMeta":{"x":{"optional":"yes"}}}}}`,
		`{"versions":{"1.0.0":{"peerDependenciesMeta":[]}}}`,
		`{"name":"a"`,
		`{"name":"a"} x`,
		`{"versions":{"1.0.0":{"description":"` + "\xff" + `"}}}`,
		`{"versions":{"` + "\xff" + `":{}}}`,
		"",
	}
	for _, doc := range unmarshaled {
		checkDecode(t, []byte(doc))
	}
}

func FuzzDecodePackument(f *testing.F) {
	f.Add([]byte(`{"name":"a","dist-tags":{"latest":"1.0.0"},"versions":{"1.0.0":{"deprecated":"x","dependencies":{"b":"1"},"engines":{"node":"*"},"peerDependenciesMeta":{"b":{"optional":true}}}},"time":{"1.0.0":"t"}}`))
	f.Add([]byte(`{"versions":{"1.0.0":null,"2.0.0":{"description":"d\u00e9","license":[1,{"a":"}"}]}}}`))
	f.Add([]byte(`{"Versions":{},"x":[{"y":"\"]}"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		checkDecode(t, data)
	})
}

// A document with many versions is scanned, not unmarshaled.
func TestDecodePackumentScansLargeDocuments(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"name":"big","dist-tags":{"latest":"1.0.999"},"versions":{`)
	for i := range 1000 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"1.0.%d":{"name":"big","version":"1.0.%d","dependencies":{"a":"^%d"},"dist":{"tarball":"t","shasum":"s"},"scripts":{"test":"x"}}`, i, i, i)
	}
	b.WriteString(`},"time":{"created":"2020-01-01T00:00:00Z"}}`)
	if !checkDecode(t, []byte(b.String())) {
		t.Error("not scanned")
	}
}
