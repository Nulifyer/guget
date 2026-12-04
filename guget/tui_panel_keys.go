package main

import "github.com/nulifyer/guget/internal/ui"

func (m *App) focusedComponent() ui.Element {
	switch m.focus {
	case focusProjects:
		m.projects.app = m
		return &m.projects
	case focusDetail:
		m.detail.app = m
		return &m.detail
	case focusLog:
		m.log.app = m
		return &m.log
	default:
		m.packages.app = m
		return &m.packages
	}
}
func (p *projectPanel) HandleKey(k ui.KeyEvent) ui.Effect {
	switch mainKey(k.String()) {
	case "up":
		p.app.moveProjectCursor(-1)
	case "down":
		p.app.moveProjectCursor(1)
	case "enter":
		p.app.focus = focusPackages
	case "u", "U", "a", "A":
		return p.app.setStatus("Press Enter to focus packages, then select a package to update", false)
	}
	return nil
}
func (p *packagePanel) HandleKey(k ui.KeyEvent) ui.Effect {
	m := p.app
	switch mainKey(k.String()) {
	case "up":
		m.movePackageCursor(-1)
	case "down":
		m.movePackageCursor(1)
	case "u", "U", "a", "A":
		key := mainKey(k.String())
		scope := scopeSelected
		if key == "U" || key == "A" {
			scope = scopeAll
		}
		return m.updatePackage(key == "a" || key == "A", scope)
	case "v":
		if problem := m.selectedRowRefusal("Choosing a version"); problem != "" {
			return m.refusalStatus("No version picker", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.openEcoVersions(row)
		}
		m.openVersionPicker()
	case "n":
		if problem := m.selectedRowRefusal("Release notes"); problem != "" {
			return m.refusalStatus("No release notes", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.openEcoReleaseNotes(row)
		}
		return m.openReleaseNotes()
	case "t":
		if problem := m.selectedRowRefusal("The dependency tree"); problem != "" {
			return m.refusalStatus("No tree", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.openEcoDeps(row)
		}
		return m.openDepTree()
	case "o":
		m.cyclePackageSort()
	case "O":
		m.reversePackageSort()
	case "d":
		if problem := m.selectedRowRefusal("Removing"); problem != "" {
			return m.refusalStatus("Not removed", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.confirmEcoRemove(row)
		}
		if m.canMutate() && m.packages.cursor < len(m.packages.rows) {
			if problem := m.removeProblem(m.packages.rows[m.packages.cursor]); problem != "" {
				return m.refusalStatus("Not removed", problem)
			}
			m.confirmRemove = newConfirmRemove(m, m.packages.rows[m.packages.cursor].ref.Name)
			m.ctx.StatusLine = ""
		}
	}
	return nil
}
func (p *detailPanel) HandleKey(k ui.KeyEvent) ui.Effect {
	switch k.String() {
	case "v":
		if problem := p.app.selectedRowRefusal("Choosing a version"); problem != "" {
			return p.app.refusalStatus("No version picker", problem)
		}
		if row, ok := p.app.selectedEcoRow(); ok {
			return p.app.openEcoVersions(row)
		}
		p.app.openVersionPicker()
		return nil
	case "n":
		if problem := p.app.selectedRowRefusal("Release notes"); problem != "" {
			return p.app.refusalStatus("No release notes", problem)
		}
		if row, ok := p.app.selectedEcoRow(); ok {
			return p.app.openEcoReleaseNotes(row)
		}
		return p.app.openReleaseNotes()
	}
	var effect ui.Effect
	p.vp, effect = p.vp.Update(k)
	return effect
}
func (p *logPanel) HandleKey(k ui.KeyEvent) ui.Effect {
	var effect ui.Effect
	p.vp, effect = p.vp.Update(k)
	return effect
}
