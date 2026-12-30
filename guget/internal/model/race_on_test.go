//go:build race

package model_test

// underRace reports whether the race detector is compiled in, which makes
// CPU-bound work about five times slower.
const underRace = true
