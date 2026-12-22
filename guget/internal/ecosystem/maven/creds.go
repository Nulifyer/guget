package maven

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// credential is what guget sends to one repository: basic auth or a
// configured Authorization header, and any other configured headers (a
// GitLab Private-Token). It goes only to requests for that repository's
// URL, never to a public repository, and never across a redirect to
// another origin.
type credential struct {
	auth   string
	header http.Header
}

// warnOnce appends a warning unless warnings has it already: a repository
// several projects share is warned about once.
func warnOnce(warnings *[]string) func(string) {
	return func(msg string) {
		if !slices.Contains(*warnings, msg) {
			*warnings = append(*warnings, msg)
		}
	}
}

// apply adds c to req, and returns ctx marked with the header names a
// redirect to another origin must drop.
func (c *credential) apply(ctx context.Context, req *fetch.Request) context.Context {
	if c == nil {
		return ctx
	}
	req.Auth = c.auth
	if len(c.header) > 0 {
		if req.Header == nil {
			req.Header = http.Header{}
		}
		for name, values := range c.header {
			req.Header[name] = append([]string(nil), values...)
		}
	}
	names := make([]string, 0, len(c.header))
	for name := range c.header {
		names = append(names, name)
	}
	return context.WithValue(ctx, credHeadersKey{}, names)
}

// cacheKey is fetch.Key(req) with the identity of credential headers other
// than Authorization, which fetch.Key does not see, so answers given to
// different credentials are not shared.
func cacheKey(req fetch.Request) string {
	key := fetch.Key(req)
	var parts []string
	for name, values := range req.Header {
		if strings.EqualFold(name, "Accept") {
			continue
		}
		parts = append(parts, name+"="+strings.Join(values, ","))
	}
	if len(parts) > 0 {
		sort.Strings(parts)
		key += " hdr=" + fetch.CredentialID("", strings.Join(parts, "\x00"))
	}
	return key
}

type credHeadersKey struct{}

// originBound makes doer drop credentials when a redirect leaves the
// origin (scheme, host, and port) of the request that carried them: the
// Authorization header, which net/http keeps for a subdomain, and the
// credential headers the request's context names, which net/http keeps
// everywhere. A doer that is not an *http.Client is used as it is.
func originBound(doer ecosystem.HTTPDoer) ecosystem.HTTPDoer {
	var base *http.Client
	switch c := doer.(type) {
	case nil:
		base = &http.Client{}
	case *http.Client:
		copied := *c
		base = &copied
	default:
		return doer
	}
	base.Transport = proxied(base.Transport)
	next := base.CheckRedirect
	base.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if next != nil {
			if err := next(req, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if len(via) > 0 && !sameOrigin(req.URL, via[0].URL) {
			req.Header.Del("Authorization")
			if names, ok := req.Context().Value(credHeadersKey{}).([]string); ok {
				for _, name := range names {
					req.Header.Del(name)
				}
			}
		}
		return nil
	}
	return base
}

type proxyKey struct{}

// withProxy marks ctx with the proxy configuration of the project a request
// is made for. nil leaves the transport's own choice (the environment's
// proxy variables, by default). A host that one configuration cannot
// connect to is not taken as dead for another.
func withProxy(ctx context.Context, c *proxyConfig) context.Context {
	if c == nil {
		return ctx
	}
	return fetch.WithRoute(context.WithValue(ctx, proxyKey{}, c), "proxy="+c.id+" "+strconv.FormatBool(c.httpForHTTPS))
}

// proxied makes rt choose the proxy a request's context names, when it
// names one. A transport that is not an *http.Transport is used as it is,
// without proxies.
func proxied(rt http.RoundTripper) http.RoundTripper {
	if rt == nil {
		rt = http.DefaultTransport
	}
	t, ok := rt.(*http.Transport)
	if !ok {
		return rt
	}
	t = t.Clone()
	fallback := t.Proxy
	t.Proxy = func(req *http.Request) (*url.URL, error) {
		if c, ok := req.Context().Value(proxyKey{}).(*proxyConfig); ok {
			return c.proxyFor(req.URL), nil
		}
		if fallback == nil {
			return nil, nil
		}
		return fallback(req)
	}
	return t
}

// proxyFor is the proxy configuration of project, or nil.
func (a *Adapter) proxyFor(project ecosystem.Project) *proxyConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.proxies[project.Manifest]
}

