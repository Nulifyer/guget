package arbor

import "testing"

// Each rule's value is what Arborist's OverrideSet makes of it.
func TestOverrideRuleValues(t *testing.T) {
	ov, err := ParseObject([]byte(`{"a":"1.0.0","b":"","c@^1":{"d":"2.0.0"},"e@^2":{".":""},"f":{".":"3.0.0","g":"$g"}}`))
	if err != nil {
		t.Fatal(err)
	}
	root, err := parseOverrides(ov)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"a": {"*", "1.0.0"}, "b": {"*", "*"}, "c@^1": {"^1", "^1"}, "e@^2": {"^2", "*"}, "f": {"*", "3.0.0"},
	}
	for _, r := range root.children {
		w, ok := want[r.key]
		if !ok || r.keySpec != w[0] || r.value != w[1] {
			t.Errorf("%s: keySpec %q value %q, want %q", r.key, r.keySpec, r.value, w)
		}
	}
	if g := root.children[4].children[0]; g.name != "g" || g.value != "$g" {
		t.Errorf("f > g: %+v", g)
	}
	for _, bad := range []string{`{"a@latest":"1.0.0"}`, `{"a":1}`, `{"a":{".":{}}}`} {
		o, _ := ParseObject([]byte(bad))
		if _, err := parseOverrides(o); err == nil {
			t.Errorf("%s: no refusal", bad)
		}
	}
}
