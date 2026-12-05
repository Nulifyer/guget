package main

func (m *App) Disconnect() {
	m.host.Disconnect()
	m.depTree.closeOverlay()
	m.releaseNotes.closeOverlay()
	if m.eco.cancel != nil {
		m.eco.cancel()
	}
	m.stopAssessments()
	if m.search.cancel != nil {
		m.search.cancel()
	}
}
