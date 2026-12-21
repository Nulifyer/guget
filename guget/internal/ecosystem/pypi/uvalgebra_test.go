package pypi

import (
	"bufio"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// The marker algebra is checked against uv itself: testdata/uvmarkers.txt
// holds expressions and what uv 0.14.0's marker crate prints for them
// (recorded with testdata/lockwrite/markerprobe, see TestRecordUVMarkers).
// An expression is a quoted marker or (op args...): and, or, not,
// restrict, simp and cplx (Python bounds I:3.8, E:3.8 or U, then the
// marker), noextras.

func evalSexpr(a *markerAlg, s string) (mref, error) {
	p := &sexprParser{s: s}
	r, err := p.expr(a)
	if err == nil && strings.TrimSpace(p.s[p.i:]) != "" {
		err = fmt.Errorf("trailing text in %q", s)
	}
	return r, err
}

type sexprParser struct {
	s string
	i int
}

func (p *sexprParser) ws() {
	for p.i < len(p.s) && p.s[p.i] == ' ' {
		p.i++
	}
}

func (p *sexprParser) tok() string {
	p.ws()
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(" ()", rune(p.s[p.i])) {
		p.i++
	}
	return p.s[start:p.i]
}

func (p *sexprParser) bound() (mbound, error) {
	t := p.tok()
	if t == "U" {
		return mbound{}, nil
	}
	v, err := ParseVersion(t[2:])
	if err != nil {
		return mbound{}, err
	}
	kind := mIncluded
	if t[0] == 'E' {
		kind = mExcluded
	}
	return relBound(kind, v.release), nil
}

func (p *sexprParser) expr(a *markerAlg) (mref, error) {
	p.ws()
	if p.i >= len(p.s) {
		return 0, fmt.Errorf("short expression")
	}
	if p.s[p.i] == '"' {
		end := strings.IndexByte(p.s[p.i+1:], '"')
		m := p.s[p.i+1 : p.i+1+end]
		p.i += end + 2
		r, ok := a.parse(m)
		if !ok {
			return 0, fmt.Errorf("cannot lower %q", m)
		}
		return r, nil
	}
	p.i++ // (
	op := p.tok()
	var r mref
	args := func(n int) ([]mref, error) {
		var out []mref
		for range n {
			x, err := p.expr(a)
			if err != nil {
				return nil, err
			}
			out = append(out, x)
		}
		return out, nil
	}
	switch op {
	case "true":
		r = mTrue
	case "false":
		r = mFalse
	case "and", "or", "restrict":
		xs, err := args(2)
		if err != nil {
			return 0, err
		}
		switch op {
		case "and":
			r = a.and(xs[0], xs[1])
		case "or":
			r = a.or(xs[0], xs[1])
		default:
			r = a.restrict(xs[0], xs[1])
		}
	case "not", "noextras":
		xs, err := args(1)
		if err != nil {
			return 0, err
		}
		if op == "not" {
			r = a.not(xs[0])
		} else {
			r = a.withoutExtras(xs[0])
		}
	case "simp", "cplx":
		lo, err := p.bound()
		if err != nil {
			return 0, err
		}
		hi, err := p.bound()
		if err != nil {
			return 0, err
		}
		xs, err := args(1)
		if err != nil {
			return 0, err
		}
		if op == "simp" {
			r = a.simplifyPython(xs[0], lo, hi)
		} else {
			r = a.complexifyPython(xs[0], lo, hi)
		}
	default:
		return 0, fmt.Errorf("unknown op %q", op)
	}
	p.ws()
	if p.i >= len(p.s) || p.s[p.i] != ')' {
		return 0, fmt.Errorf("missing ) in %q", p.s)
	}
	p.i++
	return r, nil
}

func showSexpr(a *markerAlg, s string) (string, error) {
	r, err := evalSexpr(a, s)
	if err != nil {
		return "", err
	}
	if out := a.str(r); out != "" {
		return out, nil
	}
	return "true", nil
}

// TestUVMarkerAlgebra replays uv's output for each recorded expression.
func TestUVMarkerAlgebra(t *testing.T) {
	f, err := os.Open(filepath.Join("testdata", "uvmarkers.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	n, mixed := 0, 0
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		expr, want, ok := strings.Cut(line, "\t")
		if !ok {
			t.Fatalf("bad line %q", line)
		}
		n++
		a := newMarkerAlg()
		got, err := showSexpr(a, expr)
		if err != nil {
			t.Errorf("%s: %v", expr, err)
			continue
		}
		if a.mixed {
			// guget refuses these; uv simplifies by platform pairs.
			mixed++
			continue
		}
		if got != want {
			t.Errorf("%s\n got  %s\n want %s", expr, got, want)
		}
	}
	if n-mixed < 1000 {
		t.Fatalf("only %d expressions checked", n-mixed)
	}
	t.Logf("%d expressions, %d left to platform pairs", n, mixed)
}

// markerAtoms are the comparisons random expressions are built from. They
// leave out the platform pairs uv knows cannot meet (os_name with
// sys_platform, darwin with aarch64), which guget refuses to combine.
var markerAtoms = func() []string {
	var out []string
	for _, v := range []string{"3.7", "3.8", "3.9", "3.10", "3.11", "3.12", "3.13", "3.14", "3.11.5", "3.12.4", "3.8.1"} {
		for _, op := range []string{"<", "<=", ">", ">=", "==", "!="} {
			out = append(out, "python_full_version "+op+" '"+v+"'")
		}
		if strings.Count(v, ".") == 1 {
			for _, op := range []string{"<", "<=", ">", ">=", "==", "!="} {
				out = append(out, "python_version "+op+" '"+v+"'")
			}
			out = append(out, "python_full_version == '"+v+".*'", "python_full_version != '"+v+".*'")
		}
	}
	for _, v := range []string{"linux", "win32", "darwin", "cygwin"} {
		out = append(out, "sys_platform == '"+v+"'", "sys_platform != '"+v+"'")
	}
	out = append(out, "os_name == 'nt'", "os_name != 'nt'", "os_name == 'posix'", "platform_machine == 'aarch64'")
	for _, v := range []string{"x86_64", "AMD64", "arm64"} {
		out = append(out, "platform_machine == '"+v+"'", "platform_machine != '"+v+"'")
	}
	out = append(out, "platform_system == 'Windows'", "platform_system != 'Darwin'", "platform_system == 'FreeBSD'",
		"implementation_name == 'cpython'", "implementation_name != 'pypy'", "platform_python_implementation == 'CPython'",
		"platform_python_implementation != 'PyPy'", "extra == 'a'", "extra == 'b'", "extra != 'a'", "extra == 'c'")
	return out
}()

var markerBounds = []string{"U", "I:3.8", "I:3.9", "I:3.10", "I:3.11", "I:3.12", "E:3.12", "E:3.13", "E:4"}

// randomSexpr is a random expression of about depth levels.
func randomSexpr(r *rand.Rand, depth int) string {
	if depth == 0 || r.Intn(4) == 0 {
		return strconv.Quote(markerAtoms[r.Intn(len(markerAtoms))])
	}
	switch r.Intn(9) {
	case 0, 1, 2:
		return "(and " + randomSexpr(r, depth-1) + " " + randomSexpr(r, depth-1) + ")"
	case 3, 4, 5:
		return "(or " + randomSexpr(r, depth-1) + " " + randomSexpr(r, depth-1) + ")"
	case 6:
		return "(not " + randomSexpr(r, depth-1) + ")"
	case 7:
		return "(restrict " + randomSexpr(r, depth-1) + " " + randomSexpr(r, depth-1) + ")"
	}
	lo := markerBounds[r.Intn(6)]
	hi := []string{"U", "E:3.13", "E:4"}[r.Intn(3)]
	op := []string{"simp", "cplx"}[r.Intn(2)]
	return "(" + op + " " + lo + " " + hi + " " + randomSexpr(r, depth-1) + ")"
}

// fixedMarkerExprs are expressions recorded besides the random ones: the
// shapes uv.lock files show.
var fixedMarkerExprs = []string{
	`"python_version >= '3.8' and sys_platform == 'win32' or python_version < '3.8'"`,
	`(or "python_full_version < '3.8'" "python_full_version == '3.8.*'")`,
	`(simp I:3.7 U (and "python_full_version >= '3.7'" "python_full_version < '3.8'"))`,
	`(restrict "sys_platform == 'linux' and python_version < '3.11'" "sys_platform == 'linux'")`,
	`(or (and "python_full_version < '3.10'" "sys_platform == 'win32'") (and "python_full_version >= '3.10'" "sys_platform == 'linux'"))`,
	`"sys_platform != 'win32' and sys_platform != 'darwin'"`,
	`(or "python_full_version < '3.9'" "python_full_version >= '3.11'")`,
	`"(sys_platform != 'win32' and (sys_platform != 'cygwin' and platform_python_implementation != 'PyPy')) and extra == 'standard'"`,
	`"python_full_version <= '3.11.0a6' and extra == 'toml'"`,
	`"platform_system == 'Windows' or sys_platform == 'darwin'"`,
	`(simp I:3.10 E:4 "python_version < '3.11'")`,
	`(simp I:3.10 E:4 "python_version >= '3.11' and python_version < '3.13'")`,
	`(and "extra == 'a'" "extra != 'b'")`,
	`(or "extra == 'a'" (and "extra == 'b'" "sys_platform == 'linux'"))`,
	`"python_version == '3.9' or python_version == '3.11'"`,
	`"python_full_version >= '3.9' and python_full_version < '3.13' and sys_platform == 'linux' or python_full_version >= '3.13'"`,
}