func (a *Adapter) setProxy(manifest string, c *proxyConfig) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c == nil {
		delete(a.proxies, manifest)
		return
	}
	a.proxies[manifest] = c
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// credIn is the credential creds holds for repo, or nil. Public
// repositories never get one.
func (a *Adapter) credIn(creds map[string]*credential, repo string) *credential {
	if a.public(repo) {
		return nil
	}
	return creds[repo]
}

// credsFor is every credential project sends, by repository URL.
func (a *Adapter) credsFor(project ecosystem.Project) map[string]*credential {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.creds[project.Manifest]
}

func (a *Adapter) setCreds(manifest string, creds map[string]*credential) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(creds) == 0 {
		delete(a.creds, manifest)
		return
	}
	a.creds[manifest] = creds
}

// credentialID identifies a credential in Assess's job keys without
// containing it.
func credentialID(c *credential) string {
	if c == nil {
		return ""
	}
	req := fetch.Request{}
	c.apply(context.Background(), &req)
	return fetch.CredentialID("", req.Auth) + cacheKey(req)
}

// settingsData is what guget reads from Maven's settings.xml files.
type settingsData struct {
	mirrors []mirror
	servers map[string]*mavenServer
	// profiles are the user's profiles, then the global ones with other
	// ids; activeProfiles are both files' <activeProfiles>.
	profiles       []settingsProfile
	activeProfiles []string
	// proxies are the active <proxy> elements, the user's first.
	proxies []proxyDef
	// problems say why a proxy cannot be used.
	problems []string
}

// mavenServer is a <server> of settings.xml: its credential, or the reason
// guget cannot use it.
type mavenServer struct {
	id      string
	cred    *credential
	problem string
}

// readSettings reads the global settings.xml, then the user's, which wins
// for a server, mirror, proxy, or profile with the same id, as Maven merges
// them. security is settings-security.xml, which holds the master password
// of encrypted passwords.
func readSettings(user, global, security string) *settingsData {
	out := &settingsData{servers: map[string]*mavenServer{}}
	sec := &secDispatcher{path: security}
	var userMirrors, globalMirrors []mirror
	var userProfiles, globalProfiles []settingsProfile
	type idProxy struct {
		id    string
		proxy *proxyDef
	}
	var userProxies, globalProxies []idProxy
	for _, f := range []struct {
		path     string
		mirrors  *[]mirror
		profiles *[]settingsProfile
		proxies  *[]idProxy
	}{{global, &globalMirrors, &globalProfiles, &globalProxies}, {user, &userMirrors, &userProfiles, &userProxies}} {
		if f.path == "" {
			continue
		}
		data, err := os.ReadFile(f.path)
		if err != nil {
			continue
		}
		root, err := parseXML(data)
		if err != nil {
			continue
		}
		for _, m := range root.child("mirrors").all("mirror") {
			u, _ := interpolateSettings(m.childText("url"))
			u = cleanRepoURL(u)
			if u == "" || m.childText("mirrorOf") == "" {
				continue
			}
			*f.mirrors = append(*f.mirrors, mirror{id: m.childText("id"), url: u, mirrorOf: m.childText("mirrorOf"), from: f.path})
		}
		for _, s := range root.child("servers").all("server") {
			if srv := readServer(s, f.path, sec); srv != nil {
				out.servers[srv.id] = srv
			}
		}
		*f.profiles = readProfiles(root, f.path)
		for _, n := range root.child("activeProfiles").all("activeProfile") {
			if id := strings.TrimSpace(n.text); id != "" && !slices.Contains(out.activeProfiles, id) {
				out.activeProfiles = append(out.activeProfiles, id)
			}
		}
		for _, n := range root.child("proxies").all("proxy") {
			p, problem := readProxy(n, f.path, sec)
			if problem != "" {
				out.problems = append(out.problems, problem+"; guget connects without that proxy")
			}
			if p != nil {
				*f.proxies = append(*f.proxies, idProxy{strings.TrimSpace(n.childText("id")), p})
			}
		}
	}
	out.mirrors = userMirrors
	for _, m := range globalMirrors {
		dup := false
		for _, u := range userMirrors {
			dup = dup || (m.id != "" && u.id == m.id)
		}
		if !dup {
			out.mirrors = append(out.mirrors, m)
		}
	}
	out.profiles = userProfiles
	for _, p := range globalProfiles {
		if !slices.ContainsFunc(userProfiles, func(u settingsProfile) bool { return u.id == p.id }) {
			out.profiles = append(out.profiles, p)
		}
	}
	for _, p := range userProxies {
		out.proxies = append(out.proxies, *p.proxy)
	}
	for _, p := range globalProxies {
		if p.id == "" || !slices.ContainsFunc(userProxies, func(u idProxy) bool { return u.id == p.id }) {
			out.proxies = append(out.proxies, *p.proxy)
		}
	}
	return out
}

