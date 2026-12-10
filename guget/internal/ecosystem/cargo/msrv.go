package cargo

import (
	"fmt"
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

// String is v as Cargo writes it: "1.70", or "1.70.1" with a patch.
func (v rustVersion) String() string {
	if v.patch != 0 {
		return fmt.Sprintf("%d.%d.%d", v.major, v.minor, v.patch)
	}
	return fmt.Sprintf("%d.%d", v.major, v.minor)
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
// resolver 3, the first to prefer versions whose rust-version fits by
// default: from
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

// rustLimit is what Load found about a workspace's Rust: the rust-version
// of every package in it that declares one (nil when none does, or the
// configuration says "allow"), and whether Cargo's resolver needs
// resolver.incompatible-rust-versions = "fallback" to weigh them as guget
// does (workspaceRust).
type rustLimit struct {
	versions []rustVersion
	fallback bool
}

// rustVersionsOf is what Load found for project: the rust-version of every
// package in its workspace that declares one, or nil when none does or the
// configuration tells Cargo to ignore them.
func (a *Adapter) rustVersionsOf(project ecosystem.Project) []rustVersion {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rust[project.Manifest].versions
}

// fallbackEnv asks Cargo to prefer versions whose rust-version fits, as
// resolver 3 does by default; Cargo before 1.84 ignores it.
const fallbackEnv = "CARGO_RESOLVER_INCOMPATIBLE_RUST_VERSIONS=fallback"

// restoreEnv is the environment of the cargo commands that resolve
// project's lockfile in a restore: fallbackEnv where the workspace declares
// a rust-version that its resolver would not weigh, so that Cargo locks
// versions the rust-version allows, as u chose them. Nil otherwise. It is
// a Command's ShownEnv: the variable decides which versions Cargo locks,
// so the log writes it with the command.
func (a *Adapter) restoreEnv(project ecosystem.Project) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.rust[project.Manifest].fallback {
		return []string{fallbackEnv}
	}
	return nil
}
