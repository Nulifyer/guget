package npm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// lockfileNames maps each lockfile to the package manager that writes it, in
// the order guget prefers them when a directory has several.
var lockfileNames = []struct{ name, tool string }{
	{"bun.lock", "bun"},
	{"pnpm-lock.yaml", "pnpm"},
	{"yarn.lock", "yarn"},
	{"package-lock.json", "npm"},
	{"npm-shrinkwrap.json", "npm"},
	{"deno.lock", "deno"},
	{"bun.lockb", "bun"},
}

// lockfile answers which version a lockfile installed for a declared
// dependency of one project.
type lockfile interface {
	// resolved returns the version installed for dependency name of the
	// project in projectDir (slash-separated, relative to the lockfile's
	// directory; "" for the root) and named projectName, declared as spec.
	resolved(projectDir, projectName, name, spec string) string
}

func readLockfile(path string) (lockfile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	switch filepath.Base(path) {
	case "package-lock.json", "npm-shrinkwrap.json":
		return parsePackageLock(data)
	case "bun.lock":
		return parseBunLock(data)
	case "pnpm-lock.yaml":
		return parsePnpmLock(data), nil
	case "yarn.lock":
		return parseYarnLock(data), nil
	case "deno.lock":
		return parseDenoLock(data)
	case "bun.lockb":
		// The binary format is undocumented and versioned with bun. bun
		// prints it as a yarn v1 lockfile in a few milliseconds, so this is
		// the one lockfile guget asks the package manager to read.
		text, err := printBunLockb(path)
		if err != nil {
			return nil, fmt.Errorf("bun.lockb is binary and bun could not print it (%v); install bun, or run `bun install --save-text-lockfile` to write bun.lock", err)
		}
		return parseYarnLock(text), nil
	}
	return nil, fmt.Errorf("%s is not a lockfile guget reads", filepath.Base(path))
}

// printBunLockb runs `bun <lockfile>`, which prints a bun.lockb as yarn v1
// text. Tests replace it.
var printBunLockb = func(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bun", filepath.Base(path))
	cmd.Dir = filepath.Dir(path)
	return cmd.Output()
}

// packageLock reads package-lock.json versions 2 and 3, whose packages map is
// keyed by install path.
type packageLock struct {
	packages map[string]struct {
		Version  string `json:"version"`
		Resolved string `json:"resolved"`
		Link     bool   `json:"link"`
	}
}

