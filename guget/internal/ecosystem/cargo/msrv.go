package cargo

import (
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// rustVersion is a package.rust-version: "1.70", "1.70.0", or "1", with
// missing parts read as 0.
type rustVersion struct{ major, minor, patch uint64 }

func parseRustVersion(s string) (rustVersion, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return rustVersion{}, false
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		return rustVersion{}, false
	}
	var n [3]uint64
	for i, p := range parts {
		v, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return rustVersion{}, false
		}
		n[i] = v
	}
	return rustVersion{n[0], n[1], n[2]}, true
}

// compatibleWith reports whether a package that needs need builds with
// rust, as Cargo's RustVersion::is_compatible_with decides: the same major
// version, and need no newer than rust.
func (need rustVersion) compatibleWith(rust rustVersion) bool {
	if need.major != rust.major {
		return false
	}
	if need.minor != rust.minor {
		return need.minor < rust.minor
	}
	return need.patch <= rust.patch
}

// rustFits counts the workspace's rust versions a published version is
// compatible with. A version that states no rust-version fits them all.
func rustFits(need *rustVersion, rust []rustVersion) int {
	if need == nil {
		return len(rust)
	}
	n := 0
	for _, r := range rust {
		if need.compatibleWith(r) {
			n++
		}
	}
	return n
}

// rustVersionOf is m's rust-version, inherited from the workspace root when
// it says rust-version.workspace = true.
func rustVersionOf(m, root *manifest) (rustVersion, bool) {
	if m == nil {
		return rustVersion{}, false
	}
	if m.rustVersionFromWorkspace {
		if root == nil {
			return rustVersion{}, false
		}
		return parseRustVersion(root.wsRustVersion)
	}
	return parseRustVersion(m.rustVersion)
}

// rustVersionText is m's rust-version as written, inherited from the
// workspace root when it says rust-version.workspace = true; empty when it
// declares none that parses.
func rustVersionText(m, root *manifest) string {
	if m == nil || !m.hasPackage {
		return ""
	}
	text := m.rustVersion
	if m.rustVersionFromWorkspace {
		if root == nil {
			return ""
		}
		text = root.wsRustVersion
	}
	text = strings.TrimSpace(text)
	if _, ok := parseRustVersion(text); !ok {
		return ""
	}
	return text
}

// honorsRustVersion reports whether the workspace whose root is m uses
// resolver 3, the first to prefer versions whose rust-version fits: from
// resolver in [workspace] or [package], or else from an edition of 2024 or
// later. A virtual root without resolver uses resolver 1. See
// Workspace::set_resolve_behavior in cargo's workspace.rs.
func honorsRustVersion(m *manifest) bool {
	if m == nil {
		return false
	}
	resolver := m.wsResolver
	if resolver == "" {
		resolver = m.resolver
	}
	if resolver != "" {
		return resolver == "3"
	}
	if !m.hasPackage {
		return false
	}
	edition := m.edition
	if m.editionFromWorkspace {
		edition = m.wsEdition
	}
	return len(edition) == 4 && edition >= "2024"
}

// rustVersionsOf is what Load found for project: the rust-version of every
// package in its workspace that declares one, or nil when none does or the
// resolver does not honor rust-version.
func (a *Adapter) rustVersionsOf(project ecosystem.Project) []rustVersion {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rust[project.Manifest]
}
