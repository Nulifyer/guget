package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Span is one line of spans.jsonl (internal/timing).
type Span struct {
	ID      uint64         `json:"id"`
	Parent  uint64         `json:"parent"`
	Kind    string         `json:"kind"`
	Name    string         `json:"name"`
	Detail  string         `json:"detail"`
	StartUS int64          `json:"start_us"`
	DurUS   int64          `json:"dur_us"`
	Open    bool           `json:"open"`
	Attrs   map[string]any `json:"attrs"`
}

func (s *Span) End() int64 { return s.StartUS + s.DurUS }

func (s *Span) attr(key string) (float64, bool) {
	v, ok := s.Attrs[key].(float64)
	return v, ok
}

func (s *Span) str(key string) string {
	v, _ := s.Attrs[key].(string)
	return v
}

// Memo reports an HTTP span a per-command memo answered.
func (s *Span) Memo() bool {
	_, ok := s.attr("memo")
	return ok
}

// Network reports an HTTP span that waited on the network (or a replay
// of it).
func (s *Span) Network() bool { return s.Kind == "http" && !s.Memo() }

// Group is what spans are summed by: kind/name.
func (s *Span) Group() string { return s.Kind + "/" + s.Name }

// Meta is the first line of spans.jsonl.
type Meta struct {
	Argv   []string         `json:"argv"`
	Go     string           `json:"go"`
	GOOS   string           `json:"goos"`
	GOARCH string           `json:"goarch"`
	CPUs   int              `json:"cpus"`
	Start  time.Time        `json:"start"`
	WallUS int64            `json:"wall_us"`
	Net    string           `json:"net"`
	Stats  map[string]int64 `json:"stats"`
}

// Trace is one process's spans.
type Trace struct {
	Meta  Meta
	Spans []*Span
	byID  map[uint64]*Span
	kids  map[uint64][]*Span
}

// loadTrace reads spans.jsonl, or the one in a directory.
func loadTrace(path string) (*Trace, error) {
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, "spans.jsonl")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t := &Trace{byID: map[uint64]*Span{}, kids: map[uint64][]*Span{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for line := 1; sc.Scan(); line++ {
		var head struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(sc.Bytes(), &head); err != nil {
			return nil, fmt.Errorf("%s:%d: %v", path, line, err)
		}
		switch head.Type {
		case "meta":
			if err := json.Unmarshal(sc.Bytes(), &t.Meta); err != nil {
				return nil, fmt.Errorf("%s:%d: %v", path, line, err)
			}
		case "span":
			s := &Span{}
			if err := json.Unmarshal(sc.Bytes(), s); err != nil {
				return nil, fmt.Errorf("%s:%d: %v", path, line, err)
			}
			t.Spans = append(t.Spans, s)
			t.byID[s.ID] = s
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	root := t.Root()
	for _, s := range t.Spans {
		parent := s.Parent
		// A span without a context belongs to the command.
		if parent == 0 && root != nil && s != root {
			parent = root.ID
		}
		if parent != 0 {
			t.kids[parent] = append(t.kids[parent], s)
		}
	}
	return t, nil
}

// Root is the outermost command span: the CLI verb, or tui.
func (t *Trace) Root() *Span {
	for _, s := range t.Spans {
		if s.Kind == "command" && s.Parent == 0 {
			return s
		}
	}
	return nil
}

// Window is the time the analysis covers: the root command, or the whole
// process when there is none.
func (t *Trace) Window() (start, end int64) {
	if r := t.Root(); r != nil {
		return r.StartUS, r.End()
	}
	return 0, t.Meta.WallUS
}

// Mark is the start of the first mark span named name, or -1.
func (t *Trace) Mark(name string) int64 {
	for _, s := range t.Spans {
		if _, ok := s.attr("mark"); ok && s.Name == name {
			return s.StartUS
		}
	}
	return -1
}

// interval is a stretch of time, in µs.
type interval struct{ a, b int64 }

// union is the time the intervals cover, clipped to [lo, hi].
func union(ivs []interval, lo, hi int64) int64 {
	var clipped []interval
	for _, iv := range ivs {
		a, b := max(iv.a, lo), min(iv.b, hi)
		if b > a {
			clipped = append(clipped, interval{a, b})
		}
	}
	sortIntervals(clipped)
	var total, end int64 = 0, lo
	for _, iv := range clipped {
		if iv.a > end {
			end = iv.a
		}
		if iv.b > end {
			total += iv.b - end
			end = iv.b
		}
	}
	return total
}

func sortIntervals(ivs []interval) {
	slices.SortFunc(ivs, func(x, y interval) int { return cmp.Compare(x.a, y.a) })
}

// Self is the time s ran with none of its children running.
func (t *Trace) Self(s *Span) int64 {
	var ivs []interval
	for _, k := range t.kids[s.ID] {
		ivs = append(ivs, interval{k.StartUS, k.End()})
	}
	return s.DurUS - union(ivs, s.StartUS, s.End())
}
