package nuget

// LockFileOf is the packages.lock.json the project at manifest restores
// with, when the file exists; "" otherwise. An edit leaves it behind until
// a restore.
func (a *Adapter) LockFileOf(manifest string) string {
	a.mu.Lock()
	p := a.parsed[manifest]
	a.mu.Unlock()
	if p == nil || !p.LockFile.Exists {
		return ""
	}
	return p.LockFile.Path
}