// encrypted matches a value Maven's settings-security.xml encrypts:
// {base64}, possibly with text around it.
var encrypted = regexp.MustCompile(`(^|[^\\])\{[A-Za-z0-9+/=]+\}`)

// readServer reads a <server>: username and password for basic auth, and
// <configuration><httpHeaders> properties. nil when it has neither. A
// password Maven 3 encrypted is decrypted with sec's master password.
func readServer(n *xmlNode, path string, sec *secDispatcher) *mavenServer {
	id := strings.TrimSpace(n.childText("id"))
	if id == "" {
		return nil
	}
	srv := &mavenServer{id: id}
	where := fmt.Sprintf("server %s in %s", id, path)
	fail := func(problem string) *mavenServer {
		srv.problem = problem
		return srv
	}
	// Maven decrypts only the password (DefaultSettingsDecrypter); other
	// values that look encrypted are not used.
	value := func(raw string) (string, string) {
		if encrypted.MatchString(raw) || maven4Encrypted.MatchString(raw) {
			return "", where + " has a value that looks encrypted where Maven expects plain text"
		}
		v, missing := interpolateSettings(raw)
		if missing != "" {
			return "", where + " uses ${env." + missing + "}, which is not set"
		}
		return v, ""
	}
	cred := &credential{}
	user, problem := value(n.childText("username"))
	if problem != "" {
		return fail(problem)
	}
	password, problem := settingsSecret(n.childText("password"), where, sec)
	if problem != "" {
		return fail(problem)
	}
	if n.child("username") != nil && user != "" {
		cred.auth = fetch.BasicAuth(user, password)
	}
	for _, p := range n.path("configuration", "httpHeaders").all("property") {
		name := strings.TrimSpace(p.childText("name"))
		v, problem := value(p.childText("value"))
		if problem != "" {
			return fail(problem)
		}
		if name == "" {
			continue
		}
		if strings.EqualFold(name, "Authorization") {
			cred.auth = v
			continue
		}
		if cred.header == nil {
			cred.header = http.Header{}
		}
		cred.header.Set(name, v)
	}
	if cred.auth == "" && len(cred.header) == 0 {
		return nil
	}
	srv.cred = cred
	return srv
}

var settingsExpr = regexp.MustCompile(`\$\{([^}]+)\}`)

// interpolateSettings replaces ${env.NAME} and ${user.home} in a
// settings.xml value, as Maven does. missing names the first environment
// variable that is not set.
func interpolateSettings(s string) (out, missing string) {
	out = settingsExpr.ReplaceAllStringFunc(s, func(m string) string {
		name := m[2 : len(m)-1]
		if env, ok := strings.CutPrefix(name, "env."); ok {
			if v, set := os.LookupEnv(env); set {
				return v
			}
			if missing == "" {
				missing = env
			}
			return m
		}
		if name == "user.home" {
			if home, err := os.UserHomeDir(); err == nil {
				return home
			}
		}
		return m
	})
	return strings.TrimSpace(out), missing
}

// mavenCredentials finds the credential of each repository project asks
// that a settings.xml <server> serves: the server whose id is the
// repository's, or the id of the mirror that replaces it.
func (a *Adapter) mavenCredentials(pr projectRepos, warn func(string)) map[string]*credential {
	settings := a.mavenSettings()
	if len(settings.servers) == 0 {
		return nil
	}
	refs := append(append(append([]repoRef(nil), pr.libs...), repoRef{id: idCentral}), pr.plugins...)
	out := map[string]*credential{}
	for _, r := range refs {
		u, id := a.urlOf(r), r.id
		if u == "" {
			continue
		}
		if m := matchMirror(settings.mirrors, r.id, u); m != nil {
			u, id = m.url, m.id
		}
		srv := settings.servers[id]
		if srv == nil || a.public(u) {
			continue
		}
		if srv.problem != "" {
			warn(srv.problem + "; guget asks " + fetch.Redact(u) + " without credentials")
			continue
		}
		if _, ok := out[u]; !ok {
			out[u] = srv.cred
		}
	}
	return out
}

