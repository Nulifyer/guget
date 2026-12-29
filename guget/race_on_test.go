//go:build race

package main

// underRace reports whether the race detector is compiled in, which makes
// CPU-bound work about five times slower.
const underRace = true
