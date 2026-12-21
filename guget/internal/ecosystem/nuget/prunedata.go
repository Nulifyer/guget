package nuget

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// dotnetRoot is the folder of the dotnet that runs restore: the one on
// PATH, through its links.
var dotnetRoot = func() (string, error) {
	path, err := exec.LookPath("dotnet")
	if err != nil {
		return "", err
	}
	if path, err = filepath.EvalSymlinks(path); err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

// dotnetSDK is the .NET SDK restore uses for a project.
type dotnetSDK struct {
	root    string
	version nugetversion.SemVer
	name    string // the folder under sdk
}

// pruneSDK finds the SDK dotnet picks for the project in dir: the one
// global.json asks for, as the dotnet host rolls forward, else the
// highest installed. why says what guget does not know.
func pruneSDK(dir string) (*dotnetSDK, string) {
	for _, name := range []string{"DOTNET_MSBUILD_SDK_RESOLVER_SDKS_DIR", "DOTNET_MSBUILD_SDK_RESOLVER_SDKS_VER", "DOTNET_MSBUILD_SDK_RESOLVER_CLI_DIR"} {
		if os.Getenv(name) != "" {
			return nil, name + " is set"
		}
	}
	root, err := dotnetRoot()
	if err != nil {
		return nil, "no dotnet is on PATH"
	}
	entries, err := os.ReadDir(filepath.Join(root, "sdk"))
	if err != nil {
		return nil, "no .NET SDK is installed"
	}
	var installed []dotnetSDK
	for _, entry := range entries {
		v := nugetversion.ParseSemVer(entry.Name())
		if !entry.IsDir() || !v.IsValid() || v.Revision != 0 {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, "sdk", entry.Name(), "dotnet.dll")); err != nil {
			continue
		}
		installed = append(installed, dotnetSDK{root: root, version: v, name: entry.Name()})
	}
	if len(installed) == 0 {
		return nil, "no .NET SDK is installed"
	}
	want, why := readGlobalJSON(dir)
	if why != "" {
		return nil, why
	}
	sdk, ok := want.pick(installed)
	if !ok {
		return nil, "global.json asks for a .NET SDK that is not installed"
	}
	return &sdk, ""
}

// sdkRequest is the sdk section of global.json.
type sdkRequest struct {
	version         nugetversion.SemVer
	hasVersion      bool
	rollForward     string
	allowPrerelease bool
}

// readGlobalJSON reads the sdk section of the global.json nearest dir.
func readGlobalJSON(dir string) (sdkRequest, string) {
	req := sdkRequest{rollForward: "latestmajor", allowPrerelease: true}
	path := ""
	for d := dir; ; {
		candidate := filepath.Join(d, "global.json")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			path = candidate
			break
		}
		parent := filepath.Dir(d)
		if parent == d {
			return req, ""
		}
		d = parent
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return req, "global.json is not read"
	}
	var document struct {
		SDK *struct {
			Version         *string         `json:"version"`
			RollForward     *string         `json:"rollForward"`
			AllowPrerelease *bool           `json:"allowPrerelease"`
			Paths           json.RawMessage `json:"paths"`
		} `json:"sdk"`
	}
	if err := json.Unmarshal(stripJSONComments(data), &document); err != nil {
		return req, "global.json is not read"
	}
	sdk := document.SDK
	if sdk == nil {
		return req, ""
	}
	if len(sdk.Paths) > 0 && string(sdk.Paths) != "null" {
		return req, "the sdk paths of global.json are left to restore"
	}
	if sdk.AllowPrerelease != nil {
		req.allowPrerelease = *sdk.AllowPrerelease
	}
	if sdk.Version != nil {
		req.version = nugetversion.ParseSemVer(strings.TrimSpace(*sdk.Version))
		if !req.version.IsValid() || req.version.Revision != 0 {
			return req, fmt.Sprintf("the SDK version %q of global.json is not covered", *sdk.Version)
		}
		req.hasVersion = true
		req.rollForward = "patch"
		if req.version.IsPreRelease() && !req.allowPrerelease {
			return req, "the SDK version of global.json is not covered"
		}
	}
	if sdk.RollForward != nil {
		req.rollForward = strings.ToLower(strings.TrimSpace(*sdk.RollForward))
		switch req.rollForward {
		case "patch", "feature", "minor", "major", "latestpatch", "latestfeature", "latestminor", "latestmajor", "disable":
		default:
			return req, fmt.Sprintf("rollForward %q of global.json is not covered", *sdk.RollForward)
		}
		if !req.hasVersion && req.rollForward != "latestmajor" {
			return req, "global.json sets rollForward without a version"
		}
	}
	return req, ""
}