// gradleProps looks up Gradle and project properties in Gradle's order:
// ORG_GRADLE_PROJECT_ environment variables, the user home's
// gradle.properties, then the project's and the build's.
type gradleProps struct {
	home, project, root *propsFile
}

// gradle is a Gradle property, as providers.gradleProperty and
// credentials(PasswordCredentials) read it: the project's own
// gradle.properties does not count, only the build's.
func (g gradleProps) gradle(name string) (string, bool) {
	return g.lookup(name, g.home, g.root)
}

// projectProp is a project property, as findProperty and property read it.
func (g gradleProps) projectProp(name string) (string, bool) {
	return g.lookup(name, g.home, g.project, g.root)
}

func (g gradleProps) lookup(name string, files ...*propsFile) (string, bool) {
	if v, ok := os.LookupEnv("ORG_GRADLE_PROJECT_" + name); ok {
		return v, true
	}
	for _, f := range files {
		if f == nil {
			continue
		}
		if e, ok := f.entries[name]; ok {
			return e.value, true
		}
	}
	return "", false
}

// gradleUserHome is the directory whose gradle.properties every build reads.
func (a *Adapter) gradleUserHomeDir() string {
	if a.gradleUserHome != "" {
		return a.gradleUserHome
	}
	if dir := os.Getenv("GRADLE_USER_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".gradle")
}

// credSpec is a repository's credentials as a build script declares them:
// token indexes of the value expressions, -1 when absent.
type credSpec struct {
	kind                string // "password", "header", "typed", or "unsupported"
	user, pass          int
	headerName, headerV int
	repoName            string
	typ                 string
}

// repoCredSpec reads the credentials declared in repository block b:
// credentials { username = ...; password = ... },
// credentials(HttpHeaderCredentials) { name = ...; value = ... }, or
// credentials(PasswordCredentials), which reads <name>Username and
// <name>Password.
func (s *script) repoCredSpec(b int) (credSpec, bool) {
	spec := credSpec{user: -1, pass: -1, headerName: -1, headerV: -1}
	found := false
	for i, t := range s.toks {
		if t.kind != tIdent || t.block != b || !s.statementStart(i) {
			continue
		}
		switch t.text {
		case "name":
			if v := s.assignedValue(i); v >= 0 && s.isStr(v) && !s.toks[v].interp {
				spec.repoName = s.toks[v].text
			}
		case "credentials":
			found = true
			j := i + 1
			typ := "PasswordCredentials"
			if s.isPunct(j, "(") {
				for j++; j < len(s.toks) && !s.isPunct(j, ")"); j++ {
					if s.toks[j].kind == tIdent && strings.HasSuffix(s.toks[j].text, "Credentials") {
						typ = s.toks[j].text
					}
				}
				j++
			}
			spec.typ = typ
			block := -1
			if s.isPunct(j, "{") && j+1 < len(s.toks) {
				block = s.toks[j+1].block
			}
			switch {
			case typ == "HttpHeaderCredentials" && block >= 0:
				spec.kind = "header"
				spec.headerName, spec.headerV = s.blockValue(block, "name"), s.blockValue(block, "value")
			case typ == "PasswordCredentials" && block >= 0:
				spec.kind = "password"
				spec.user, spec.pass = s.blockValue(block, "username"), s.blockValue(block, "password")
			case typ == "PasswordCredentials":
				spec.kind = "typed"
			default:
				spec.kind = "unsupported"
			}
		}
	}
	return spec, found
}

// assignedValue is the token starting the value of a property set at
// token i: name = v, name v, name(v), setName(v); -1 when there is none.
func (s *script) assignedValue(i int) int {
	j := i + 1
	if s.isPunct(j, "=") || s.isPunct(j, "(") {
		j++
	}
	if j >= len(s.toks) || s.toks[j].kind == tNL || s.isPunct(j, "}") {
		return -1
	}
	return j
}

// blockValue is the value token of the last statement setting name in
// block b, or -1.
func (s *script) blockValue(b int, name string) int {
	setter := "set" + strings.ToUpper(name[:1]) + name[1:]
	found := -1
	for i, t := range s.toks {
		if t.kind == tIdent && t.block == b && s.statementStart(i) && (t.text == name || t.text == setter) {
			found = s.assignedValue(i)
		}
	}
	return found
}

// exprText is the source of the expression starting at token j, up to the
// end of its statement.
func (s *script) exprText(j int) string {
	depth := 0
	last := j
	for k := j; k < len(s.toks); k++ {
		t := s.toks[k]
		if t.kind == tPunct {
			switch t.text {
			case "(", "[":
				depth++
			case ")", "]":
				if depth == 0 {
					return s.srcBetween(j, last)
				}
				depth--
			case "}", ";":
				if depth == 0 {
					return s.srcBetween(j, last)
				}
			}
		}
		if t.kind == tNL && depth == 0 {
			break
		}
		if t.kind != tNL {
			last = k
		}
	}
	return s.srcBetween(j, last)
}

func (s *script) srcBetween(first, last int) string {
	return strings.TrimSpace(string(s.src[s.toks[first].pos:s.tokEnd(s.toks[last])]))
}

var (
	quotedLiteral = regexp.MustCompile(`^(?:"([^"$\\]*)"|'([^'\\]*)')$`)
	quotedInterp  = regexp.MustCompile(`^"\$\{?([^"{}]+?)\}?"$`)
	exprSuffixes  = regexp.MustCompile(`(?:\s+as\s+String\??|!!|\??\.toString\(\)|\.get\(\)|\.orNull|\.getOrNull\(\)|\.forUseAtConfigurationTime\(\))$`)
	envCall       = regexp.MustCompile(`^(?:System\.getenv|(?:(?:project|settings)\.)?providers\.environmentVariable)\(\s*["']([^"']+)["']\s*\)$`)
	gradlePropRe  = regexp.MustCompile(`^(?:(?:project|settings)\.)?providers\.gradleProperty\(\s*["']([^"']+)["']\s*\)$`)
	projectCall   = regexp.MustCompile(`^(?:(project|rootProject|settings)\.)?(?:findProperty|property|properties\.get)\(\s*["']([^"']+)["']\s*\)$`)
	projectIndex  = regexp.MustCompile(`^(?:(project|rootProject)\.)?(?:properties|ext|extra)\[\s*["']([^"']+)["']\s*\]$`)
	bareName      = regexp.MustCompile(`^(?:(project|rootProject)\.)?(?:ext\.)?([A-Za-z_]\w*)$`)
)

// credEval evaluates the credential expressions of one script.
type credEval struct {
	s     *script
	props gradleProps
	// tried names the variables and properties that were not set.
	tried []string
}

// value evaluates expr. ok is false when it names nothing set; known is
// false when guget cannot evaluate it.
func (e *credEval) value(expr string) (v string, ok, known bool) {
	for _, alt := range splitElvis(expr) {
		v, ok, known = e.one(alt)
		if !known || (ok && v != "") {
			return v, ok, known
		}
	}
	return "", false, true
}

// parenthesized is expr without the parentheses around all of it.
func parenthesized(expr string) (string, bool) {
	if !strings.HasPrefix(expr, "(") || !strings.HasSuffix(expr, ")") {
		return "", false
	}
	depth := 0
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 && i != len(expr)-1 {
				return "", false // (a) ?: (b)
			}
		}
	}
	return strings.TrimSpace(expr[1 : len(expr)-1]), depth == 0
}

