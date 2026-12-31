package npm

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/npm/npmsemver"
)

// peerRules are the settings with which a project tells its package
// manager to accept a peer dependency that does not match. Blockers
// leaves out what they accept.
//
//   - npm's legacy-peer-deps makes npm ignore peerDependencies when it
//     builds the tree, so no peer holds an update back.
//   - pnpm's peerDependencyRules.allowAny names peers that any version
//     satisfies, and allowedVersions names versions of a peer that count
//     as matching, for every package or for one parent ("react",
//     "button>react", "button@2>react"). See filter_peer_issues in pnpm's
//     deps-inspection-peers.
//
// For a declared package, pnpm's strictPeerDependencies does not change what
// blocks, only whether an install fails over it (refused), and npm's
// strict-peer-deps changes nothing: npm fails over the project's own
// declarations without it. With either, the peers of the packages no project
// declares block too (deep). pnpm's autoInstallPeers and
// peerDependencyRules.ignoreMissing change nothing here.
type peerRules struct {
	// legacy is npm's legacy-peer-deps.
	legacy bool
	// force is npm's force: it installs a tree with unmet peers.
	force bool
	// refused reports that an install fails over a declared package that
	// does not match a peer: npm's does without force, and pnpm's under
	// strictPeerDependencies. The other tools warn.
	refused bool
	// deep reports that it fails over an undeclared package too: npm's does
	// under strict-peer-deps, without force, and pnpm's whenever refused is
	// set. strict is npm's setting.
	deep, strict bool
	// allowAny are pnpm's allowAny patterns.
	allowAny []string
	// allowed are pnpm's allowedVersions entries.
	allowed []allowedPeer
}

// allowedPeer is one allowedVersions entry: ranges of peer that count as
// matching, under every package when parent is empty, or else under the
// versions of parent that parentRange matches (every version when it is
// empty).
type allowedPeer struct {
	parent, parentRange, peer string
	ranges                    []string
}

// accepts reports whether the rules accept any version of the peer name.
func (r peerRules) accepts(name string) bool {
	if r.legacy {
		return true
	}
	for _, pattern := range r.allowAny {
		if globMatch(pattern, name) {
			return true
		}
	}
	return false
}

// allowedFor lists the ranges of the peer name that count as matching
// for version parentVersion of the package parent, beyond the range the
// package states.
func (r peerRules) allowedFor(parent, parentVersion, name string) []npmsemver.Range {
	var out []npmsemver.Range
	for _, rule := range r.allowed {
		if rule.peer != name {
			continue
		}
		if rule.parent != "" {
			if rule.parent != parent {
				continue
			}
			if rule.parentRange != "" {
				want, err := npmsemver.ParseRangeLoose(rule.parentRange)
				v, verr := npmsemver.Parse(parentVersion)
				if err != nil || verr != nil || !want.Satisfies(v) {
					continue
				}
			}
		}
		for _, text := range rule.ranges {
			if parsed, err := npmsemver.ParseRangeLoose(text); err == nil {
				out = append(out, parsed)
			}
		}
	}
	return out
}

// parseAllowedPeer reads one allowedVersions entry. The selector's parent
// ends at the first ">" that does not follow a space, "|" or "@", so that
// the ">" of a range such as "button@>=2>react" stays in the parent, as
// pnpm's split_parent_selector reads it.
func parseAllowedPeer(selector, ranges string) allowedPeer {
	rule := allowedPeer{ranges: strings.Split(ranges, "||")}
	for i := range rule.ranges {
		rule.ranges[i] = strings.TrimSpace(rule.ranges[i])
	}
	target := selector
	for i := 1; i < len(selector); i++ {
		if selector[i] == '>' && !strings.ContainsRune(" |@", rune(selector[i-1])) {
			rule.parent, rule.parentRange = splitDescriptor(strings.TrimSpace(selector[:i]))
			target = selector[i+1:]
			break
		}
	}
	rule.peer, _ = splitDescriptor(strings.TrimSpace(target))
	return rule
}

// applyPnpmPeerRules reads peerDependencyRules from the pnpm workspace
// at or above dir: pnpm-workspace.yaml, and for pnpm 10 and earlier
// (legacy) the pnpm field of the root package.json too.
func applyPnpmPeerRules(cfg *registryConfig, dir string, legacy bool) {
	root := pnpmWorkspaceDir(dir)
	if data, err := os.ReadFile(filepath.Join(root, "pnpm-workspace.yaml")); err == nil {
		doc := parseYAMLite(data)
		if strict := doc.get("strictPeerDependencies"); strict != nil {
			cfg.peers.refused = strict.scalar == "true"
		}
		cfg.peers.allowAny = append(cfg.peers.allowAny, doc.list("peerDependencyRules", "allowAny")...)
		node := doc.get("peerDependencyRules", "allowedVersions")
		if node != nil && !node.isMap {
			node = parseFlowMapping(node.scalar)
		}
		if node != nil {
			for _, key := range node.keys {
				cfg.peers.allowed = append(cfg.peers.allowed, parseAllowedPeer(key, node.values[key].scalar))
			}
		}
	}
	if !legacy {
		return
	}
	data, err := os.ReadFile(filepath.Join(root, "package.json"))
	if err != nil {
		return
	}
	var m struct {
		Pnpm struct {
			Rules struct {
				AllowAny        []string          `json:"allowAny"`
				AllowedVersions map[string]string `json:"allowedVersions"`
			} `json:"peerDependencyRules"`
		} `json:"pnpm"`
	}
	if json.Unmarshal(data, &m) != nil {
		return
	}
	cfg.peers.allowAny = append(cfg.peers.allowAny, m.Pnpm.Rules.AllowAny...)
	for selector, ranges := range m.Pnpm.Rules.AllowedVersions {
		cfg.peers.allowed = append(cfg.peers.allowed, parseAllowedPeer(selector, ranges))
	}
}
