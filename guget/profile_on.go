//go:build profile

package main

// The profiling build (go build -tags profile) records, when
// GUGET_PROFILE_DIR names a directory, a CPU profile (cpu.pprof), a runtime
// trace (trace.out) and the event loop's latencies (latency.tsv: one line
// per handled event or drawn frame). It is never part of a release.

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/pprof"
	"runtime/trace"
	"sync"
	"time"

	ui "github.com/nulifyer/guget/internal/ui"
)

func startProfiling() (stop func()) {
	dir := os.Getenv("GUGET_PROFILE_DIR")
	if dir == "" {
		return func() {}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "profile:", err)
		return func() {}
	}
	cpu, err := os.Create(filepath.Join(dir, "cpu.pprof"))
	if err == nil {
		err = pprof.StartCPUProfile(cpu)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "profile:", err)
	}
	tr, err := os.Create(filepath.Join(dir, "trace.out"))
	if err == nil {
		err = trace.Start(tr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "trace:", err)
	}
	lat, _ := os.Create(filepath.Join(dir, "latency.tsv"))
	p := &latencyProbe{out: lat, start: time.Now()}
	ui.SetProbe(p)
	return func() {
		pprof.StopCPUProfile()
		cpu.Close()
		trace.Stop()
		tr.Close()
		p.mu.Lock()
		lat.Close()
		p.mu.Unlock()
	}
}

// latencyProbe writes what the event loop spends to latency.tsv:
// "event <ms since start> <type> <waited ms> <handled ms>" and
// "frame <ms since start> <render ms> <key-to-frame ms>...".
type latencyProbe struct {
	mu    sync.Mutex
	out   *os.File
	start time.Time
}

func ms(d time.Duration) string { return fmt.Sprintf("%.3f", float64(d)/float64(time.Millisecond)) }

func (p *latencyProbe) Handled(e ui.Event, waited, took time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	name := fmt.Sprintf("%T", e)
	if k, ok := e.(ui.KeyPress); ok {
		name += ":" + k.String()
	}
	fmt.Fprintf(p.out, "event\t%s\t%s\t%s\t%s\n", ms(time.Since(p.start)), name, ms(waited), ms(took))
}

func (p *latencyProbe) Drawn(took time.Duration, keys []time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Fprintf(p.out, "frame\t%s\t%s", ms(time.Since(p.start)), ms(took))
	for _, k := range keys {
		fmt.Fprintf(p.out, "\t%s", ms(k))
	}
	fmt.Fprintln(p.out)
}
