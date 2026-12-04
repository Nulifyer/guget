package main

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	style "github.com/nulifyer/guget/internal/ui/style"
)

// projectItems lists All Projects, the NuGet projects, and every other
// ecosystem's projects, limited to the filter's ecosystem.
func (m *App) projectItems() []projectItem {
	items := buildProjectItems(m.ctx.ParsedProjects, m.ctx.PropsProjects)
	for i := 1; i < len(items); i++ {
		items[i].ecosystem = ecosystem.NuGet
	}
	for _, p := range m.eco.projects {
		items = append(items, projectItem{name: ecoProjectName(p), eco: p, ecosystem: p.project.Ecosystem})
	}
	if m.eco.filter != "" {
		items = slices.DeleteFunc(items, func(item projectItem) bool {
			return item.ecosystem != "" && item.ecosystem != m.eco.filter
		})
	}
	return items
}

func (m *App) refreshProjectItems() {
	key := m.selectedItemKey()
	m.projects.items = m.projectItems()
	m.selectProjectByKey(key)
}

func ecoProjectName(p *ecoProject) string {
	if p.project.Name != "" {
		return p.project.Name
	}
	return filepath.Base(filepath.Dir(p.project.Manifest))
}

// itemKey identifies a project item across reloads. A LibMan project of
// vendored files can share its manifest path with a NuGet project.
func itemKey(item projectItem) string {
	switch {
	case item.project != nil:
		return "nuget:" + item.project.FilePath
	case item.eco != nil:
		return ecoProjectKey(item.eco)
	default:
		return ""
	}
}

func (m *App) selectedItem() projectItem {
	if m.projects.cursor >= 0 && m.projects.cursor < len(m.projects.items) {
		return m.projects.items[m.projects.cursor]
	}
	return projectItem{}
}

func (m *App) selectedItemKey() string { return itemKey(m.selectedItem()) }

// selectedEco returns the selected project when another ecosystem owns it.
func (m *App) selectedEco() *ecoProject { return m.selectedItem().eco }

// selectProjectByPath selects the NuGet project at path, or All Projects.
func (m *App) selectProjectByPath(path string) {
	if path == "" {
		m.selectProjectByKey("")
		return
	}
	m.selectProjectByKey("nuget:" + path)
}

func (m *App) selectProjectByKey(key string) {
	m.projects.cursor = 0
	for i, item := range m.projects.items {
		if key != "" && itemKey(item) == key {
			m.projects.cursor = i
			break
		}
	}
	m.clampProjectOffset()
}

func ecoProjectDescription(p *ecoProject) string {
	deps := 0
	libs, vendored := 0, 0
	for _, dep := range p.project.Dependencies {
		deps++
		if dep.Role == ecosystem.RoleVendored {
			vendored++
		} else {
			libs++
		}
	}
	if p.project.Ecosystem == ecosystem.LibMan {
		var parts []string
		if libs > 0 {
			parts = append(parts, plural(libs, "package"))
		}
		if vendored > 0 {
			parts = append(parts, fmt.Sprintf("%d vendored", vendored))
		}
		if len(parts) == 0 {
			return "no packages"
		}
		return strings.Join(parts, " · ")
	}
	// A member's folder is worth showing only when its name does not say it:
	// packages/compiler-sfc for @vue/compiler-sfc is noise, apps/web for
	// @acme/site is not.
	if p.tree == treeMember || p.tree == treeLast {
		name := ecoProjectName(p)
		if p.path == "" || p.path == "." || filepath.Base(p.path) == name[strings.LastIndex(name, "/")+1:] {
			return plural(deps, "package")
		}
		return p.path + " · " + plural(deps, "package")
	}
	return p.project.Tool + " · " + plural(deps, "package")
}

func plural(n int, noun string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", noun)
	}
	if strings.HasSuffix(noun, "y") {
		return fmt.Sprintf("%d %sies", n, strings.TrimSuffix(noun, "y"))
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// renderRule draws a section rule: the ecosystem's name, a line, and a count
// with its tallies, filling width cells.
func renderRule(name string, width int, tail string) string {
	left := styleSubtleBold.Render(name) + " "
	right := ""
	if tail != "" {
		right = " " + tail
	}
	fill := width - style.Width(left) - style.Width(right)
	if fill < 1 {
		return truncateStyled(left+right, width)
	}
	return left + styleBorder.Render(strings.Repeat("─", fill)) + right
}
