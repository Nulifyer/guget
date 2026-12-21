//go:build !profile

package main

// startProfiling does nothing outside the profiling build (profile_on.go).
func startProfiling() (stop func()) { return func() {} }

// profileReady does nothing outside the profiling build.
func (m *App) profileReady() {}