// band is an SDK version's feature band: its patch number without the
// last two digits.
func band(v nugetversion.SemVer) int { return v.Patch / 100 }

// pick is the SDK the dotnet host picks from installed for req.
func (req sdkRequest) pick(installed []dotnetSDK) (dotnetSDK, bool) {
	var usable []dotnetSDK
	for _, sdk := range installed {
		if sdk.version.IsPreRelease() && !req.allowPrerelease && !(req.hasVersion && sdk.version.Compare(req.version) == 0) {
			continue
		}
		if req.hasVersion && sdk.version.Compare(req.version) < 0 {
			continue
		}
		usable = append(usable, sdk)
	}
	highest := func(keep func(dotnetSDK) bool) (dotnetSDK, bool) {
		var best dotnetSDK
		found := false
		for _, sdk := range usable {
			if keep(sdk) && (!found || sdk.version.Compare(best.version) > 0) {
				best, found = sdk, true
			}
		}
		return best, found
	}
	if !req.hasVersion {
		return highest(func(dotnetSDK) bool { return true })
	}
	r := req.version
	sameBand := func(s dotnetSDK) bool {
		return s.version.Major == r.Major && s.version.Minor == r.Minor && band(s.version) == band(r)
	}
	// nextBand is the latest patch of the lowest band above the requested
	// one that keep allows.
	nextBand := func(keep func(dotnetSDK) bool) (dotnetSDK, bool) {
		var low dotnetSDK
		found := false
		for _, s := range usable {
			if !keep(s) || sameBand(s) {
				continue
			}
			if !found || bandKey(s.version) < bandKey(low.version) {
				low, found = s, true
			}
		}
		if !found {
			return dotnetSDK{}, false
		}
		return highest(func(s dotnetSDK) bool { return bandKey(s.version) == bandKey(low.version) })
	}
	sameMinor := func(s dotnetSDK) bool { return s.version.Major == r.Major && s.version.Minor == r.Minor }
	sameMajor := func(s dotnetSDK) bool { return s.version.Major == r.Major }
	switch req.rollForward {
	case "disable":
		for _, s := range usable {
			if s.version.Compare(r) == 0 {
				return s, true
			}
		}
		return dotnetSDK{}, false
	case "patch":
		for _, s := range usable {
			if s.version.Compare(r) == 0 {
				return s, true
			}
		}
		return highest(sameBand)
	case "latestpatch":
		return highest(sameBand)
	case "latestfeature":
		return highest(sameMinor)
	case "latestminor":
		return highest(sameMajor)
	case "latestmajor":
		return highest(func(dotnetSDK) bool { return true })
	}
	if s, ok := highest(sameBand); ok {
		return s, true
	}
	if s, ok := nextBand(sameMinor); ok {
		return s, true
	}
	if req.rollForward == "feature" {
		return dotnetSDK{}, false
	}
	if s, ok := nextBand(sameMajor); ok {
		return s, true
	}
	if req.rollForward == "minor" {
		return dotnetSDK{}, false
	}
	return nextBand(func(dotnetSDK) bool { return true })
}

// bandKey orders feature bands.
func bandKey(v nugetversion.SemVer) int64 {
	return int64(v.Major)<<40 | int64(v.Minor)<<20 | int64(band(v))
}

// pruneFrameworks are the shared frameworks the SDK has pruning data for.
var pruneFrameworks = []string{"Microsoft.NETCore.App", "Microsoft.AspNetCore.App", "Microsoft.WindowsDesktop.App"}

