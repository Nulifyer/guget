// Package timing records how long guget's actions take, as spans: a
// command, its phases, each adapter's Load and Assess, every HTTP request,
// lockfile writes, tool runs, file writes and TUI actions.
//
// Only the profiling build (go build -tags profile) records. Its spans go
// to spans.jsonl in GUGET_PROFILE_DIR and to the runtime trace as tasks.
// In every other build the API is empty and inlined: a call site costs
// nothing, and Doer and Transport return what they are given.
//
// Names are constants and details are strings the caller already has, so
// a call site never formats. Work worth doing only for a recording goes
// under if timing.Enabled, which the release build compiles away.
//
// The profiling build can also save and replay the network
// (GUGET_TIMING_NET), so a run measures guget alone; see net_on.go.
package timing

import "net/http"

// Kind is what a span measures.
type Kind uint8

const (
	Command Kind = iota
	Phase
	Ecosystem
	HTTP
	Lockfile
	Process
	Disk
	UI
)

var kindNames = [...]string{"command", "phase", "ecosystem", "http", "lockfile", "process", "disk", "ui"}

func (k Kind) String() string {
	if int(k) < len(kindNames) {
		return kindNames[k]
	}
	return "unknown"
}

// HTTPDoer sends HTTP requests, as ecosystem.HTTPDoer does.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}
