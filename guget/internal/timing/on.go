//go:build profile

package timing

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"runtime/trace"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Enabled reports whether this build records spans.
const Enabled = true

// recorder holds the spans of one process until stop writes them.
type recorder struct {
	start time.Time
	ids   atomic.Uint64

	mu    sync.Mutex
	done  []*span
	open  map[uint64]*span
	stats map[string]int64
}

type span struct {
	id, parent uint64
	kind       Kind
	name       string
	detail     string
	start, end time.Duration
	task       *trace.Task

	mu    sync.Mutex
	ended bool
	attrs map[string]any
}

// rec is the recorder, or nil when nothing records.
var rec atomic.Pointer[recorder]

// Span is a span being timed. The zero Span does nothing.
type Span struct{ s *span }

// Instant is a moment Since and MemoHit time from.
type Instant struct{ t time.Time }

type spanKey struct{}

func parentOf(ctx context.Context) uint64 {
	if ctx == nil {
		return 0
	}
	if s, ok := ctx.Value(spanKey{}).(*span); ok {
		return s.id
	}
	return 0
}

func (r *recorder) begin(ctx context.Context, kind Kind, name, detail string) *span {
	s := &span{id: r.ids.Add(1), parent: parentOf(ctx), kind: kind, name: name, detail: detail, start: time.Since(r.start)}
	r.mu.Lock()
	r.open[s.id] = s
	r.mu.Unlock()
	return s
}

// Start begins a span under the one ctx carries, or under the command
// when it carries none, and returns ctx carrying the new span.
func Start(ctx context.Context, kind Kind, name, detail string) (context.Context, Span) {
	r := rec.Load()
	if r == nil {
		return ctx, Span{}
	}
	s := r.begin(ctx, kind, name, detail)
	if ctx == nil {
		return nil, Span{s}
	}
	if trace.IsEnabled() {
		ctx, s.task = trace.NewTask(ctx, kind.String()+"/"+name)
		if detail != "" {
			trace.Log(ctx, "detail", detail)
		}
	}
	return context.WithValue(ctx, spanKey{}, s), Span{s}
}

// Begin is Start for code without a context.
func Begin(kind Kind, name, detail string) Span {
	r := rec.Load()
	if r == nil {
		return Span{}
	}
	s := r.begin(nil, kind, name, detail)
	if trace.IsEnabled() {
		var ctx context.Context
		ctx, s.task = trace.NewTask(context.Background(), kind.String()+"/"+name)
		if detail != "" {
			trace.Log(ctx, "detail", detail)
		}
	}
	return Span{s}
}

// Child begins a span under sp, for code without a context.
func (sp Span) Child(kind Kind, name, detail string) Span {
	r := rec.Load()
	if r == nil || sp.s == nil {
		return Begin(kind, name, detail)
	}
	c := r.begin(nil, kind, name, detail)
	c.parent = sp.s.id
	return Span{c}
}

// End ends the span. Ending twice keeps the first end.
func (sp Span) End() {
	s := sp.s
	if s == nil {
		return
	}
	r := rec.Load()
	if r == nil {
		return
	}
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	s.end = time.Since(r.start)
	s.mu.Unlock()
	if s.task != nil {
		s.task.End()
	}
	r.mu.Lock()
	delete(r.open, s.id)
	r.done = append(r.done, s)
	r.mu.Unlock()
}

func (sp Span) set(key string, v any) {
	s := sp.s
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.attrs == nil {
		s.attrs = map[string]any{}
	}
	s.attrs[key] = v
	s.mu.Unlock()
}

// Int and Str add an attribute.
func (sp Span) Int(key string, v int64) { sp.set(key, v) }
func (sp Span) Str(key, v string)       { sp.set(key, v) }

// Mark records a moment, such as the first frame drawn.
func Mark(kind Kind, name, detail string) {
	sp := Begin(kind, name, detail)
	sp.Int("mark", 1)
	sp.End()
}

// Now is the current moment.
func Now() Instant { return Instant{time.Now()} }

// Since records a span from start until now.
func Since(kind Kind, name, detail string, start Instant) {
	r := rec.Load()
	if r == nil || start.t.IsZero() {
		return
	}
	sp := Begin(kind, name, detail)
	sp.s.start = start.t.Sub(r.start)
	sp.End()
}

// count adds n to a process-wide counter written with the spans.
func count(name string, n int64) {
	r := rec.Load()
	if r == nil {
		return
	}
	r.mu.Lock()
	r.stats[name] += n
	r.mu.Unlock()
}

// Setup starts recording as the environment asks and returns what stops
// it, writing what was recorded. GUGET_PROFILE_DIR names the directory of
// spans.jsonl; GUGET_TIMING_NET sets the network mode (net_on.go).
func Setup() (stop func()) {
	stopNet := setupNet(os.Getenv("GUGET_TIMING_NET"))
	dir := os.Getenv("GUGET_PROFILE_DIR")
	if dir == "" {
		return stopNet
	}
	r := &recorder{start: time.Now(), open: map[uint64]*span{}, stats: map[string]int64{}}
	rec.Store(r)
	return func() {
		stopNet()
		rec.Store(nil)
		if err := r.write(filepath.Join(dir, "spans.jsonl")); err != nil {
			fmt.Fprintln(os.Stderr, "timing:", err)
		}
	}
}

// spanLine is one span line of spans.jsonl.
type spanLine struct {
	Type    string         `json:"type"`
	ID      uint64         `json:"id,omitempty"`
	Parent  uint64         `json:"parent,omitempty"`
	Kind    string         `json:"kind,omitempty"`
	Name    string         `json:"name,omitempty"`
	Detail  string         `json:"detail,omitempty"`
	StartUS int64          `json:"start_us"`
	DurUS   int64          `json:"dur_us"`
	Open    bool           `json:"open,omitempty"`
	Attrs   map[string]any `json:"attrs,omitempty"`
}

// meta is the first line of spans.jsonl.
type meta struct {
	Type   string           `json:"type"`
	Argv   []string         `json:"argv"`
	Go     string           `json:"go"`
	GOOS   string           `json:"goos"`
	GOARCH string           `json:"goarch"`
	CPUs   int              `json:"cpus"`
	Start  time.Time        `json:"start"`
	WallUS int64            `json:"wall_us"`
	Net    string           `json:"net,omitempty"`
	Stats  map[string]int64 `json:"stats,omitempty"`
}

func (r *recorder) write(path string) error {
	now := time.Since(r.start)
	r.mu.Lock()
	spans := append([]*span(nil), r.done...)
	open := make([]*span, 0, len(r.open))
	for _, s := range r.open {
		open = append(open, s)
	}
	stats := r.stats
	r.mu.Unlock()
	for k, v := range netStats() {
		stats[k] += v
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)
	enc.Encode(meta{Type: "meta", Argv: os.Args[1:], Go: runtime.Version(), GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
		CPUs: runtime.NumCPU(), Start: r.start, WallUS: now.Microseconds(), Net: os.Getenv("GUGET_TIMING_NET"), Stats: stats})
	all := append(spans, open...)
	sort.Slice(all, func(i, j int) bool { return all[i].start < all[j].start })
	for _, s := range all {
		s.mu.Lock()
		end, ended := s.end, s.ended
		attrs := maps.Clone(s.attrs)
		s.mu.Unlock()
		if !ended {
			end = now
		}
		enc.Encode(spanLine{Type: "span", ID: s.id, Parent: s.parent, Kind: s.kind.String(), Name: s.name, Detail: s.detail,
			StartUS: s.start.Microseconds(), DurUS: (end - s.start).Microseconds(), Open: !ended, Attrs: attrs})
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