// splitElvis splits a ?: b at top level.
func splitElvis(expr string) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(expr); i++ {
		c := expr[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == '?' && depth == 0 && i+1 < len(expr) && expr[i+1] == ':':
			out = append(out, strings.TrimSpace(expr[start:i]))
			start = i + 2
			i++
		}
	}
	return append(out, strings.TrimSpace(expr[start:]))
}

func (e *credEval) one(expr string) (string, bool, bool) {
	for {
		trimmed := exprSuffixes.ReplaceAllString(expr, "")
		if trimmed == expr {
			break
		}
		expr = strings.TrimSpace(trimmed)
	}
	if inner, ok := parenthesized(expr); ok {
		return e.value(inner)
	}
	if m := quotedLiteral.FindStringSubmatch(expr); m != nil {
		return m[1] + m[2], true, true
	}
	if m := quotedInterp.FindStringSubmatch(expr); m != nil {
		return e.one(m[1])
	}
	if m := envCall.FindStringSubmatch(expr); m != nil {
		v, ok := os.LookupEnv(m[1])
		if !ok {
			e.tried = append(e.tried, "environment variable "+m[1])
		}
		return v, ok, true
	}
	if m := gradlePropRe.FindStringSubmatch(expr); m != nil {
		return e.prop(m[1], true)
	}
	if m := projectCall.FindStringSubmatch(expr); m != nil {
		return e.prop(m[2], m[1] == "rootProject" || m[1] == "settings")
	}
	if m := projectIndex.FindStringSubmatch(expr); m != nil {
		return e.named(m[2], m[1] != "", m[1] == "rootProject")
	}
	if m := bareName.FindStringSubmatch(expr); m != nil {
		return e.named(m[2], m[1] != "", m[1] == "rootProject")
	}
	return "", false, false
}

