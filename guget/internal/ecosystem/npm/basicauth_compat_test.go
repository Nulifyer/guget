package npm

import "github.com/nulifyer/guget/internal/ecosystem/fetch"

// The config tests were written against npm's own basicAuth, which was
// replaced by fetch.BasicAuth. This keeps them reading as written.
func basicAuth(user, password string) string { return fetch.BasicAuth(user, password) }
