package ui

import "time"

// Probe is told how long the event loop spends on events and frames. Only
// guget's profiling build (go build -tags profile) sets one; with none set
// the loop measures nothing.
type Probe interface {
	// Handled reports an event the loop handled: how long it waited in the
	// queue and how long its handler took.
	Handled(e Event, waited, took time.Duration)
	// Drawn reports a frame: how long rendering took and, for each key
	// pressed since the last frame, how long ago it was read.
	Drawn(took time.Duration, keys []time.Duration)
}

var probe Probe

// SetProbe installs p before the runtime starts.
func SetProbe(p Probe) { probe = p }

// stampedEvent carries the time the input reader read a key, while a probe
// is set.
type stampedEvent struct {
	event Event
	at    time.Time
}
