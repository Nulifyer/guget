package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const trace = `{"type":"meta","argv":["list"],"wall_us":1000000,"stats":{"net.replay.miss":0}}
{"type":"span","id":1,"kind":"command","name":"list","start_us":10000,"dur_us":900000}
{"type":"span","id":2,"parent":1,"kind":"ecosystem","name":"assess","detail":"npm","start_us":20000,"dur_us":800000}
{"type":"span","id":3,"parent":2,"kind":"http","name":"GET","detail":"r.example/a","start_us":20000,"dur_us":100000,"attrs":{"host":"r.example","bytes":10,"status":200,"ttfb_us":50000}}
{"type":"span","id":4,"parent":2,"kind":"http","name":"GET","detail":"r.example/b","start_us":20000,"dur_us":300000,"attrs":{"host":"r.example","bytes":20,"status":200,"ttfb_us":50000}}
{"type":"span","id":5,"parent":2,"kind":"http","name":"GET","detail":"r.example/c","start_us":322000,"dur_us":200000,"attrs":{"host":"r.example","bytes":30,"status":200}}
{"type":"span","id":6,"parent":2,"kind":"http","name":"GET","detail":"r.example/a","start_us":523000,"dur_us":100000,"attrs":{"host":"r.example","status":200}}
{"type":"span","id":7,"parent":2,"kind":"http","name":"GET","detail":"r.example/a","start_us":700000,"dur_us":10,"attrs":{"host":"r.example","memo":1}}
{"type":"span","id":8,"kind":"disk","name":"write","detail":"f","start_us":850000,"dur_us":20000}
{"type":"span","id":9,"parent":1,"kind":"process","name":"npm","start_us":880000,"dur_us":10000}
`

func load(t *testing.T) *Analysis {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "spans.jsonl"), []byte(trace), 0o644); err != nil {
		t.Fatal(err)
	}
	tr, err := loadTrace(dir)
	if err != nil {
		t.Fatal(err)
	}
	return analyze(tr)
}

func TestAttributionCoversTheWallOnce(t *testing.T) {
	a := load(t)
	if a.Command != "list" || a.WallUS != 900000 || a.StartupUS != 10000 {
		t.Fatalf("command %q wall %d startup %d", a.Command, a.WallUS, a.StartupUS)
	}
	// Network: 20–320ms, 322–522, 523–623 = 600ms; disk 850–870 = 20ms;
	// process 880–890 = 10ms; the rest is CPU.
	want := map[string]int64{"network": 600000, "disk": 20000, "process": 10000, "cpu": 270000}
	for k, v := range want {
		if a.Attr[k] != v {
			t.Errorf("attr %s = %d, want %d", k, a.Attr[k], v)
		}
	}
}

func TestSelfTimeLeavesOutChildren(t *testing.T) {
	a := load(t)
	got := map[string]GroupStat{}
	for _, g := range a.Groups {
		got[g.Group] = g
	}
	// assess runs 20–820ms; its requests cover 600ms of it, and the memo
	// hit 10µs.
	if g := got["ecosystem/assess"]; g.SelfUS != 199990 {
		t.Errorf("assess self = %d, want 200000", g.SelfUS)
	}
	// The disk span has no context: it counts as the command's child,
	// beside assess and the process.
	if g := got["command/list"]; g.SelfUS != 900000-800000-20000-10000 {
		t.Errorf("command self = %d", g.SelfUS)
	}
}

func TestHTTPStatsAndChains(t *testing.T) {
	a := load(t)
	if len(a.Hosts) != 1 {
		t.Fatalf("hosts = %+v", a.Hosts)
	}
	h := a.Hosts[0]
	if h.Count != 4 || h.Memo != 1 || h.MaxConc != 2 || h.Bytes != 60 {
		t.Errorf("host = %+v", h)
	}
	if len(a.Duplicates) != 1 || a.Duplicates[0].Count != 2 || !strings.Contains(a.Duplicates[0].Request, "r.example/a") {
		t.Errorf("duplicates = %+v", a.Duplicates)
	}
	// b alone from 120ms, then c and a chained after gaps under 5ms:
	// 200 + 200 + 100 ms with one in flight.
	if len(a.Serial) != 1 || a.SerialUS != 500000 || len(a.Serial[0].Requests) != 3 {
		t.Errorf("serial = %+v (%d)", a.Serial, a.SerialUS)
	}
	if len(a.Findings) == 0 || !strings.HasPrefix(a.Findings[0], "network wait is 67% of wall") {
		t.Errorf("findings = %q", a.Findings)
	}
}

func TestNoiseFlagsOnlyRealChanges(t *testing.T) {
	old := &Results{Scenarios: []*ScenarioResult{{Name: "s", Runs: []Run{{}},
		Median: map[string]float64{"ext": 100000, "attr/cpu": 50000, "count/http": 10}, MAD: map[string]float64{"ext": 4000}}}}
	cur := &Results{Scenarios: []*ScenarioResult{{Name: "s", Runs: []Run{{}},
		Median: map[string]float64{"ext": 110000, "attr/cpu": 52000, "count/http": 11}, MAD: map[string]float64{"ext": 1000}}}}
	flagged := map[string]bool{}
	for _, d := range deltas(old, cur) {
		flagged[d.Key] = d.Flagged()
	}
	// ext moved 10ms against a noise of 3×4ms; cpu 2ms against the 2ms
	// floor.
	if flagged["ext"] || flagged["attr/cpu"] || !flagged["count/http"] {
		t.Errorf("flagged = %v", flagged)
	}
}
