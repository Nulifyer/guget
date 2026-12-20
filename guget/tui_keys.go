package main

// Main key aliases, help labels, and descriptions share one definition. Overlay
// keys remain beside their modal handlers because their actions depend on mode.
type mainKeyBinding struct {
	key     string
	aliases []string
	label   string
	// description is the one-line answer; detail holds the notes help
	// lists beneath it, one to a line.
	description string
	detail      []string
	section     string
	// others and othersDetail, when set, replace description and detail
	// in a workspace with projects outside NuGet, so each key has one
	// entry whatever the ecosystems.
	others       string
	othersDetail []string
	// othersOnly keys are listed only in such a workspace.
	othersOnly bool
}

// keyHelpRow is one help entry: a key or a legend label, its one-line
// answer, and the notes beneath it.
type keyHelpRow struct {
	key, text string
	detail    []string
}

type keyHelpSection struct {
	title string
	rows  []keyHelpRow
}

const packageActions = "Package actions  (packages panel)"

// rowScope says which projects u, a, and the version picker's u change.
const rowScope = "the selected project, or from All Projects every project in the row"

var mainKeyBindings = []mainKeyBinding{
	{key: "tab", label: "tab", description: "focus next panel", section: "Navigation"},
	{key: "shift+tab", label: "shift+tab", description: "focus previous panel", section: "Navigation"},
	{key: "up", aliases: []string{"k"}, label: "↑ / k", description: "move up in list", section: "Navigation"},
	{key: "down", aliases: []string{"j"}, label: "↓ / j", description: "move down in list", section: "Navigation"},
	{key: "pgup", label: "pgup / pgdn", description: "move a page up or down in the list", section: "Navigation"},
	{key: "pgdown", section: "Navigation"},
	{key: "home", aliases: []string{"g"}, label: "home / end", description: "move to the first or last row", section: "Navigation",
		detail: []string{"g and G too"}},
	{key: "end", aliases: []string{"G"}, section: "Navigation"},
	{key: "enter", label: "enter", description: "focus the packages panel; on a package, its detail", section: "Navigation",
		detail: []string{"under 120 columns, the detail replaces the Projects panel while focused"}},
	{key: "u", label: "u", description: "update to the update target", section: packageActions,
		detail: []string{rowScope, "the cursor stays on the row"}},
	{key: "U", label: "U", description: "the same, in all projects", section: packageActions,
		others: "the same, in every project that declares it", othersDetail: []string{"projects of the package's ecosystem only"}},
	{key: "a", label: "a", description: "update to latest stable, whatever the frameworks", section: packageActions,
		detail:       []string{"the same projects as u; the cursor stays on the row"},
		others:       "update to latest stable, whatever the platform can use",
		othersDetail: []string{"the same projects as u"}},
	{key: "A", label: "A", description: "the same, in all projects", section: packageActions,
		others: "the same, in every project that declares it", othersDetail: []string{"projects of the package's ecosystem only"}},
	{key: "ctrl+u", label: "ctrl+u", description: "update all outdated packages shown to the update target", section: packageActions},
	{key: "ctrl+a", label: "ctrl+a", description: "the same, to latest stable", section: packageActions,
		detail: []string{
			"both ask once first, and follow the ecosystem filter and the selected project",
			"both move a pinned range only inside it, and skip pins and read-only rows",
		}},
	{key: "v", label: "v", description: "pick a specific version from the list", section: packageActions,
		others: "pick a version the registry publishes", othersDetail: []string{"a range keeps its style: ^18.2.0 becomes ^19.0.0"}},
	{key: "d", label: "d", description: "remove the selected reference", section: packageActions,
		detail:       []string{"from All Projects, in every project", "a reference a props file declares is removed from the props file's row"},
		others:       "remove the selected package",
		othersDetail: []string{"from All Projects, in every project of its ecosystem", "a reference a props file declares is removed from the props file's row"}},
	{key: "t", label: "t", description: "show declared dependency tree for package", section: packageActions,
		others: "show what the installed version declares"},
	{key: "n", label: "n", description: "view release notes (GitHub or NuGet)", section: packageActions,
		others: "view release notes (GitHub releases, or NuGet's)"},
	{key: "o", label: "o / O", description: "cycle sort order / change sort direction", section: packageActions},
	{key: "O", section: packageActions},
	{key: "ctrl+r", label: "ctrl+r", description: "reload projects from disk", section: "Project actions"},
	{key: "r", label: "r", description: "run dotnet restore on the selected project", section: "Project actions",
		detail: []string{
			"on all projects from All Projects or a props file",
			"also on the projects that unrestored edits affect",
		},
		others: "restore the selected project with its package manager",
		othersDetail: []string{
			"dotnet restore, npm install, uv sync, libman restore",
			"from All Projects or a props file, what R does",
		}},
	{key: "R", label: "R", description: "run dotnet restore on all projects", section: "Project actions",
		others: "restore every project with its package manager", othersDetail: []string{"the same commands, whatever e shows"}},
	{key: "T", label: "T", description: "show the project's package graph", section: "Project actions",
		detail: []string{"on All Projects, every project's, with the projects as roots"},
		others: "show the project's package graph", othersDetail: []string{"on All Projects, every project's, with the projects as roots"}},
	{key: "/", label: "/", description: "search NuGet and add a package", section: "Project actions",
		others: "search the project's registries and add a package",
		othersDetail: []string{
			"tab picks the ecosystem",
			"ctrl+s picks the source where the manifest names one (LibMan providers, Cargo registries)",
		}},
	{key: "e", label: "e / E", description: "show only the next / previous ecosystem", section: "View toggles", othersOnly: true},
	{key: "[", label: "[ / ]", description: "shrink / grow the focused panel", section: "View toggles"},
	{key: "]", section: "View toggles"},
	{key: "l", label: "l", description: "log: panel, full screen, hidden", section: "View toggles"},
	{key: "s", label: "s", description: "toggle sources panel", section: "View toggles",
		others: "show every ecosystem's sources", othersDetail: []string{"URLs show without their credentials"}},
	{key: "?", label: "?", description: "toggle this help", section: "View toggles"},
	{key: "ctrl+x", label: "ctrl+x", description: "dismiss Guget update notice for this release", section: "View toggles"},
	{key: "esc", label: "esc", description: "stop running commands and clear queued changes", section: "View toggles",
		detail: []string{
			"stops the processes the commands started too",
			"with nothing running: leave the full-screen log or go back from a focused detail to the packages, else clear the status row",
			"closes an overlay; never quits",
		}},
	{key: "ctrl+c", aliases: []string{"q"}, label: "q / ctrl+c", description: "quit, stopping running commands", section: "View toggles",
		detail: []string{"ctrl+c also quits from overlays"}},
}

