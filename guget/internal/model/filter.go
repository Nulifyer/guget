package model

import "github.com/nulifyer/guget/internal/ecosystem"

// Filter keeps the rows a list asks for: those of one ecosystem, and with
// any of the flags set, the rows that are outdated (u has a version),
// vulnerable, or deprecated.
type Filter struct {
	Outdated, Vulnerable, Deprecated bool
	// Ecosystem keeps only that ecosystem's rows; empty keeps every one.
	Ecosystem ecosystem.ID
}

// Active reports whether the filter leaves out any row by its state.
func (f Filter) Active() bool { return f.Outdated || f.Vulnerable || f.Deprecated }

// Match reports whether the filter keeps r.
func (f Filter) Match(r Row) bool {
	if f.Ecosystem != "" && r.Ecosystem != f.Ecosystem {
		return false
	}
	if !f.Active() {
		return true
	}
	return f.Outdated && r.Update != "" ||
		f.Vulnerable && r.Vulnerable() ||
		f.Deprecated && r.Deprecated != ""
}
