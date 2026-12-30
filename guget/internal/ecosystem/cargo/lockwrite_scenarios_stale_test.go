package cargo

import "github.com/nulifyer/guget/internal/ecosystem"

// Entries of the old Cargo.lock conflict with the edit, and Cargo's update
// writes a lockfile all the same: guget writes that one.

func init() { lockScenarios = append(lockScenarios, staleLockScenarios...) }

// heldTogether is a and b, whose versions each need one exact c.
func heldTogether() []lsCrate {
	return []lsCrate{
		crate("a 1.0.0", "c =1.0.0"), crate("a 1.1.0 late", "c =1.1.0"), crate("a 2.0.0 late", "c =1.1.0"),
		crate("b 1.0.0", "c =1.0.0"), crate("b 1.1.0 late", "c =1.1.0"),
		crate("c 1.0.0"), crate("c 1.1.0 late"),
		crate("e 1.0.0", "f =1.0.0"), crate("e 1.1.0 late", "f =1.1.0"), crate("f 1.0.0"), crate("f 1.1.0 late"),
	}
}

func staleToml(deps string) map[string]string {
	return map[string]string{"Cargo.toml": pkgToml("app", "0.1.0", "\n[dependencies]\n"+deps)}
}

// staleSpace is a workspace of the members one and two.
func staleSpace(members, one, two string) map[string]string {
	return map[string]string{
		"Cargo.toml":     "[workspace]\nmembers = [" + members + "]\nresolver = \"2\"\n",
		"one/Cargo.toml": pkgToml("one", "0.1.0", "\n[dependencies]\n"+one),
		"two/Cargo.toml": pkgToml("two", "0.1.0", "\n[dependencies]\n"+two),
	}
}

var staleLockScenarios = []lockScenario{
	{
		// The locked c holds each move alone, and neither together.
		name:   "stale-moves-together",
		log:    "c",
		crates: heldTogether(),
		files:  staleToml("a = \"1\"\nb = \"1\"\n"),
		moves:  append(refresh("a", "1.1.0"), refresh("b", "1.1.0")...),
		cargo:  []string{"update", "a", "b"},
	},
	{
		// The manifest pins f, so e cannot move and a and b still do.
		name:   "stale-moves-one-stays",
		log:    "c",
		crates: heldTogether(),
		files:  staleToml("a = \"1\"\nb = \"1\"\ne = \"1\"\nf = \"=1.0.0\"\n"),
		moves:  append(append(refresh("a", "1.1.0"), refresh("b", "1.1.0")...), refresh("e", "1.1.0")...),
		cargo:  []string{"update", "a", "b", "e"},
		stays:  "e stays at 1.0.0 in Cargo.lock: 1.1.0 does not fit the other locked crates",
	},
	{
		// b moves inside its requirement to let the edited a have its c.
		name:   "stale-companion-moves",
		log:    "b, c",
		crates: heldTogether(),
		files:  staleToml("a = \"1\"\nb = \"1\"\n"),
		edits:  staleToml("a = \"2.0.0\"\nb = \"1\"\n"),
		moves:  pin("a", "2.0.0"),
	},
	{
		name:   "stale-nothing-fits",
		crates: heldTogether(),
		files:  staleToml("a = \"1\"\nb = \"=1.0.0\"\n"),
		edits:  staleToml("a = \"2.0.0\"\nb = \"=1.0.0\"\n"),
		moves:  pin("a", "2.0.0"),
		refuse: "no versions fit together: no version of c fits",
	},
	{
		name:   "stale-other-member-keeps",
		log:    "b, c",
		crates: heldTogether(),
		files:  staleSpace(`"one", "two"`, "a = \"1\"\n", "b = \"1\"\n"),
		edits:  staleSpace(`"one", "two"`, "a = \"2.0.0\"\n", "b = \"1\"\n"),
		moves:  pin("a", "2.0.0"),
	},
	{
		// The lockfile was behind before the edit: a requirement it does not
		// meet, and a member that is not there any more.
		name:   "stale-before-the-edit",
		log:    "b, c",
		crates: heldTogether(),
		files:  staleSpace(`"one", "two"`, "a = \"1\"\nb = \"1\"\n", "e = \"1\"\n"),
		edits:  staleSpace(`"one"`, "a = \"1\"\nb = \"1.1\"\n", "e = \"1\"\n"),
		moves:  refresh("a", "1.1.0"),
		cargo:  precise("a@1.0.0", "1.1.0"),
	},
	{
		// The package was renamed since.
		name:   "stale-renamed-package",
		log:    "b, c",
		crates: heldTogether(),
		files:  staleToml("a = \"1\"\nb = \"1\"\n"),
		edits:  map[string]string{"Cargo.toml": pkgToml("app2", "0.1.0", "\n[dependencies]\na = \"2.0.0\"\nb = \"1\"\n")},
		moves:  []ecosystem.LockMove{{Name: "a", Version: "2.0.0"}},
	},
}