func mainKey(key string) string {
	for _, binding := range mainKeyBindings {
		if key == binding.key {
			return binding.key
		}
		for _, alias := range binding.aliases {
			if key == alias {
				return binding.key
			}
		}
	}
	return key
}

// tagHelp is the tag legend, which help shows only when the workspace has
// rows outside NuGet, whose tags these are.
func tagHelp() keyHelpSection {
	tags := keyHelpSection{title: "Tags"}
	for _, t := range roleTags {
		tags.rows = append(tags.rows, keyHelpRow{key: t.tag, text: t.means})
	}
	for _, t := range viaTags {
		tags.rows = append(tags.rows, keyHelpRow{key: t.tag, text: t.means})
	}
	tags.rows = append(tags.rows, keyHelpRow{key: "ro", text: "read-only: Guget cannot edit this version"})
	return tags
}

// updateRulesHelp is what u and a write in a workspace with projects
// outside NuGet: the rules too long for the keys' own entries. Under the
// stable update target, u there writes what a does.
func updateRulesHelp(policy UpdateTarget) keyHelpSection {
	rules := keyHelpSection{title: "Update rules  (u / a)"}
	if policy == UpdateTargetStable {
		rules.rows = []keyHelpRow{
			{key: "range", text: "keeps its style: ^1.2.3 becomes ^2.0.0"},
			{key: "pin", text: "going past a pin or a pinned range asks first"},
		}
		return rules
	}
	rules.rows = []keyHelpRow{
		{key: "update target", text: "the newest version the project can use", detail: []string{
			"by its frameworks, engines.node, rust-version, requires-python, go line, or Java release",
		}},
		{key: "range", text: "u goes past it and across majors", detail: []string{
			"it keeps its style, with u and with a: ^1.2.3 becomes ^2.0.0",
		}},
		{key: "pinned range", text: "a range narrowed on purpose", detail: []string{
			"~1.2.3, 1.2.x, ~=1.4, an upper bound",
			"u stays inside it, and asks first when only a version past it is newer",
			"a asks before going past a pin or a pinned range",
		}},
		{key: "Go", text: "u stays on the module's major"},
		{key: "LibMan", text: "u identifies a library that has no version", detail: []string{
			"one copied into wwwroot/lib, or one libman.json names with no version",
			"u checks the files against the CDNs and asks before adding it to libman.json as it is, one row at a time",
		}},
	}
	return rules
}

// mainKeyHelpSections are the main screen's keys, one entry each. others
// is set in a workspace with projects outside NuGet, where the update
// rules follow the package actions.
func mainKeyHelpSections(others bool, policy UpdateTarget) []keyHelpSection {
	var sections []keyHelpSection
	for _, binding := range mainKeyBindings {
		if (binding.othersOnly && !others) || binding.label == "" {
			// A key without a label shares the entry before it.
			continue
		}
		row := keyHelpRow{key: binding.label, text: binding.description, detail: binding.detail}
		if others && binding.others != "" {
			row.text, row.detail = binding.others, binding.othersDetail
		}
		if others && binding.key == "u" {
			row.detail = []string{rowScope, "the cursor stays on the row", "what it writes: Update rules, below"}
			if policy == UpdateTargetStable {
				row.text = "update to the latest stable version, as update-target is stable"
			}
		}
		if len(sections) == 0 || sections[len(sections)-1].title != binding.section {
			if others && len(sections) > 0 && sections[len(sections)-1].title == packageActions {
				sections = append(sections, updateRulesHelp(policy))
			}
			sections = append(sections, keyHelpSection{title: binding.section})
		}
		section := &sections[len(sections)-1]
		section.rows = append(section.rows, row)
	}
	return sections
}
