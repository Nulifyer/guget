package npm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// denoDefaultReleaseAge is how long deno 2.9 and later hold a new version
// back when nothing sets it.
const denoDefaultReleaseAge = 24 * time.Hour

// applyDenoGate sets the release-age gate deno has in dir: deno.json's
// minimumDependencyAge, else .npmrc's min-release-age (npmMinAge, negative
// when none sets it), else a day.
func (cfg *registryConfig) applyDenoGate(dir string, npmMinAge time.Duration) {
	cfg.gate = releaseGate{min: denoDefaultReleaseAge, byDefault: "deno 2.9 and later"}
	if npmMinAge >= 0 {
		cfg.gate.set(npmMinAge)
	}
	var doc struct {
		Age json.RawMessage `json:"minimumDependencyAge"`
	}
	data, err := readDenoConfig(denoProjectDir(dir), os.ReadFile)
	if err != nil || json.Unmarshal(data, &doc) != nil {
		return
	}
	age := doc.Age
	var object struct {
		Age     json.RawMessage `json:"age"`
		Exclude []string        `json:"exclude"`
	}
	if json.Unmarshal(age, &object) == nil {
		age = object.Age
		for _, e := range object.Exclude {
			if name, ok := strings.CutPrefix(e, "npm:"); ok && name != "*" {
				cfg.gate.exclude = append(cfg.gate.exclude, name)
			}
		}
	}
	if min, ok := parseDenoAge(age); ok {
		cfg.gate.set(min)
	}
}

var denoDuration = regexp.MustCompile(`^P(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+)S)?)?$`)

// parseDenoAge reads a minimumDependencyAge: minutes, a duration such as
// P2D, or the date up to which versions are taken. False is none.
func parseDenoAge(raw json.RawMessage) (time.Duration, bool) {
	var on bool
	if json.Unmarshal(raw, &on) == nil && string(raw) == "false" {
		return 0, true
	}
	var minutes int64
	if json.Unmarshal(raw, &minutes) == nil && string(raw) != "null" {
		return time.Duration(max(minutes, 0)) * time.Minute, true
	}
	var text string
	if json.Unmarshal(raw, &text) != nil || text == "" {
		return 0, false
	}
	if n, err := strconv.ParseUint(text, 10, 31); err == nil {
		return time.Duration(n) * time.Minute, true
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05-0700", "2006-01-02T15:04-0700", "2006-01-02"} {
		if t, err := time.Parse(layout, text); err == nil {
			return max(timeNow().Sub(t), 0), true
		}
	}
	m := denoDuration.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	var d time.Duration
	for i, unit := range []time.Duration{7 * 24 * time.Hour, 24 * time.Hour, time.Hour, time.Minute, time.Second} {
		n, _ := strconv.ParseInt(m[i+1], 10, 32)
		d += time.Duration(n) * unit
	}
	return d, true
}

// denoProjectDir is the folder of the deno.lock that locks dir, or dir.
func denoProjectDir(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if fileExists(filepath.Join(d, "deno.lock")) {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

// readDenoConfig is dir's deno.json or deno.jsonc as plain JSON.
func readDenoConfig(dir string, read func(string) ([]byte, error)) ([]byte, error) {
	data, err := read(filepath.Join(dir, "deno.json"))
	if err != nil {
		data, err = read(filepath.Join(dir, "deno.jsonc"))
	}
	if err != nil {
		return nil, err
	}
	return stripJSONCTrailingCommas(stripJSONComments(data)), nil
}
