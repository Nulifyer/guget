package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// resolve merges files ordered highest priority first; files from index
// machineStart on are machine-wide, and files[userStart:machineStart] are the
// user-level ones. Each section is merged independently: a closer file wins
// for the same name, and <clear/> drops what lower-priority files contribute
// to that section only.
func resolve(files []*configFile, userStart, machineStart int, defaults *configFile, env Environment) *Settings {
	settings := &Settings{}

	disabled := make(map[string]bool)
	for _, file := range files {
		for _, key := range file.disabled.items {
			disabled[key] = true // restore compares names case-sensitively
		}
		if file.disabled.cleared {
			break
		}
	}
	credentials := credentialsByName(files)
	userStart = min(userStart, len(files))
	proxy := resolveProxy(files[userStart:max(userStart, min(machineStart, len(files)))], env, &settings.Warnings)

	settings.Sources = resolveSourceList(files, machineStart, defaults, func(f *configFile) *section[sourceItem] { return &f.sources }, disabled, credentials, env, &settings.Warnings)
	// Audit sources are read like package sources, with the same disabled
	// list and credentials (NuGet PackageSourceProvider.LoadAuditSources);
	// restore uses the enabled ones (DependencyGraphSpecRequestProvider
	// GetAuditSources).
	settings.AuditSources = resolveSourceList(files, machineStart, defaults, func(f *configFile) *section[sourceItem] { return &f.auditSources }, disabled, credentials, env, &settings.Warnings)
	for i := range settings.Sources {
		settings.Sources[i].Proxy = proxy
	}
	for i := range settings.AuditSources {
		settings.AuditSources[i].Proxy = proxy
	}

	certified := make(map[string]bool)
	for _, file := range files {
		for _, name := range file.certificates {
			if !certified[strings.ToLower(name)] {
				certified[strings.ToLower(name)] = true
				settings.Warnings = append(settings.Warnings, fmt.Sprintf("source %q: client certificates from <clientCertificates> are not supported; requests are sent without one", name))
			}
		}
	}

	mapping := &Mapping{}
	mapped := make(map[string]bool)
	for _, file := range files {
		for _, item := range file.mapping.items {
			if lower := strings.ToLower(item.key); !mapped[lower] {
				mapped[lower] = true
				mapping.add(item.key, item.patterns)
			}
		}
		if file.mapping.cleared {
			break
		}
	}
	if mapping.configured() {
		settings.Mapping = mapping
	}
	settings.GlobalPackagesFolder = resolveFolder(files, "globalPackagesFolder", env)
	settings.RepositoryPath = resolveFolder(files, "repositoryPath", env)
	settings.NewPackageReference = firstValue(files, "format", func(file *configFile) *section[sourceItem] { return &file.management }) == "1"
	skip := firstValue(files, "skip", func(file *configFile) *section[sourceItem] { return &file.redirects })
	settings.SkipBindingRedirects = skip == "1" || strings.EqualFold(skip, "true")
	return settings
}

// firstValue is the value of key in the closest file that has it in the
// section pick gives.
func firstValue(files []*configFile, key string, pick func(*configFile) *section[sourceItem]) string {
	for _, file := range files {
		section := pick(file)
		if at := slices.IndexFunc(section.items, func(item sourceItem) bool { return strings.EqualFold(item.key, key) }); at >= 0 {
			return strings.TrimSpace(section.items[at].value)
		}
		if section.cleared {
			break
		}
	}
	return ""
}

// resolveFolder reads the folder <config> key as NuGet
// SettingsUtility.GetGlobalPackagesFolder does: the closest file that sets
// it wins, and a relative path is taken against that file's folder.
func resolveFolder(files []*configFile, key string, env Environment) string {
	for _, file := range files {
		for _, item := range file.config.items {
			if !strings.EqualFold(item.key, key) {
				continue
			}
			value := strings.TrimSpace(expandEnv(item.value, env))
			if value == "" || file.path == "" {
				return ""
			}
			return resolveLocalPath(value, filepath.Dir(file.path))
		}
		if file.config.cleared {
			break
		}
	}
	return ""
}

// resolveSourceList returns the enabled sources of one source section
// (<packageSources> or <auditSources>) in restore order.
func resolveSourceList(files []*configFile, machineStart int, defaults *configFile, pick func(*configFile) *section[sourceItem], disabled map[string]bool, credentials map[string]credentialItem, env Environment, warnings *[]string) []Source {
	type loadedSource struct {
		source  Source
		enabled bool
		machine bool
	}
	var loaded []loadedSource
	names := make(map[string]bool)
	for index, file := range files {
		list := pick(file)
		for _, item := range list.items {
			if lower := strings.ToLower(item.key); !names[lower] {
				names[lower] = true
				loaded = append(loaded, loadedSource{
					source:  buildSource(item, file, credentials, env, warnings),
					enabled: !disabled[item.key],
					machine: index >= machineStart,
				})
			}
		}
		if list.cleared {
			break
		}
	}

	if defaults != nil {
		// NuGetDefaults.config sources survive <clear/> unless a loaded source,
		// enabled or not, has the same name or location. Only the defaults file
		// itself can disable them or supply their credentials.
		defaultsDisabled := make(map[string]bool)
		for _, key := range defaults.disabled.items {
			defaultsDisabled[strings.ToLower(key)] = true
		}
		defaultsCredentials := credentialsByName([]*configFile{defaults})
		var added []loadedSource
		for _, item := range pick(defaults).items {
			source := buildSource(item, defaults, defaultsCredentials, env, warnings)
			duplicate := false
			for _, existing := range loaded {
				duplicate = duplicate || strings.EqualFold(existing.source.Name, source.Name) || strings.EqualFold(existing.source.URL, source.URL)
			}
			if !duplicate {
				added = append(added, loadedSource{source: source, enabled: !defaultsDisabled[strings.ToLower(item.key)]})
			}
		}
		at := len(loaded)
		for index, existing := range loaded {
			if existing.machine {
				at = index
				break
			}
		}
		loaded = append(loaded[:at], append(added, loaded[at:]...)...)
	}

	var sources []Source
	for _, candidate := range loaded {
		if candidate.enabled {
			sources = append(sources, candidate.source)
		}
	}
	return sources
}