// named is an identifier: a string variable or extra property the script
// defines, a delegated property (val x: String by project), or, in Groovy
// or after project., a project property.
func (e *credEval) named(name string, qualified, root bool) (string, bool, bool) {
	if d, ok := e.s.defs()[name]; ok {
		if d.delegated {
			return e.prop(name, root)
		}
		t := e.s.toks[d.tok]
		if t.interp {
			return "", false, false
		}
		return t.text, true, true
	}
	if e.s.kotlin && !qualified {
		return "", false, false
	}
	return e.prop(name, root)
}

func (e *credEval) prop(name string, gradle bool) (string, bool, bool) {
	var v string
	var ok bool
	if gradle {
		v, ok = e.props.gradle(name)
	} else {
		v, ok = e.props.projectProp(name)
	}
	if !ok {
		e.tried = append(e.tried, "Gradle property "+name)
	}
	return v, ok, true
}

// gradleCredential evaluates a repository's declared credentials. problem
// says, without any value, why there is no credential.
func gradleCredential(s *script, spec credSpec, props gradleProps) (*credential, string) {
	e := &credEval{s: s, props: props}
	get := func(tok int, what string) (string, string) {
		if tok < 0 {
			return "", "sets no " + what
		}
		e.tried = nil
		v, ok, known := e.value(s.exprText(tok))
		switch {
		case !known:
			return "", "sets its " + what + " with an expression guget cannot evaluate"
		case !ok || v == "":
			return "", "reads its " + what + " from " + strings.Join(e.tried, " or ") + ", which is not set"
		}
		return v, ""
	}
	cred := &credential{}
	switch spec.kind {
	case "password":
		user, problem := get(spec.user, "username")
		if problem != "" {
			return nil, problem
		}
		pass, problem := get(spec.pass, "password")
		if problem != "" {
			return nil, problem
		}
		cred.auth = fetch.BasicAuth(user, pass)
	case "typed":
		if spec.repoName == "" {
			return nil, "uses credentials(PasswordCredentials) without a repository name"
		}
		user, ok := props.gradle(spec.repoName + "Username")
		pass, ok2 := props.gradle(spec.repoName + "Password")
		if !ok || !ok2 {
			return nil, "reads Gradle properties " + spec.repoName + "Username and " + spec.repoName + "Password, which are not both set"
		}
		cred.auth = fetch.BasicAuth(user, pass)
	case "header":
		name, problem := get(spec.headerName, "header name")
		if problem != "" {
			return nil, problem
		}
		value, problem := get(spec.headerV, "header value")
		if problem != "" {
			return nil, problem
		}
		if strings.EqualFold(name, "Authorization") {
			cred.auth = value
		} else {
			cred.header = http.Header{}
			cred.header.Set(name, value)
		}
	default:
		return nil, "uses " + spec.typ + ", which guget does not support"
	}
	return cred, ""
}

// gradleCredentials evaluates the credentials of the repositories the
// scripts declare, for one project.
func (a *Adapter) gradleCredentials(scripts []*script, props gradleProps, warn func(string)) map[string]*credential {
	out := map[string]*credential{}
	for _, s := range scripts {
		if s == nil {
			continue
		}
		for _, d := range s.declaredRepos() {
			u := a.urlOf(d.ref)
			if d.block < 0 || u == "" {
				continue
			}
			if a.public(u) {
				continue // credentials never go to a public repository
			}
			spec, ok := s.repoCredSpec(d.block)
			if !ok {
				continue
			}
			cred, problem := gradleCredential(s, spec, props)
			if problem != "" {
				warn(fmt.Sprintf("%s: the repository %s %s; guget asks it without credentials", s.path, fetch.Redact(u), problem))
				continue
			}
			if _, ok := out[u]; !ok {
				out[u] = cred
			}
		}
	}
	return out
}