func parsePackageLock(data []byte) (*packageLock, error) {
	var doc struct {
		LockfileVersion int `json:"lockfileVersion"`
		Packages        map[string]struct {
			Version  string `json:"version"`
			Resolved string `json:"resolved"`
			Link     bool   `json:"link"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if doc.LockfileVersion < 2 {
		return nil, fmt.Errorf("package-lock.json version %d has no packages map; run npm install to upgrade it", doc.LockfileVersion)
	}
	return &packageLock{packages: doc.Packages}, nil
}

// resolved follows Node's module resolution from the project directory up to
// the root: projectDir/node_modules/name, then each parent's node_modules.
func (l *packageLock) resolved(projectDir, _, name, _ string) string {
	dir := projectDir
	for {
		key := path.Join(dir, "node_modules", name)
		if entry, ok := l.packages[key]; ok {
			if entry.Link {
				if target, ok := l.packages[entry.Resolved]; ok {
					return target.Version
				}
			}
			return entry.Version
		}
		if dir == "" || dir == "." {
			return ""
		}
		dir = path.Dir(dir)
		if dir == "." {
			dir = ""
		}
	}
}

// bunLock reads the text bun.lock. Its packages map is keyed by the package
// name, or by "<dependent>/<name>" for a copy nested under one dependent.
type bunLock struct {
	packages map[string][]json.RawMessage
}

func parseBunLock(data []byte) (*bunLock, error) {
	var doc struct {
		Packages map[string][]json.RawMessage `json:"packages"`
	}
	if err := json.Unmarshal(stripJSONCTrailingCommas(data), &doc); err != nil {
		return nil, err
	}
	return &bunLock{packages: doc.Packages}, nil
}

func (l *bunLock) resolved(_, projectName, name, _ string) string {
	keys := []string{name}
	if projectName != "" {
		keys = []string{projectName + "/" + name, name}
	}
	for _, key := range keys {
		entry, ok := l.packages[key]
		if !ok || len(entry) == 0 {
			continue
		}
		var id string
		if json.Unmarshal(entry[0], &id) != nil {
			continue
		}
		// id is "name@version" or "name@workspace:dir"; the name may be scoped.
		at := strings.LastIndex(id, "@")
		if at <= 0 {
			continue
		}
		version := id[at+1:]
		if strings.HasPrefix(version, "workspace:") {
			// A workspace link has no registry version.
			return ""
		}
		return version
	}
	return ""
}

// stripJSONCTrailingCommas removes commas that directly precede a closing
// brace or bracket, outside strings, so bun.lock decodes as JSON.
func stripJSONCTrailingCommas(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(data) && (data[j] == ' ' || data[j] == '\n' || data[j] == '\r' || data[j] == '\t') {
				j++
			}
			if j < len(data) && (data[j] == '}' || data[j] == ']') {
				continue
			}
		}
		out = append(out, c)
	}
	return out
}

// pnpmLock reads pnpm-lock.yaml version 6 and later, whose importers map
// records each project's specifier and resolved version.
type pnpmLock struct {
	importers *yamlNode
}

func parsePnpmLock(data []byte) *pnpmLock {
	return &pnpmLock{importers: parseYAMLite(data).get("importers")}
}

func (l *pnpmLock) resolved(projectDir, _, name, _ string) string {
	key := projectDir
	if key == "" {
		key = "."
	}
	importer := l.importers.get(key)
	for _, section := range dependencySections {
		version := importer.str(section, name, "version")
		if version == "" {
			continue
		}
		if strings.HasPrefix(version, "link:") || strings.HasPrefix(version, "file:") {
			return ""
		}
		// Peer-dependency suffixes such as 18.3.1(react@18.3.1) are not
		// part of the version.
		if paren := strings.IndexByte(version, '('); paren > 0 {
			version = version[:paren]
		}
		return version
	}
	return ""
}

// yarnLock reads yarn.lock, both the v1 format and the YAML of Yarn 2 and
// later. Entries are keyed by every "name@range" that resolved to them.
type yarnLock struct {
	byDescriptor map[string]string
}

func parseYarnLock(data []byte) *yarnLock {
	l := &yarnLock{byDescriptor: map[string]string{}}
	var descriptors []string
	for _, raw := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		if raw[0] != ' ' {
			header := strings.TrimSuffix(strings.TrimSpace(raw), ":")
			descriptors = descriptors[:0]
			for _, part := range strings.Split(header, ",") {
				part = strings.Trim(strings.TrimSpace(part), `"`)
				if part != "" && part != "__metadata" {
					descriptors = append(descriptors, part)
				}
			}
			continue
		}
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, "  ") || strings.HasPrefix(raw, "    ") {
			continue
		}
		var version string
		switch {
		case strings.HasPrefix(line, "version: "):
			version = strings.Trim(strings.TrimPrefix(line, "version: "), `"`)
		case strings.HasPrefix(line, "version "):
			version = strings.Trim(strings.TrimPrefix(line, "version "), `"`)
		default:
			continue
		}
		for _, descriptor := range descriptors {
			l.byDescriptor[descriptor] = version
			// Yarn 2+ writes name@npm:range for registry packages.
			if at := strings.LastIndex(descriptor, "@npm:"); at > 0 {
				l.byDescriptor[descriptor[:at]+"@"+descriptor[at+len("@npm:"):]] = version
			}
		}
	}
	return l
}

func (l *yarnLock) resolved(_, _, name, spec string) string {
	return l.byDescriptor[name+"@"+spec]
}

// denoLock reads deno.lock (version 3 and later), whose specifiers map
// records what each "npm:name@range" resolved to.
type denoLock struct {
	specifiers map[string]string
}

func parseDenoLock(data []byte) (*denoLock, error) {
	var doc struct {
		Specifiers map[string]string `json:"specifiers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	return &denoLock{specifiers: doc.Specifiers}, nil
}

func (l *denoLock) resolved(_, _, name, spec string) string {
	version := l.specifiers["npm:"+name+"@"+spec]
	// Versions with peer suffixes look like 1.2.3_peer@4.5.6.
	if cut := strings.IndexByte(version, '_'); cut > 0 {
		version = version[:cut]
	}
	return version
}

// LockfileNames returns the base names of the lockfiles the adapter reads, so
// a caller can watch them beside each package.json.
func LockfileNames() []string {
	names := make([]string, len(lockfileNames))
	for i, candidate := range lockfileNames {
		names[i] = candidate.name
	}
	return names
}