// resolveProxy reads the http_proxy family of <config> keys from the
// user-level files, as NuGet ProxyCache.GetUserConfiguredProxy does: it loads
// the default settings with no solution root and no machine-wide files, so a
// repository's NuGet.Config cannot set a proxy. The user name and password
// apply only on Windows, where the password is DPAPI-encrypted; NuGet ignores
// them elsewhere. no_proxy is a comma-separated list of host wildcards.
func resolveProxy(files []*configFile, env Environment, warnings *[]string) Proxy {
	value := func(key string) string {
		for _, file := range files {
			for _, item := range file.config.items {
				if strings.EqualFold(item.key, key) {
					return expandEnv(item.value, env)
				}
			}
			if file.config.cleared {
				break
			}
		}
		return ""
	}
	host := strings.TrimSpace(value("http_proxy"))
	if host == "" {
		return Proxy{}
	}
	proxy := Proxy{URL: host, Bypass: value("no_proxy")}
	user, password := value("http_proxy.user"), value("http_proxy.password")
	if user == "" || password == "" {
		return proxy
	}
	if env.goos() != "windows" {
		*warnings = append(*warnings, "http_proxy.user and http_proxy.password apply only on Windows; NuGet ignores them here too")
		return proxy
	}
	decrypted, err := decryptPassword(password)
	if err != nil {
		*warnings = append(*warnings, fmt.Sprintf("http_proxy.password unavailable: %v", err))
		return proxy
	}
	proxy.Username, proxy.Password = user, decrypted
	return proxy
}

func credentialsByName(files []*configFile) map[string]credentialItem {
	credentials := make(map[string]credentialItem)
	for _, file := range files {
		for _, item := range file.credentials {
			if _, known := credentials[item.source]; !known {
				credentials[item.source] = item
			}
		}
	}
	return credentials
}

// buildSource expands a declared source and resolves a local feed against the
// directory of the file that declared it.
func buildSource(item sourceItem, file *configFile, credentials map[string]credentialItem, env Environment, warnings *[]string) Source {
	value := expandEnv(item.value, env)
	if !isHTTP(value) {
		value = resolveLocalPath(value, filepath.Dir(file.path))
	}
	source := Source{Name: item.key, URL: value}
	if !file.builtin {
		source.ConfiguredIn = file.path
	}
	source.Username, source.Password = sourceCredential(item.key, credentials, env, warnings)
	return source
}

// credentialEnvPattern is NuGet's format for NuGetPackageSourceCredentials_<name>.
var credentialEnvPattern = regexp.MustCompile(`(?i)^Username=(.*?);\s*Password=(.*?)(?:;ValidAuthenticationTypes=(.*?))?$`)

// sourceCredential returns Basic credentials for a source. The environment
// variable takes precedence over configuration; a malformed variable is ignored.
func sourceCredential(name string, configured map[string]credentialItem, env Environment, warnings *[]string) (string, string) {
	if raw, ok := env.lookup("NuGetPackageSourceCredentials_" + name); ok {
		if match := credentialEnvPattern.FindStringSubmatch(strings.TrimSpace(raw)); match != nil {
			return basicCredential(name, match[1], match[2], match[3], warnings)
		}
	}
	item, ok := configured[name]
	if !ok {
		return "", ""
	}
	password := expandEnv(item.clearText, env)
	if item.encrypted {
		decrypted, err := decryptPassword(expandEnv(item.password, env))
		if err != nil {
			*warnings = append(*warnings, fmt.Sprintf("source %q: encrypted password unavailable: %v", name, err))
			return "", ""
		}
		password = decrypted
	}
	return basicCredential(name, expandEnv(item.username, env), password, expandEnv(item.authTypes, env), warnings)
}

// basicCredential applies NuGet's rules for when a credential is sent: both
// parts must be present and Basic must be an allowed authentication type.
func basicCredential(name, username, password, authTypes string, warnings *[]string) (string, string) {
	if username == "" || password == "" {
		return "", ""
	}
	if strings.TrimSpace(authTypes) != "" {
		allowed := false
		for _, authType := range strings.Split(authTypes, ",") {
			allowed = allowed || strings.EqualFold(strings.TrimSpace(authType), "basic")
		}
		if !allowed {
			*warnings = append(*warnings, fmt.Sprintf("source %q: credentials do not allow Basic authentication", name))
			return "", ""
		}
	}
	return username, password
}

// expandEnv matches .NET Environment.ExpandEnvironmentVariables, which NuGet
// applies on every platform: %NAME% expands when defined and stays literal
// otherwise. $NAME is never expanded.
func expandEnv(value string, env Environment) string {
	var b strings.Builder
	for {
		start := strings.IndexByte(value, '%')
		if start < 0 {
			break
		}
		end := strings.IndexByte(value[start+1:], '%')
		if end < 0 {
			break
		}
		end += start + 1
		b.WriteString(value[:start])
		name := value[start+1 : end]
		if expanded, ok := env.lookup(name); ok && name != "" {
			b.WriteString(expanded)
			value = value[end+1:]
			continue
		}
		// The closing % may open the next variable.
		b.WriteString(value[start:end])
		value = value[end:]
	}
	b.WriteString(value)
	return b.String()
}
