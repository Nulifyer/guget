package npm

import (
	"fmt"
	"regexp"
	"strings"
)

// npm resolves a lockfile whose packages' peer dependencies disagree with
// what the project now asks for by overriding them, and says so only in
// warnings; the command succeeds. The next install that resolves the tree
// afresh may then refuse it with ERESOLVE. npm 7 and later print, for each
// peer it overrode (captured in testdata/peers):
//
//	npm warn ERESOLVE overriding peer dependency
//	npm warn While resolving: shop-client@0.1.0
//	npm warn Found: react@18.2.0
//	...
//	npm warn Could not resolve dependency:
//	npm warn peer react@"^18.0.0" from @tanstack/react-query@5.24.1
//
// or "Conflicting peer dependency: react@18.3.1" followed by the peer's
// lines. npm 6 printed "npm WARN @tanstack/react-query@5.24.1 requires a
// peer of react@^18.0.0 but none is installed." and npm ls "peer dep
// missing: react@^18.0.0, required by @tanstack/react-query@5.24.1".

// npmPeerLine is a peer requirement in npm's warning: peer react@"^18.0.0"
// from @tanstack/react-query@5.24.1.
var npmPeerLine = regexp.MustCompile(`^peer\s+(\S+?)@"([^"]*)" from (\S+)$`)

// npmPeerOf is npm 6's warning: X requires a peer of react@^18.0.0 but
// none is installed.
var npmPeerOf = regexp.MustCompile(`^(\S+) requires a peer of (\S+?)@(\S+) but`)

// npmPeerMissing is npm ls's problem: peer dep missing: react@^18.0.0,
// required by @tanstack/react-query@5.24.1.
var npmPeerMissing = regexp.MustCompile(`peer dep missing: (\S+?)@([^,\s]+), required by (\S+)`)

// peerWarnings is what a successful npm run's output says about peer
// dependencies it overrode, for a lockfile update's result: "npm warns:
// @tanstack/react-query needs peer react@^18.0.0 (+1 more); …". Empty when
// npm printed no peer warning.
func peerWarnings(output []string) string {
	type need struct{ from, peer string }
	var needs []need
	add := func(from, name, spec string) {
		n := need{packageName(from), name + "@" + spec}
		for _, seen := range needs {
			if seen == n {
				return
			}
		}
		needs = append(needs, n)
	}
	warned := false
	for i, line := range output {
		rest, ok := cutNPMWarn(line)
		if !ok {
			continue
		}
		switch {
		case strings.Contains(rest, "ERESOLVE overriding peer dependency"), strings.HasPrefix(rest, "Conflicting peer dependency"):
			warned = true
		case rest == "Could not resolve dependency:" && i+1 < len(output):
			next, _ := cutNPMWarn(output[i+1])
			if m := npmPeerLine.FindStringSubmatch(strings.TrimSpace(next)); m != nil {
				add(m[3], m[1], m[2])
			}
		}
		if m := npmPeerOf.FindStringSubmatch(rest); m != nil {
			warned = true
			add(m[1], m[2], m[3])
		}
		if m := npmPeerMissing.FindStringSubmatch(rest); m != nil {
			warned = true
			add(m[3], m[1], m[2])
		}
	}
	if !warned || len(needs) == 0 {
		return ""
	}
	text := fmt.Sprintf("npm warns: %s needs peer %s", needs[0].from, needs[0].peer)
	if len(needs) > 1 {
		text += fmt.Sprintf(" (+%d more)", len(needs)-1)
	}
	return text + "; npm overrode the peer dependency to update the lockfile, and a later npm install may refuse it (ERESOLVE) until the packages agree"
}

// cutNPMWarn strips npm's warning prefix, "npm warn " (npm 9 and later) or
// "npm WARN " (before), from line.
func cutNPMWarn(line string) (string, bool) {
	for _, prefix := range []string{"npm warn ", "npm WARN "} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return rest, true
		}
	}
	return "", false
}
