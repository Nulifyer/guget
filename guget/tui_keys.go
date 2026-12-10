package main

// Main key aliases, help labels, and descriptions share one definition. Overlay
// keys remain beside their modal handlers because their actions depend on mode.
type mainKeyBinding struct {
	key         string
	aliases     []string
	label       string
	description string
	section     string
	// others, when set, replaces description in a workspace with projects
	// outside NuGet, so each key has one entry whatever the ecosystems.
	others string
	// othersOnly keys are listed only in such a workspace.
	othersOnly bool
}

type keyHelpSection struct {
	title string
	rows  [][2]string
}

const packageActions = "Package actions  (packages panel)"

var mainKeyBindings = []mainKeyBinding{
	{key: "tab", label: "tab", description: "focus next panel", section: "Navigation"},
	{key: "shift+tab", label: "shift+tab", description: "focus previous panel", section: "Navigation"},
	{key: "up", aliases: []string{"k"}, label: "↑ / k", description: "move up in list", section: "Navigation"},
	{key: "down", aliases: []string{"j"}, label: "↓ / j", description: "move down in list", section: "Navigation"},
	{key: "pgup", label: "pgup / pgdn", description: "move a page up or down in the list", section: "Navigation"},
	{key: "pgdown", section: "Navigation"},
	{key: "home", aliases: []string{"g"}, label: "home / end", description: "move to the first or last row; g and G too", section: "Navigation"},
	{key: "end", aliases: []string{"G"}, section: "Navigation"},
	{key: "enter", label: "enter", description: "focus the packages panel; on a package, its detail (a terminal under 100 columns shows the detail only then)", section: "Navigation"},
	{key: "u", label: "u", description: "update to the update target; keep row (selected project, or every project in the row from All Projects)", section: packageActions,
		others: "update to the update target: the newest version the project can use (its frameworks, engines.node, rust-version, or requires-python), past the range and across majors, the range keeping its style; a range narrowed on purpose (~1.2.3, 1.2.x, ~=1.4, an upper bound) is pinned: u stays inside it, and asks first when only a version past it is newer; Go stays on the module's major; on a LibMan library copied into wwwroot/lib, or one libman.json names with no version, u checks the files against the CDNs and asks before adding it to libman.json as it is, one row at a time; keep row (selected project, or every project in the row from All Projects)"},
	{key: "U", label: "U", description: "update the selected package to the update target in all projects", section: packageActions,
		others: "update the selected package to the update target in every project of its ecosystem that declares it"},
	{key: "a", label: "a", description: "update to latest stable, whatever the frameworks; keep row (selected project, or every project in the row from All Projects)", section: packageActions,
		others: "update to latest stable, whatever the project's platform can use; another ecosystem's range keeps its style, ^1.2.3 becomes ^2.0.0, and going past a pin or a pinned range asks first (selected project, or every project in the row from All Projects)"},
	{key: "A", label: "A", description: "update the selected package to latest stable, whatever the frameworks, in all projects", section: packageActions,
		others: "update the selected package to latest stable in every project of its ecosystem that declares it"},
	{key: "ctrl+u", label: "ctrl+u / ctrl+a", description: "update every outdated package shown to the update target / latest stable, after one confirmation; follows the ecosystem filter and the selected project, moves a pinned range only inside it, and skips pins and read-only rows", section: packageActions},
	{key: "ctrl+a", section: packageActions},
	{key: "v", label: "v", description: "pick a specific version from the list", section: packageActions,
		others: "pick a version the registry publishes; the range keeps its style"},
	{key: "d", label: "d", description: "remove selected reference (every project from All Projects; a props row must hold it)", section: packageActions,
		others: "remove the selected package (every project of its ecosystem from All Projects; a props row must hold it)"},
	{key: "t", label: "t", description: "show declared dependency tree for package", section: packageActions,
		others: "show what the installed version declares"},
	{key: "n", label: "n", description: "view release notes (GitHub or NuGet)", section: packageActions,
		others: "view release notes (GitHub releases, or NuGet's)"},
	{key: "o", label: "o", description: "cycle sort order", section: packageActions},
	{key: "O", label: "O", description: "change sort direction", section: packageActions},
	{key: "ctrl+r", label: "ctrl+r", description: "reload projects from disk", section: "Project actions"},
	{key: "r", label: "r", description: "run dotnet restore (selected project, or all from All Projects or a props file; plus projects that unrestored edits affect)", section: "Project actions",
		others: "restore the selected project with its package manager (dotnet restore, npm install, uv sync, libman restore); from All Projects or a props file, what R does"},
	{key: "R", label: "R", description: "run dotnet restore (all projects)", section: "Project actions",
		others: "restore every project with its package manager (dotnet restore, npm install, uv sync, libman restore), whatever e shows"},
	{key: "T", label: "T", description: "show full transitive dependency tree", section: "Project actions",
		others: "show the selected project's resolved dependency graph"},
	{key: "/", label: "/", description: "search NuGet and add a package", section: "Project actions",
		others: "search the project's registries and add a package; tab picks the ecosystem, and ctrl+s the source where the manifest names one (LibMan providers, Cargo registries)"},
	{key: "e", label: "e / E", description: "show only the next / previous ecosystem", section: "View toggles", othersOnly: true},
	{key: "[", label: "[", description: "shrink focused panel", section: "View toggles"},
	{key: "]", label: "]", description: "grow focused panel", section: "View toggles"},
	{key: "l", label: "l", description: "log: panel, full screen, hidden", section: "View toggles"},
	{key: "s", label: "s", description: "toggle sources panel", section: "View toggles",
		others: "toggle every ecosystem's sources, without credentials"},
	{key: "?", label: "?", description: "toggle this help", section: "View toggles"},
	{key: "ctrl+x", label: "ctrl+x", description: "dismiss Guget update notice for this release", section: "View toggles"},
	{key: "esc", label: "esc", description: "stop running commands and the processes they started, and clear queued changes; else leave the full-screen log or go back from a focused detail to the packages, else clear the status row. Closes an overlay. Never quits", section: "View toggles"},
	{key: "ctrl+c", aliases: []string{"q"}, label: "q / ctrl+c", description: "quit, stopping running commands; ctrl+c also quits from overlays", section: "View toggles"},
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
		tags.rows = append(tags.rows, [2]string{t.tag, t.means})
	}
	for _, t := range viaTags {
		tags.rows = append(tags.rows, [2]string{t.tag, t.means})
	}
	tags.rows = append(tags.rows, [2]string{"ro", "read-only: Guget cannot edit this version"})
	return tags
}

// mainKeyHelpSections are the main screen's keys, one entry each. others
// is set in a workspace with projects outside NuGet; under the stable
// update target, u there writes what a does.
func mainKeyHelpSections(others bool, policy UpdateTarget) []keyHelpSection {
	var sections []keyHelpSection
	for _, binding := range mainKeyBindings {
		if (binding.othersOnly && !others) || binding.label == "" {
			// A key without a label shares the entry before it.
			continue
		}
		description := binding.description
		if others && binding.others != "" {
			description = binding.others
		}
		if others && binding.key == "u" && policy == UpdateTargetStable {
			description = "update to the latest stable version, as update-target is stable; keep row (selected project, or every project in the row from All Projects)"
		}
		if len(sections) == 0 || sections[len(sections)-1].title != binding.section {
			sections = append(sections, keyHelpSection{title: binding.section})
		}
		section := &sections[len(sections)-1]
		section.rows = append(section.rows, [2]string{binding.label, description})
	}
	return sections
}
