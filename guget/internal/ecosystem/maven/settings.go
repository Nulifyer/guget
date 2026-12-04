package maven

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// settingsProfile is a <profile> of settings.xml: the repositories it adds
// to every Maven project when active.
type settingsProfile struct {
	id              string
	activeByDefault bool
	libs, plugins   []repoRef
	from            string
}

// readProfiles reads the <profiles> of a settings.xml.
func readProfiles(root *xmlNode, path string) []settingsProfile {
	var out []settingsProfile
	for _, p := range root.child("profiles").all("profile") {
		sp := settingsProfile{
			id:              strings.TrimSpace(p.childText("id")),
			activeByDefault: strings.EqualFold(strings.TrimSpace(p.path("activation", "activeByDefault").textOrEmpty()), "true"),
			from:            path,
		}
		for _, section := range []struct {
			list, item string
			into       *[]repoRef
		}{{"repositories", "repository", &sp.libs}, {"pluginRepositories", "pluginRepository", &sp.plugins}} {
			for _, r := range p.child(section.list).all(section.item) {
				u, _ := interpolateSettings(r.childText("url"))
				if u = cleanRepoURL(u); u != "" {
					*section.into = appendRepo(*section.into, repoRef{id: strings.TrimSpace(r.childText("id")), url: u})
				}
			}
		}
		out = append(out, sp)
	}
	return out
}

// activeSettingsProfiles are the settings.xml profiles Maven activates, in
// settings order: those <activeProfiles> or -P names, and those active by
// default, less those -P deactivates. Unlike a POM's, a settings profile
// active by default stays active when another one is activated
// (DefaultProfileSelector in maven-model-builder 3.9). Activation by JDK,
// OS, property, or file is not evaluated.
func activeSettingsProfiles(s *settingsData, active, inactive []string) []settingsProfile {
	var out []settingsProfile
	for _, p := range s.profiles {
		switch {
		case slices.Contains(inactive, p.id):
		case slices.Contains(active, p.id) || slices.Contains(s.activeProfiles, p.id) || p.activeByDefault:
			out = append(out, p)
		}
	}
	return out
}

// mavenArgsProfiles reads the profiles -P (or --activate-profiles) in
// MAVEN_ARGS activates and deactivates: "-Pa,!b", "-P a,-b", "-P ?c".
func mavenArgsProfiles(args string) (active, inactive []string) {
	fields := strings.Fields(args)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		var list string
		switch {
		case (f == "-P" || f == "--activate-profiles") && i+1 < len(fields):
			list = fields[i+1]
			i++
		case strings.HasPrefix(f, "--activate-profiles="):
			list = strings.TrimPrefix(f, "--activate-profiles=")
		case strings.HasPrefix(f, "-P") && len(f) > 2:
			list = f[2:]
		default:
			continue
		}
		for _, id := range strings.Split(list, ",") {
			id = strings.TrimPrefix(strings.TrimSpace(id), "?")
			switch {
			case id == "":
			case strings.HasPrefix(id, "!") || strings.HasPrefix(id, "-"):
				inactive = append(inactive, id[1:])
			default:
				active = append(active, strings.TrimPrefix(id, "+"))
			}
		}
	}
	return active, inactive
}

// proxyDef is one proxy: the repository protocol it serves and where it is.
type proxyDef struct {
	protocol string   // http or https
	url      *url.URL // http://[user:password@]host:port
	// nonProxy are host patterns reached directly: * matches any run of
	// characters.
	nonProxy []string
}

// proxyConfig is how one project reaches repositories: through the proxies
// of settings.xml for Maven, or the https.proxyHost and http.proxyHost
// system properties of gradle.properties for Gradle.
type proxyConfig struct {
	defs []proxyDef
	// httpForHTTPS lets a proxy for http serve https repositories too, as
	// Maven Resolver's DefaultProxySelector does; Java's own proxy
	// properties, which Gradle uses, keep the two apart.
	httpForHTTPS bool
	// id identifies the configuration in Assess's job keys.
	id string
}

// proxyFor is the proxy a request to u goes through, or nil to connect
// directly.
func (c *proxyConfig) proxyFor(u *url.URL) *url.URL {
	if c == nil {
		return nil
	}
	host := strings.ToLower(u.Hostname())
	candidates := map[string]*url.URL{}
	for _, d := range c.defs {
		if nonProxyHost(d.nonProxy, host) {
			continue
		}
		if _, ok := candidates[d.protocol]; !ok {
			candidates[d.protocol] = d.url
		}
	}
	scheme := strings.ToLower(u.Scheme)
	if p := candidates[scheme]; p != nil {
		return p
	}
	if scheme == "https" && c.httpForHTTPS {
		return candidates["http"]
	}
	return nil
}

