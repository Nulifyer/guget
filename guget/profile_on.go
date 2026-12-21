//go:build profile

package main

// The profiling build (go build -tags profile) records, when
// GUGET_PROFILE_DIR names a directory, a CPU profile (cpu.pprof), a runtime
// trace (trace.out), the event loop's latencies (latency.tsv: one line
// per handled event or drawn frame) and timed spans (spans.jsonl, see
// internal/timing). GUGET_PROFILE lists which, comma-separated (cpu, trace,
// latency, spans); all by default. GUGET_TIMING_TUI_EXIT=loaded quits the
// TUI once the workspace and every lookup have loaded and the network has
// gone quiet. It is never part of a release.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"runtime/trace"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nulifyer/guget/internal/timing"
	ui "github.com/nulifyer/guget/internal/ui"
)

func startProfiling() (stop func()) {
	stopTiming := timing.Setup()
	dir := os.Getenv("GUGET_PROFILE_DIR")
	if dir == "" {
		return stopTiming
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "profile:", err)
		return stopTiming
	}
	want := func(what string) bool {
		list := os.Getenv("GUGET_PROFILE")
		return list == "" || slices.Contains(strings.Split(list, ","), what)
	}
	var stops []func()
	if want("cpu") {
		cpu, err := os.Create(filepath.Join(dir, "cpu.pprof"))
		if err == nil {
			err = pprof.StartCPUProfile(cpu)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "profile:", err)
		}
		stops = append(stops, func() { pprof.StopCPUProfile(); cpu.Close() })
	}
	if want("trace") {
		tr, err := os.Create(filepath.Join(dir, "trace.out"))
		if err == nil {
			err = trace.Start(tr)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "trace:", err)
		}
		stops = append(stops, func() { trace.Stop(); tr.Close() })
	}
	p := &latencyProbe{start: time.Now()}
	if want("latency") {
		p.out, _ = os.Create(filepath.Join(dir, "latency.tsv"))
	}
	ui.SetProbe(p)
	var once sync.Once
	return func() {
		once.Do(func() {
			for _, stop := range stops {
				stop()
			}
			p.mu.Lock()
			if p.out != nil {
				p.out.Close()
				p.out = nil
			}
			p.mu.Unlock()
			// Spans last: the TUI's root span ends as the program does.
			stopTiming()
		})
	}
}

// tuiReady is set once the TUI has loaded; profileReady marks it then.
var tuiReady atomic.Bool

// profileReady marks the moment the TUI first has its workspace and every
// lookup it waits for, and quits then when GUGET_TIMING_TUI_EXIT=loaded.
func (m *App) profileReady() {
	if tuiReady.Load() || m.eco.generation == 0 || m.eco.loading || m.ctx.Reloading || m.ctx.Loading || m.ctx.PendingPackages.Len() > 0 {
		return
	}
	tuiReady.Store(true)
	timing.Mark(timing.UI, "loaded", "")
	if os.Getenv("GUGET_TIMING_TUI_EXIT") == "loaded" && m.send != nil {
		go quitWhenIdle(m.send)
	}
}

// quitWhenIdle quits once no request has been in flight for a moment, so
// what the TUI asks for after it has loaded (details, follow-ups) is
// recorded and replayed whole; at most 30s after loading.
func quitWhenIdle(send func(ui.Event)) {
	const idle = 300 * time.Millisecond
	deadline := time.Now().Add(30 * time.Second)
	quiet := time.Now()
	for time.Now().Before(deadline) {
		if timing.InFlight() > 0 {
			quiet = time.Now()
		} else if time.Since(quiet) >= idle {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	send(ui.Quit())
}

// latencyProbe writes what the event loop spends to latency.tsv:
// "event <ms since start> <type> <waited ms> <handled ms>" and
// "frame <ms since start> <render ms> <key-to-frame ms>...".
type latencyProbe struct {
	mu     sync.Mutex
	out    *os.File
	start  time.Time
	frames int
}

func ms(d time.Duration) string { return fmt.Sprintf("%.3f", float64(d)/float64(time.Millisecond)) }

func (p *latencyProbe) Handled(e ui.Event, waited, took time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.out == nil {
		return
	}
	name := fmt.Sprintf("%T", e)
	if k, ok := e.(ui.KeyPress); ok {
		name += ":" + k.String()
	}
	fmt.Fprintf(p.out, "event\t%s\t%s\t%s\t%s\n", ms(time.Since(p.start)), name, ms(waited), ms(took))
}

func (p *latencyProbe) Drawn(took time.Duration, keys []time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.frames++; p.frames == 1 {
		timing.Mark(timing.UI, "first-frame", "")
	}
	if p.out == nil {
		return
	}
	fmt.Fprintf(p.out, "frame\t%s\t%s", ms(time.Since(p.start)), ms(took))
	for _, k := range keys {
		fmt.Fprintf(p.out, "\t%s", ms(k))
	}
	fmt.Fprintln(p.out)
}
