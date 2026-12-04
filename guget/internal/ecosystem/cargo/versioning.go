package cargo

import (
	"fmt"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// Versioning is Cargo's version rules: SemVer 2.0 precedence, and version
// requirements as Cargo reads them. Specs guget can rewrite are one version
// with an optional ^, ~, =, or >= operator.
type Versioning struct{}

func (a *Adapter) Versioning() ecosystem.Versioning { return Versioning{} }

// Compare orders two versions. Partial versions such as "1.2" count the
// missing parts as zero.
func (Versioning) Compare(a, b string) (int, bool) {
	va, err1 := parseLenient(a)
	vb, err2 := parseLenient(b)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return compareVersions(va, vb), true
}

// Floor is the version the requirement is written at: the version of its
// first lower bound, as written ("1.2" for "~1.2"). It is empty for "*",
// a wildcard, or a requirement with no lower bound.
func (Versioning) Floor(spec string) string {
	r, err := parseReq(spec)
	if err != nil || r.star {
		return ""
	}
	for _, c := range r.comparators {
		if c.v.wildcard {
			return ""
		}
	}
	for _, c := range r.comparators {
		switch c.op {
		case opCaret, opTilde, opExact, opGreaterEq:
			return c.text
		}
	}
	return ""
}

// Rewrite moves a single-version requirement to version, keeping its
// operator: "1.2" stays bare, "^1.2" stays a caret, "~1.2" a tilde.
func (Versioning) Rewrite(spec, version string) (string, bool) {
	c, ok := rewritable(spec)
	if !ok {
		return "", false
	}
	return c.prefix + version, true
}

// rewritable returns the one comparator of spec when guget can rewrite it.
func rewritable(spec string) (comparator, bool) {
	r, err := parseReq(spec)
	if err != nil || r.star || len(r.comparators) != 1 {
		return comparator{}, false
	}
	c := r.comparators[0]
	if c.v.wildcard {
		return comparator{}, false
	}
	switch c.op {
	case opCaret, opTilde, opExact, opGreaterEq:
		return c, true
	}
	return comparator{}, false
}

// editSupport says whether guget can rewrite spec, and why not.
func editSupport(spec string) ecosystem.EditSupport {
	if _, ok := rewritable(spec); ok {
		return ecosystem.EditSupport{Supported: true}
	}
	r, err := parseReq(spec)
	switch {
	case strings.TrimSpace(spec) == "":
		return ecosystem.EditSupport{Reason: "no version is declared"}
	case err != nil:
		return ecosystem.EditSupport{Reason: fmt.Sprintf("%q is not a version requirement Cargo accepts", spec)}
	case r.star || (len(r.comparators) == 1 && r.comparators[0].v.wildcard):
		return ecosystem.EditSupport{Reason: fmt.Sprintf("%q is a wildcard guget cannot rewrite", spec)}
	}
	return ecosystem.EditSupport{Reason: fmt.Sprintf("%q is a range guget cannot rewrite", spec)}
}
