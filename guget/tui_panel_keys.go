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
	case "pgup":
		p.app.moveProjectCursor(-p.app.projectListHeight())
	case "pgdown":
		p.app.moveProjectCursor(p.app.projectListHeight())
	case "home":
		p.app.moveProjectCursor(-len(p.app.projects.items))
	case "end":
		p.app.moveProjectCursor(len(p.app.projects.items))
	case "enter":
		p.app.focus = focusPackages
	case "u", "U", "a", "A":
		return p.app.noticeStatus("Press Enter to focus packages, then select a package to update")
	case "ctrl+u", "ctrl+a":
		return p.app.pressUpdateShown(k.String() == "ctrl+a")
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
	case "enter":
		// The package's detail; on a narrow terminal this shows it.
		if m.packages.cursor >= 0 && m.packages.cursor < len(m.packages.rows) && m.packages.rows[m.packages.cursor].eco != nil {
			m.focus = focusDetail
		}
	case "pgup":
		m.movePackageCursor(-m.packageListHeight())
	case "pgdown":
		m.movePackageCursor(m.packageListHeight())
	case "home":
		m.movePackageCursor(-len(m.packages.rows))
	case "end":
		m.movePackageCursor(len(m.packages.rows))
	case "u", "U", "a", "A":
		key := mainKey(k.String())
		scope := scopeSelected
		if key == "U" || key == "A" {
			scope = scopeAll
		}
		return m.pressUpdate(key == "a" || key == "A", scope, k.Key().IsRepeat)
	case "ctrl+u", "ctrl+a":
		if k.Key().IsRepeat {
			return nil
		}
		return m.pressUpdateShown(k.String() == "ctrl+a")
	case "v":
		if problem := m.selectedRowRefusal("Choosing a version"); problem != "" {
			return m.refusalStatus("No version picker", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.openEcoVersions(row)
		}
	case "n":
		if problem := m.selectedRowRefusal("Release notes"); problem != "" {
			return m.refusalStatus("No release notes", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.openEcoReleaseNotes(row)
		}
	case "t":
		if problem := m.selectedRowRefusal("The dependency tree"); problem != "" {
			return m.refusalStatus("No tree", problem)
		}
		if row, ok := m.selectedEcoRow(); ok {
			return m.openEcoDeps(row)
		}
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
	}
	return nil
}
func (p *detailPanel) HandleKey(k ui.KeyEvent) ui.Effect {
	switch mainKey(k.String()) {
	case "u", "U", "a", "A", "ctrl+u", "ctrl+a", "d", "t":
		// The detail shows the selected package: its change keys act on
		// it as they do in the list, never silently. Ctrl+U is Update
		// shown here too, not a page up.
		p.app.packages.app = p.app
		return p.app.packages.HandleKey(k)
	}
	switch k.String() {
	case "v":
		if problem := p.app.selectedRowRefusal("Choosing a version"); problem != "" {
			return p.app.refusalStatus("No version picker", problem)
		}
		if row, ok := p.app.selectedEcoRow(); ok {
			return p.app.openEcoVersions(row)
		}
		return nil
	case "n":
		if problem := p.app.selectedRowRefusal("Release notes"); problem != "" {
			return p.app.refusalStatus("No release notes", problem)
		}
		if row, ok := p.app.selectedEcoRow(); ok {
			return p.app.openEcoReleaseNotes(row)
		}
		return nil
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