// packagesToPrune is what the SDK's GetPackagesToPrune gives restore for
// tf with the shared frameworks refs: the packages the frameworks
// provide, by lowercase name, each with the highest version restore
// prunes. For .NET 10 and later the SDK reads them from its
// PrunePackageData folder, else from the targeting pack in its packs
// folder; for other frameworks the data is built into the SDK and guget
// does not read it (why).
func (s *dotnetSDK) packagesToPrune(tf framework.TargetFramework, refs []string) (map[string]nugetversion.SemVer, string) {
	if !tf.IsNetCoreApp(10) {
		return nil, "its data is built into the .NET SDK"
	}
	major, minor := tf.Version[0], tf.Version[1]
	if s.version.Major < major || s.version.Major == major && s.version.Minor < minor {
		return nil, fmt.Sprintf(".NET SDK %s does not target %s", s.name, tf.String())
	}
	if len(refs) == 0 {
		return map[string]nugetversion.SemVer{}, ""
	}
	tfv := fmt.Sprintf("%d.%d", major, minor)
	found := map[string]nugetversion.SemVer{}
	for _, ref := range refs {
		lines, err := os.ReadFile(filepath.Join(s.root, "sdk", s.name, "PrunePackageData", tfv, ref, "PackageOverrides.txt"))
		if errors.Is(err, os.ErrNotExist) {
			lines, err = s.packOverrides(ref, major, minor)
		}
		if err != nil {
			return nil, fmt.Sprintf("no pruning data for %s in .NET SDK %s", ref, s.name)
		}
		for id, v := range parsePackageOverrides(lines) {
			key := strings.ToLower(id)
			if old, ok := found[key]; !ok || v.Compare(old) > 0 {
				found[key] = v
			}
		}
	}
	out := make(map[string]nugetversion.SemVer, len(found))
	for key, v := range found {
		if !v.IsPreRelease() {
			v = nugetversion.ParseSemVer(fmt.Sprintf("%d.%d.32767", v.Major, v.Minor))
		}
		out[key] = v
	}
	return out, ""
}

// packOverrides reads the PackageOverrides.txt of the highest targeting
// pack of ref for the framework version in the SDK's packs folder.
func (s *dotnetSDK) packOverrides(ref string, major, minor int) ([]byte, error) {
	dir := filepath.Join(s.root, "packs", ref+".Ref")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("%d.%d.", major, minor)
	var best nugetversion.SemVer
	bestName := ""
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, entry.Name(), "data", "PackageOverrides.txt")); err != nil {
			continue
		}
		v := nugetversion.ParseSemVer(entry.Name())
		if !v.IsValid() {
			continue
		}
		if bestName == "" || v.Compare(best) > 0 {
			best, bestName = v, entry.Name()
		}
	}
	if bestName == "" {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(filepath.Join(dir, bestName, "data", "PackageOverrides.txt"))
}

// parsePackageOverrides reads "Id|Version" lines; others are skipped.
func parsePackageOverrides(data []byte) map[string]nugetversion.SemVer {
	out := map[string]nugetversion.SemVer{}
	scanner := bufio.NewScanner(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		id, text, ok := strings.Cut(line, "|")
		if !ok {
			continue
		}
		v := nugetversion.ParseSemVer(text)
		if !v.IsValid() {
			continue
		}
		if old, seen := out[id]; !seen || v.Compare(old) > 0 {
			out[id] = v
		}
	}
	return out
}

// stripJSONComments blanks // and /* */ comments outside strings.
func stripJSONComments(data []byte) []byte {
	out := slices.Clone(data)
	inString := false
	for i := 0; i < len(out); i++ {
		switch {
		case inString:
			if out[i] == '\\' {
				i++
			} else if out[i] == '"' {
				inString = false
			}
		case out[i] == '"':
			inString = true
		case out[i] == '/' && i+1 < len(out) && out[i+1] == '/':
			for i < len(out) && out[i] != '\n' {
				out[i] = ' '
				i++
			}
		case out[i] == '/' && i+1 < len(out) && out[i+1] == '*':
			out[i], out[i+1] = ' ', ' '
			i += 2
			for i < len(out) && !(out[i] == '*' && i+1 < len(out) && out[i+1] == '/') {
				if out[i] != '\n' {
					out[i] = ' '
				}
				i++
			}
			if i < len(out) {
				out[i], out[i+1] = ' ', ' '
				i++
			}
		}
	}
	return out
}
