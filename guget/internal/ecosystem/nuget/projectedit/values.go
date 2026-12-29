package projectedit

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	editplan "github.com/nulifyer/guget/internal/edit"
)

// ValueEdit replaces the text written at one place in a project file: an
// attribute of an element, or the element's own text. The offsets are the
// element's, as the static evaluator read the file.
type ValueEdit struct {
	Start, TagEnd, InnerEnd int
	// Attribute names the attribute, or is empty for the element's text.
	Attribute string
	// Old is the text written there now, without surrounding whitespace;
	// New replaces it.
	Old, New string
}

// PlanSetValues plans writing each edit's New where its Old is written in
// path, keeping everything else in the file byte for byte. It refuses when
// the text at an edit's place is not Old, as when the file changed after
// it was read, or is not plain text (an entity, a comment, a child element).
func PlanSetValues(path string, edits []ValueEdit, checked *Checked) (editplan.Change, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return editplan.Change{}, fmt.Errorf("read %s: %w", path, err)
	}
	return SetValues(path, data, data, edits, checked)
}

// SetValues is PlanSetValues for a file edits not written yet change: the
// edits are of data, the file as those leave it, and the change's Before is
// before, the file on disk.
func SetValues(path string, before, data []byte, edits []ValueEdit, checked *Checked) (editplan.Change, error) {
	after, err := setValues(data, path, edits)
	if err != nil {
		return editplan.Change{}, err
	}
	if checked == nil {
		return newProjectChange(path, before, after)
	}
	if _, known := checked.files.Load(sha256.Sum256(data)); !known {
		if _, _, err := insertionPoints(after, "", ""); err != nil {
			return editplan.Change{}, fmt.Errorf("validate resulting %s: %w", path, err)
		}
		checked.files.Store(sha256.Sum256(data), nil)
	}
	checked.files.Store(sha256.Sum256(after), nil)
	return editplan.NewChange(path, before, after)
}

// Checked remembers, by digest, contents known to be a well-formed project
// file. A version written over another, both plain text, leaves a file as
// well formed as it was, so SetValues checks a file once however many edits
// of it follow. A nil Checked checks each result.
type Checked struct{ files sync.Map }

func setValues(data []byte, path string, edits []ValueEdit) ([]byte, error) {
	type span struct {
		start, end int
		text       string
	}
	spans := make([]span, 0, len(edits))
	for _, e := range edits {
		start, end, err := ValueSpan(data, e)
		if err != nil {
			return nil, fmt.Errorf("cannot edit %s: %w", filepath.Base(path), err)
		}
		if err := ValidateVersion(e.New); err != nil {
			return nil, err
		}
		spans = append(spans, span{start, end, e.New})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	out := append([]byte(nil), data...)
	for i, s := range spans {
		if i > 0 && s.end > spans[i-1].start {
			if s.start == spans[i-1].start && s.text == spans[i-1].text {
				continue // the same edit twice
			}
			return nil, fmt.Errorf("conflicting edits to %s", filepath.Base(path))
		}
		out = append(append(append([]byte(nil), out[:s.start]...), s.text...), out[s.end:]...)
	}
	return out, nil
}

// ValueSpan finds where e.Old is written, without surrounding whitespace.
func ValueSpan(data []byte, e ValueEdit) (int, int, error) {
	if e.Start < 0 || e.Start > e.TagEnd || e.TagEnd > e.InnerEnd || e.InnerEnd > len(data) {
		return 0, 0, fmt.Errorf("%q is no longer where it was read", e.Old)
	}
	from, to := e.TagEnd, e.InnerEnd
	if e.Attribute != "" {
		tag := data[e.Start:e.TagEnd]
		match := attributeValue(e.Attribute).FindSubmatchIndex(tag)
		if match == nil {
			return 0, 0, fmt.Errorf("the %s attribute holding %q is no longer there", e.Attribute, e.Old)
		}
		value := match[4:6]
		if value[0] < 0 {
			value = match[6:8] // single-quoted
		}
		from, to = e.Start+value[0], e.Start+value[1]
	}
	raw := data[from:to]
	if bytes.ContainsAny(raw, "<&") {
		return 0, 0, fmt.Errorf("%q is not written as plain text", e.Old)
	}
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) != e.Old {
		return 0, 0, fmt.Errorf("the text read as %q is now %q", e.Old, strings.TrimSpace(string(raw)))
	}
	start := from + bytes.Index(raw, trimmed)
	return start, start + len(trimmed), nil
}

// attributeValue matches name="value" or name='value' in a start tag;
// group 2 or 3 is the value. XML attribute names are case-sensitive, but
// MSBuild reads metadata names in any case.
func attributeValue(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(\s` + regexp.QuoteMeta(name) + `\s*=\s*)(?:"([^"]*)"|'([^']*)')`)
}