// nonProxyHost reports whether host matches one of patterns, ignoring case,
// where * matches any run of characters.
func nonProxyHost(patterns []string, host string) bool {
	for _, p := range patterns {
		re := "^" + strings.ReplaceAll(regexp.QuoteMeta(strings.ToLower(p)), `\*`, ".*") + "$"
		if ok, _ := regexp.MatchString(re, host); ok {
			return true
		}
	}
	return false
}

// splitNonProxyHosts splits a nonProxyHosts list: patterns separated by |
// (Maven also accepts commas).
func splitNonProxyHosts(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == '|' || r == ',' || r == ' ' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func proxyURL(host string, port int, user, password string) *url.URL {
	u := &url.URL{Scheme: "http", Host: host + ":" + strconv.Itoa(port)}
	if user != "" {
		u.User = url.UserPassword(user, password)
	}
	return u
}

// readProxy reads an active <proxy> of settings.xml, or returns why it
// cannot be used.
func readProxy(n *xmlNode, path string, sec *secDispatcher) (*proxyDef, string) {
	if strings.EqualFold(strings.TrimSpace(n.childText("active")), "false") {
		return nil, ""
	}
	id := strings.TrimSpace(n.childText("id"))
	where := fmt.Sprintf("proxy %s in %s", id, path)
	host, _ := interpolateSettings(n.childText("host"))
	if host == "" {
		return nil, ""
	}
	port := 8080
	if raw, _ := interpolateSettings(n.childText("port")); raw != "" {
		p, err := strconv.Atoi(raw)
		if err != nil || p <= 0 || p > 65535 {
			return nil, where + " has port " + raw + ", which is not a port number"
		}
		port = p
	}
	protocol, _ := interpolateSettings(n.childText("protocol"))
	if protocol == "" {
		protocol = "http"
	}
	user, missing := interpolateSettings(n.childText("username"))
	if missing != "" {
		return nil, where + " uses ${env." + missing + "}, which is not set"
	}
	password, problem := settingsSecret(n.childText("password"), where, sec)
	if problem != "" {
		return nil, problem
	}
	nonProxy, _ := interpolateSettings(n.childText("nonProxyHosts"))
	return &proxyDef{protocol: strings.ToLower(protocol), url: proxyURL(host, port, user, password), nonProxy: splitNonProxyHosts(nonProxy)}, ""
}

// mavenProxies is the proxy configuration of every Maven project, from
// the active proxies of settings.xml; nil when there are none.
func (a *Adapter) mavenProxies() *proxyConfig {
	s := a.mavenSettings()
	if len(s.proxies) == 0 {
		return nil
	}
	return &proxyConfig{defs: s.proxies, httpForHTTPS: true, id: proxyID(s.proxies)}
}

// proxyID identifies a proxy configuration without containing its
// credentials.
func proxyID(defs []proxyDef) string {
	var parts []string
	for _, d := range defs {
		parts = append(parts, d.protocol+"="+d.url.String()+"!"+strings.Join(d.nonProxy, "|"))
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ";")))
	return hex.EncodeToString(sum[:8])
}

// gradleProxies is the proxy configuration of a Gradle build: the
// systemProp.http(s).proxyHost, proxyPort, proxyUser, and proxyPassword
// properties, and systemProp.http.nonProxyHosts, which Java applies to both
// protocols. The Gradle user home's gradle.properties wins over the
// build's. nil when no proxy is set.
func gradleProxies(files ...*propsFile) *proxyConfig {
	get := func(name string) string {
		for _, f := range files {
			if f == nil {
				continue
			}
			if e, ok := f.entries["systemProp."+name]; ok {
				return strings.TrimSpace(e.value)
			}
		}
		return ""
	}
	nonProxy := splitNonProxyHosts(get("http.nonProxyHosts"))
	var defs []proxyDef
	for _, p := range []struct {
		protocol string
		port     int
	}{{"https", 443}, {"http", 80}} {
		host := get(p.protocol + ".proxyHost")
		if host == "" {
			continue
		}
		port := p.port
		if n, err := strconv.Atoi(get(p.protocol + ".proxyPort")); err == nil && n > 0 && n <= 65535 {
			port = n
		}
		defs = append(defs, proxyDef{protocol: p.protocol, url: proxyURL(host, port, get(p.protocol+".proxyUser"), get(p.protocol+".proxyPassword")), nonProxy: nonProxy})
	}
	if len(defs) == 0 {
		return nil
	}
	return &proxyConfig{defs: defs, id: proxyID(defs)}
}

// Maven 3 encrypts a settings.xml password as {base64} with a master
// password, itself encrypted with the fixed passphrase "settings.security"
// in ~/.m2/settings-security.xml
// (https://maven.apache.org/guides/mini/guide-encryption.html). The scheme
// is plexus-cipher's PBECipher: the base64 decodes to an 8-byte salt, a pad
// length, the AES-128-CBC ciphertext, and that many filler bytes; key and IV
// are SHA-256(password || salt). It hides passwords from a casual look, and
// guget decrypts it as Maven does.

