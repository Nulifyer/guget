package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

func readResults(path string) (*Results, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Results
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return &r, nil
}

// noiseFloor is the smallest change compare reports, in µs: runs of one
// binary on one recording differ by up to 2ms in small span groups.
const noiseFloor = 2000

// Delta is one value's change between two results.
type Delta struct {
	Scenario, Key string
	Old, New      float64
	Noise         float64
}

func (d Delta) Change() float64 { return d.New - d.Old }

func (d Delta) Percent() float64 {
	if d.Old == 0 {
		return 0
	}
	return 100 * d.Change() / d.Old
}

// Flagged reports a change above the noise: max(5% of the old median,
// 3× the larger median absolute deviation, 2ms).
func (d Delta) Flagged() bool { return abs(d.Change()) > d.Noise }

func deltas(old, cur *Results) []Delta {
	byName := map[string]*ScenarioResult{}
	for _, s := range old.Scenarios {
		byName[s.Name] = s
	}
	var out []Delta
	for _, s := range cur.Scenarios {
		o := byName[s.Name]
		if o == nil || len(o.Runs) == 0 || len(s.Runs) == 0 {
			continue
		}
		// Only what both measured: a revision without the recorder has
		// its outside wall time alone.
		keys := map[string]bool{}
		for k := range o.Median {
			if _, ok := s.Median[k]; ok {
				keys[k] = true
			}
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		slices.Sort(sorted)
		for _, k := range sorted {
			om, nm := o.Median[k], s.Median[k]
			floor := float64(noiseFloor)
			if isCount(k) {
				floor = 0.5
			}
			noise := max(0.05*om, 3*max(o.MAD[k], s.MAD[k]), floor)
			out = append(out, Delta{Scenario: s.Name, Key: k, Old: om, New: nm, Noise: noise})
		}
	}
	return out
}

// printCompare writes each scenario's wall time and every value that
// moved above the noise.
func printCompare(w io.Writer, old, cur *Results, oldName, newName string) {
	fmt.Fprintf(w, "old %s %s (net %s), new %s %s (net %s)\n", oldName, short(old.Commit), old.Mode["net"], newName, short(cur.Commit), cur.Mode["net"])
	if old.Mode["net"] != cur.Mode["net"] || old.Mode["latency"] != cur.Mode["latency"] || old.CPU != cur.CPU {
		fmt.Fprintln(w, "warning: the runs differ in network mode, latency or CPU; deltas mix those in")
	}
	ds := deltas(old, cur)
	fmt.Fprintf(w, "\n%-42s %10s %10s %9s %8s\n", "scenario", "old", "new", "change", "")
	for _, d := range ds {
		if d.Key != "ext" && d.Key != "mark/loaded" {
			continue
		}
		name := d.Scenario
		if d.Key != "ext" {
			name += " (loaded)"
		}
		flag := ""
		if d.Flagged() {
			flag = "changed"
		}
		fmt.Fprintf(w, "%-42s %10s %10s %+8.1f%% %8s\n", name, ms(int64(d.Old)), ms(int64(d.New)), d.Percent(), flag)
	}
	var flagged []Delta
	for _, d := range ds {
		if d.Key != "ext" && d.Key != "mark/loaded" && d.Flagged() {
			flagged = append(flagged, d)
		}
	}
	slices.SortFunc(flagged, func(a, b Delta) int { return int(abs(b.Change()) - abs(a.Change())) })
	fmt.Fprintf(w, "\nSpan groups above the noise (max(5%%, 3×MAD, 2ms)): %d\n", len(flagged))
	for i, d := range flagged {
		if i == 40 {
			fmt.Fprintf(w, "  … %d more\n", len(flagged)-40)
			break
		}
		fmt.Fprintf(w, "  %-36s %-34s %9s → %9s %+7.1f%%\n", d.Scenario, d.Key, value(d.Key, d.Old), value(d.Key, d.New), d.Percent())
	}
}

// isCount reports a value that counts rather than times.
func isCount(key string) bool { return strings.HasPrefix(key, "count/") }

func value(key string, v float64) string {
	if isCount(key) {
		return fmt.Sprintf("%.0f", v)
	}
	return ms(int64(v))
}
