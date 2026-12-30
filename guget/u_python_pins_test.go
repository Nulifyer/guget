package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ui"
)

// Python's ==, which pip freeze and the lockfile tools' exports write for
// every package, moves with u from All Projects without a question and
// keeps its form; only ===, a pin written on purpose, asks.

func TestUMovesAPythonDoubleEqualsWithoutAQuestion(t *testing.T) {
	files, assessments := pythonWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	pressU(t, m, "requests")
	if data := readFile(t, filepath.Join(root, "svc", "requirements.txt")); !strings.Contains(data, "requests==2.34.2\n") {
		t.Errorf("requirements.txt:\n%s", data)
	}
}

func TestUAsksBeforeMovingAPythonTripleEquals(t *testing.T) {
	files, assessments := pythonWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	manifest := filepath.Join(root, "svc", "requirements.txt")
	m.packages.cursor = rowNamed(t, m, "six")
	if effect := afterSettle(m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'u'}))); effect != nil || !m.confirmUpdate.active {
		t.Fatalf("u on six===1.15.0 did not ask: %q", m.ctx.StatusLine)
	}
	if data := readFile(t, manifest); !strings.Contains(data, "six===1.15.0\n") {
		t.Errorf("asking moved the pin:\n%s", data)
	}
	effect := m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'}))
	if effect == nil {
		t.Fatalf("confirming did nothing: %q", m.ctx.StatusLine)
	}
	if result, ok := effect().(writeResultMsg); !ok || result.err != nil || result.written != 1 {
		t.Fatalf("result %+v", result)
	}
	if data := readFile(t, manifest); !strings.Contains(data, "six===1.17.0\n") {
		t.Errorf("the moved pin:\n%s", data)
	}
}

// Ctrl+U moves == and leaves ===, counting it as a skipped pin.
func TestBulkUpdatesMoveDoubleEqualsAndSkipTripleEquals(t *testing.T) {
	files, assessments := pythonWorkspace()
	m, root := newEcoTestApp(t, files, assessments)
	m.send = nil
	afterSettle(m, m.HandleEvent(ctrl('u')))
	if !m.confirmShown.active || m.confirmShown.plan.pinned != 1 {
		t.Fatalf("ctrl+u plan %+v", m.confirmShown.plan)
	}
	executeActionCmd(t, m, m.HandleEvent(ui.KeyPress(ui.Key{Code: 'y'})))
	data := readFile(t, filepath.Join(root, "svc", "requirements.txt"))
	if !strings.Contains(data, "requests==2.34.2\n") || !strings.Contains(data, "six===1.15.0\n") {
		t.Errorf("requirements.txt after ctrl+u:\n%s", data)
	}
}