// maven4Encrypted matches Maven 4's format, {[name=...,cipher=...]...}.
var maven4Encrypted = regexp.MustCompile(`\{\[[^\]]*\][^}]*\}`)

// decoratedValue is the base64 between the first unescaped braces.
var decoratedValue = regexp.MustCompile(`(?:^|[^\\])\{([A-Za-z0-9+/=]+)\}`)

// pbeDecrypt decrypts a plexus-cipher base64 value with password.
func pbeDecrypt(b64, password string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		if data, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(b64, "=")); err != nil {
			return "", err
		}
	}
	if len(data) < 9 {
		return "", errors.New("too short")
	}
	salt, pad := data[:8], int(data[8])
	end := len(data) - pad
	if pad < 0 || end < 9 || (end-9)%aes.BlockSize != 0 || end == 9 {
		return "", errors.New("malformed")
	}
	sum := sha256.Sum256(append([]byte(password), salt...))
	block, err := aes.NewCipher(sum[:16])
	if err != nil {
		return "", err
	}
	plain := make([]byte, end-9)
	cipher.NewCBCDecrypter(block, sum[16:]).CryptBlocks(plain, data[9:end])
	n := int(plain[len(plain)-1])
	if n == 0 || n > aes.BlockSize || n > len(plain) {
		return "", errors.New("bad padding")
	}
	for _, b := range plain[len(plain)-n:] {
		if int(b) != n {
			return "", errors.New("bad padding")
		}
	}
	return string(plain[:len(plain)-n]), nil
}

// secDispatcher finds the master password of settings-security.xml once.
type secDispatcher struct {
	path    string
	loaded  bool
	master  string
	problem string // why there is no master password
}

func (d *secDispatcher) masterPassword() (string, string) {
	if d.loaded {
		return d.master, d.problem
	}
	d.loaded = true
	path := d.path
	for range 4 { // <relocation> may point elsewhere
		if path == "" {
			d.problem = "guget found no settings-security.xml"
			return "", d.problem
		}
		data, err := os.ReadFile(path)
		if err != nil {
			d.problem = path + " cannot be read"
			if os.IsNotExist(err) {
				d.problem = path + " does not exist"
			}
			return "", d.problem
		}
		root, err := parseXML(data)
		if err != nil {
			d.problem = path + " is not valid XML"
			return "", d.problem
		}
		if rel := strings.TrimSpace(root.childText("relocation")); rel != "" && root.child("master") == nil {
			path = rel
			continue
		}
		master := strings.TrimSpace(root.childText("master"))
		if m := decoratedValue.FindStringSubmatch(master); m != nil {
			plain, err := pbeDecrypt(m[1], "settings.security")
			if err != nil {
				d.problem = "the master password in " + path + " cannot be decrypted"
				return "", d.problem
			}
			master = plain
		}
		if master == "" {
			d.problem = path + " has no master password"
			return "", d.problem
		}
		d.master = master
		return d.master, ""
	}
	d.problem = d.path + " relocates too many times"
	return "", d.problem
}

// settingsSecret is a settings.xml password: interpolated, then decrypted
// when Maven 3 encrypted it. problem says, without the value, why it cannot
// be used.
func settingsSecret(raw, where string, sec *secDispatcher) (string, string) {
	v, missing := interpolateSettings(raw)
	if missing != "" {
		return "", where + " uses ${env." + missing + "}, which is not set"
	}
	if maven4Encrypted.MatchString(v) {
		return "", where + " has a password in Maven 4's encrypted format, which guget does not decrypt"
	}
	m := decoratedValue.FindStringSubmatch(v)
	if m == nil {
		return v, ""
	}
	master, problem := sec.masterPassword()
	if problem != "" {
		return "", where + " has a password encrypted with settings-security.xml, but " + problem
	}
	plain, err := pbeDecrypt(m[1], master)
	if err != nil {
		return "", where + " has an encrypted password that the master password in settings-security.xml does not decrypt"
	}
	return plain, ""
}

// mavenSecurityPath is settings-security.xml: the one in Options, else the
// -Dsettings.security that MAVEN_ARGS or MAVEN_OPTS passes, else
// ~/.m2/settings-security.xml.
func (a *Adapter) mavenSecurityPath() string {
	if a.securityXML != "" {
		return a.securityXML
	}
	for _, env := range []string{"MAVEN_ARGS", "MAVEN_OPTS"} {
		for _, f := range strings.Fields(os.Getenv(env)) {
			if p, ok := strings.CutPrefix(f, "-Dsettings.security="); ok && p != "" {
				return absPath(p)
			}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".m2", "settings-security.xml")
}
