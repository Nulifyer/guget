//go:build !race

package main

// raceDetector is set in test binaries built with -race, which run several
// times slower: timing limits scale with it.
const raceDetector = false
