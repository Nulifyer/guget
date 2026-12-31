package ecosystem

import "errors"

// ErrPackageNotFound matches, with errors.Is, a PackageManager.Package error
// that says every registry asked answered and none has the package. Any other
// error leaves that open.
var ErrPackageNotFound = errors.New("not found")

// ErrNoSource matches a Package error that says there was no registry to ask:
// NuGet's when every source the project may use is a folder.
var ErrNoSource = errors.New("no source to ask")

// ErrNoAnswer matches an UpdateVersion error that says a source had to answer
// for the version and did not.
var ErrNoAnswer = errors.New("no answer from a source")

// ErrReadOnly matches an UpdateVersion error that says guget does not write
// this project's declaration, which leaves those of other projects to move.
var ErrReadOnly = errors.New("read-only")

// NotFound is an error with text that matches ErrPackageNotFound.
func NotFound(text string) error { return &markedError{text, ErrPackageNotFound} }

// NoSource is an error with text that matches ErrNoSource.
func NoSource(text string) error { return &markedError{text, ErrNoSource} }

// NoAnswer is an error with text that matches ErrNoAnswer.
func NoAnswer(text string) error { return &markedError{text, ErrNoAnswer} }

// ReadOnly is an error with text that matches ErrReadOnly.
func ReadOnly(text string) error { return &markedError{text, ErrReadOnly} }

type markedError struct {
	text string
	mark error
}

func (e *markedError) Error() string        { return e.text }
func (e *markedError) Is(target error) bool { return target == e.mark }
