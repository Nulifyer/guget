package nuget

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/configmerge"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
)

// contentFile is a file under content/ that a package puts in a project.
type contentFile struct {
	name string // in the package
	path string // from the project's folder, with the extension of its handling
	data []byte
}

// The extensions that say how a content file is handled, and not copied: a
// fragment merged into the file named before it, a text with $tokens$, and
// the transforms of an install or an uninstall.
const (
	extMerge     = ".transform"
	extTokens    = ".pp"
	extInstall   = ".install.xdt"
	extUninstall = ".uninstall.xdt"
)

// handling splits the path of a content file from its extension.
func (f contentFile) handling() (target, extension string) {
	for _, extension := range []string{extMerge, extTokens, extInstall, extUninstall} {
		if len(f.path) > len(extension) && strings.EqualFold(f.path[len(f.path)-len(extension):], extension) {
			if target := f.path[:len(f.path)-len(extension)]; !strings.EqualFold(path.Base(target), "packages.config") {
				return target, extension
			}
		}
	}
	return f.path, ""
}

// contentPath is where in a project the content file name goes: without
// content/, and without its framework's folder unless its group is for any
// framework.
func contentPath(name string, forAny bool) string {
	_, rest, _ := strings.Cut(name, "/")
	if folder, file, ok := strings.Cut(rest, "/"); ok && !forAny && folder != "" && file != "" {
		return file
	}
	return rest
}

// installOrder sorts content files as NuGet adds them (PackageItemComparer).
func installOrder(files []contentFile) []contentFile {
	out := slices.Clone(files)
	slices.SortStableFunc(out, func(a, b contentFile) int {
		x, y := strings.ToUpper(a.name), strings.ToUpper(b.name)
		switch {
		case x == y:
			return 0
		case strings.HasPrefix(x, y):
			return -1
		case strings.HasPrefix(y, x):
			return 1
		}
		return strings.Compare(y, x)
	})
	return out
}

const webApplication = "{349c5851-65df-11da-9384-00065b846f21}"

// configContent plans the content files of one update. It does what Visual
// Studio does with a file in the project's folder, where nuget.exe would
// lose a file that both versions have, and leaves every changed file.
type configContent struct {
	pending []edit.Change
	dir     string
	project []byte // the project file, as the edits before it leave it
	source  string // the extension of the project language's source files
	web     bool
	files   map[string]*contentState // by lower-cased path
	order   []string
	// old are the paths of the old version's files.
	old       []string
	warnings  []string
	name      string // the project file's
	redirects string // the warning of redirect, or ""
}

// configID names a package of one version.
type configID struct{ id, version string }

func (id configID) String() string { return id.id + " " + id.version }

func (a configAssets) named() configID { return configID{a.id, a.version} }

// contentState is a file of the project's folder in an update.
type contentState struct {
	path   string // from the project's folder, as on disk
	before []byte // nil when there is none
	now    []byte // nil for none
	// kept is set for a file that is not the package's: changed, or there
	// before it.
	kept bool
	// by is the package that put it there, else the one that moves, and
	// config is set for a config file packages edit, which is no package's.
	by     configID
	config bool
}

func newConfigContent(pending []edit.Change, manifest string, project []byte) *configContent {
	c := &configContent{pending: pending, dir: filepath.Dir(manifest), name: filepath.Base(manifest), project: project, files: map[string]*contentState{}}
	c.source = map[string]string{".csproj": ".cs", ".vbproj": ".vb", ".fsproj": ".fs"}[strings.ToLower(filepath.Ext(manifest))]
	kinds, _ := projectedit.Property(project, "ProjectTypeGuids")
	c.web = strings.Contains(strings.ToLower(kinds), webApplication)
	return c
}

// supports reports whether the project takes the file at path: a web project
// no app.config, and another no web.config.
func (c *configContent) supports(file string) bool {
	name, prefix := strings.ToLower(path.Base(file)), "web."
	if c.web {
		prefix = "app."
	}
	return path.Base(file) != "_._" && !(strings.HasPrefix(name, prefix) && strings.HasSuffix(name, ".config"))
}

// localName is a path guget writes under a project's folder on any system.
var localName = regexp.MustCompile(`^[^<>:"|?*\\\x00-\x1f]*[^<>:"|?*\\\x00-\x1f. ]$`)

// file is the state of the file at rel, found without regard to case.
func (c *configContent) file(rel string) (*contentState, error) {
	key := strings.ToLower(rel)
	if state := c.files[key]; state != nil {
		return state, nil
	}
	if !fs.ValidPath(rel) {
		return nil, fmt.Errorf("the package has the path %q", rel)
	}
	at := c.dir
	for _, part := range strings.Split(rel, "/") {
		if !localName.MatchString(part) {
			return nil, fmt.Errorf("the package has the path %q", rel)
		}
		name := part
		if _, err := os.Lstat(filepath.Join(at, part)); err != nil {
			entries, _ := os.ReadDir(at) // none in a folder that is not there
			for _, entry := range entries {
				if strings.EqualFold(entry.Name(), part) {
					name = entry.Name()
				}
			}
		}
		at = filepath.Join(at, name)
	}
	found, err := filepath.Rel(c.dir, at)
	if err != nil {
		return nil, err
	}
	state := &contentState{path: filepath.ToSlash(found)}
	switch state.before, err = edit.ReadAfter(c.pending, at); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read %s: %w", state.path, err)
	case state.before == nil:
		state.before = []byte{}
	}
	state.now = state.before
	c.files[key], c.order = state, append(c.order, key)
	return state, nil
}

// remove takes out the content of a package, in its version's order. others
// reads the content of the project's other packages.
func (c *configContent) remove(assets configAssets, others func() ([]configAssets, error)) error {
	for _, f := range assets.content {
		target, extension := f.handling()
		if !c.supports(target) || extension == extInstall {
			continue
		}
		state, err := c.file(target)
		if err != nil {
			return err
		}
		if state.config = state.config || extension == extUninstall || extension == extMerge; extension != extUninstall && extension != extMerge {
			c.old = append(c.old, target)
		}
		if state.now == nil {
			continue
		}
		fail := func(err error) error { return fmt.Errorf("%s: %s: %w", state.path, path.Base(f.name), err) }
		switch extension {
		case extMerge:
			fragment, err := c.tokens(f.data)
			if err != nil {
				return fail(err)
			}
			packages, err := others()
			if err != nil {
				return err
			}
			var fragments [][]byte
			for _, other := range packages {
				for _, o := range other.content {
					if strings.EqualFold(contentPath(o.name, assets.contentAny), f.path) {
						fragment, err := c.tokens(o.data)
						if err != nil {
							return fmt.Errorf("%s %s: %w", other.id, path.Base(o.name), err)
						}
						fragments = append(fragments, fragment)
					}
				}
			}
			if state.now, err = configmerge.Remove(state.now, fragment, fragments); err != nil {
				return fail(err)
			}
		case extUninstall:
			if err := c.transform(state, f); err != nil {
				return fail(err)
			}
		default:
			data, err := c.written(f, extension)
			if err != nil {
				return fail(err)
			}
			if sameContent(state.now, data) {
				state.now = nil
			} else {
				c.keep(state)
			}
		}
	}
	return nil
}

// add puts in the content of a package.
func (c *configContent) add(assets configAssets) error {
	for _, f := range installOrder(assets.content) {
		target, extension := f.handling()
		if !c.supports(target) || extension == extUninstall {
			continue
		}
		state, err := c.file(target)
		if err != nil {
			return err
		}
		state.config = state.config || extension == extInstall || extension == extMerge
		fail := func(err error) error { return fmt.Errorf("%s: %s: %w", state.path, path.Base(f.name), err) }
		switch extension {
		case extMerge:
			fragment, err := c.tokens(f.data)
			if err != nil {
				return fail(err)
			}
			if state.now, err = configmerge.Merge(state.now, fragment); err != nil {
				return fail(err)
			}
		case extInstall:
			if state.now == nil {
				continue
			}
			if err := c.transform(state, f); err != nil {
				return fail(err)
			}
		default:
			data, err := c.written(f, extension)
			switch {
			case err != nil:
				return fail(err)
			case state.now == nil:
				state.now, state.by = data, assets.named()
			case !state.kept && !sameContent(state.now, data):
				c.keep(state)
			}
		}
	}
	return nil
}

func (c *configContent) transform(state *contentState, f contentFile) error {
	xdt, err := c.tokens(f.data)
	if err != nil {
		return err
	}
	now, err := configmerge.Transform(state.now, xdt)
	if err == nil {
		state.now = now
	}
	return err
}

func (c *configContent) keep(state *contentState) {
	state.kept = true
	c.warnings = append(c.warnings, state.path+" changed, kept")
}

// written is what f puts in the project.
func (c *configContent) written(f contentFile, extension string) ([]byte, error) {
	if extension == extTokens {
		return c.tokens(f.data)
	}
	return f.data, nil
}

var token = regexp.MustCompile(`\$([\pL\pN_]*)\$`)

// tokens is the text in data with the project's value of each $property$, in
// UTF-8 without a byte order mark.
func (c *configContent) tokens(data []byte) ([]byte, error) {
	data, err := utf8Text(data)
	if err != nil {
		return nil, err
	}
	out := token.ReplaceAllFunc(data, func(match []byte) []byte {
		name := string(match[1 : len(match)-1])
		if name == "" {
			return []byte("$")
		}
		value, plain := c.property(name)
		if !plain {
			err = cmp.Or(err, fmt.Errorf("the project gives $%s$ no plain value", name))
		}
		return []byte(value)
	})
	return out, err
}

// property is the value Visual Studio has for a $token$: one of the project
// itself, else a property of the project file.
func (c *configContent) property(name string) (string, bool) {
	switch strings.ToLower(name) {
	case "projectname":
		return strings.TrimSuffix(c.name, filepath.Ext(c.name)), true
	case "filename":
		return c.name, true
	case "targetframeworkmoniker":
		version, plain := projectedit.Property(c.project, "TargetFrameworkVersion")
		_, profile := projectedit.Property(c.project, "TargetFrameworkProfile")
		return ".NETFramework,Version=" + version, plain && !profile
	}
	return projectedit.Property(c.project, name)
}

// utf8Text is the text in data, of UTF-8 or of UTF-16 with a byte order mark,
// in UTF-8 without one.
func utf8Text(data []byte) ([]byte, error) {
	little, big := bytes.HasPrefix(data, []byte("\xff\xfe")), bytes.HasPrefix(data, []byte("\xfe\xff"))
	if (little || big) && len(data)%2 == 0 {
		units := make([]uint16, 0, len(data)/2)
		for i := 2; i < len(data); i += 2 {
			low, high := data[i], data[i+1]
			if big {
				low, high = high, low
			}
			units = append(units, uint16(low)|uint16(high)<<8)
		}
		return []byte(string(utf16.Decode(units))), nil
	}
	if !utf8.Valid(data) {
		return nil, errors.New("it is not UTF-8")
	}
	return bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), nil
}

// sameContent is NuGet's test for a file a package wrote (StreamUtility): a
// binary file is the same by its bytes, a text by its lines, without those
// between two markers.
func sameContent(a, b []byte) bool {
	if bytes.IndexByte(b[:min(len(b), 30)], 0) >= 0 {
		return bytes.Equal(a, b)
	}
	return slices.Equal(contentLines(a), contentLines(b))
}

func contentLines(data []byte) []string {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var out []string
	ignored := false
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(nil, len(data)+1)
	lines.Split(scanLine)
	for lines.Scan() {
		line := lines.Text()
		switch upper := strings.ToUpper(line); {
		case strings.Contains(upper, "NUGET: END LICENSE TEXT"):
			ignored = false
		case strings.Contains(upper, "NUGET: BEGIN LICENSE TEXT"):
			ignored = true
		case !ignored:
			out = append(out, line)
		}
	}
	return out
}

// scanLine splits lines that end in \r, \n or both.
func scanLine(data []byte, atEOF bool) (int, []byte, error) {
	at := bytes.IndexAny(data, "\r\n")
	switch {
	case at < 0 && atEOF && len(data) > 0:
		return len(data), data, nil
	case at < 0 || data[at] == '\r' && at+1 == len(data) && !atEOF:
		return 0, nil, nil
	case data[at] == '\r' && at+1 < len(data) && data[at+1] == '\n':
		return at + 2, data[:at], nil
	}
	return at + 1, data[:at], nil
}

// movedAssembly is a strong-named assembly an update writes, and whether the
// version before had it at another version.
type movedAssembly struct {
	configmerge.Assembly
	moved bool
}

// movedAssemblies are the strong-named assemblies of the update of assets[0]
// to the rest.
func movedAssemblies(assets []configAssets) []movedAssembly {
	var out []movedAssembly
	if len(assets) == 0 {
		return nil
	}
	for _, read := range assets[1:] {
		for _, r := range read.references {
			now := assemblyOf(r)
			if now.Token == "" {
				continue
			}
			was := slices.IndexFunc(assets[0].references, func(o projectedit.AssemblyReference) bool { return strings.EqualFold(o.Assembly, r.Assembly) })
			out = append(out, movedAssembly{now, was >= 0 && assemblyOf(assets[0].references[was]).Version != now.Version})
		}
	}
	return out
}

// assemblyOf is the identity in r's Include, without a Token for an assembly
// that is not strong-named.
func assemblyOf(r projectedit.AssemblyReference) configmerge.Assembly {
	parts := strings.Split(r.Include, ", ")
	out := configmerge.Assembly{Name: parts[0]}
	for _, part := range parts[1:] {
		switch key, value, _ := strings.Cut(part, "="); key {
		case "Version":
			out.Version = value
		case "Culture":
			out.Culture = value
		case "PublicKeyToken":
			if value != "null" {
				out.Token = value
			}
		}
	}
	return out
}

// redirect brings the binding redirects the project's config file has for the
// assemblies to their versions. It adds none, which only Visual Studio can,
// as it reads what every assembly of the project refers to: a warning says
// so when an assembly moved and has none.
func (c *configContent) redirect(assemblies []movedAssembly) error {
	if len(assemblies) == 0 {
		return nil
	}
	name := "app.config"
	if c.web {
		name = "web.config"
	}
	state, err := c.file(name)
	if err != nil {
		return err
	}
	unchecked := false
	for _, a := range assemblies {
		found := false
		if state.now != nil {
			var after []byte
			if after, found, err = configmerge.Redirect(state.now, a.Assembly); err == nil && found && !bytes.Equal(after, state.now) {
				state.now, state.config = after, true
			}
		}
		unchecked = unchecked || a.moved && !found
	}
	if unchecked {
		c.redirects = "binding redirects not checked in " + c.name
	}
	return nil
}

// changes are the edits of the files of an update to moves, and the files
// whose items go and come.
func (c *configContent) changes(moves configID) (changes []edit.Change, removed []string, added []projectedit.AddedFile, err error) {
	for _, key := range c.order {
		state := c.files[key]
		file := filepath.Join(c.dir, filepath.FromSlash(state.path))
		var change edit.Change
		switch {
		case state.before == nil && state.now == nil || state.before != nil && state.now != nil && bytes.Equal(state.before, state.now):
			continue
		case state.now == nil:
			change, err = edit.NewDeletion(file, c.dir)
			removed = append(removed, state.path)
		case state.before == nil:
			change, err = edit.NewCreationWithFolders(file, state.now)
			added = append(added, projectedit.AddedFile{Path: state.path, Follows: c.follows(state.path)})
		default:
			var disk []byte
			if disk, err = edit.ReadBefore(c.pending, file); errors.Is(err, fs.ErrNotExist) {
				err = fmt.Errorf("another update writes %s", state.path)
			}
			if err == nil {
				change, err = edit.NewChange(file, disk, state.now)
			}
			if !state.kept && slices.ContainsFunc(c.old, func(old string) bool { return strings.EqualFold(old, state.path) }) {
				added = append(added, projectedit.AddedFile{Path: state.path})
			}
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if !state.config {
			change.Of = edit.PackageFile{Name: cmp.Or(state.by, moves).id, Version: cmp.Or(state.by, moves).version, Project: c.dir}
		}
		changes = append(changes, change)
	}
	return changes, removed, added, nil
}

var versionInName = regexp.MustCompile(`\d+(\.\d+)+`)

// follows is the old version's file that the one at name takes the place of:
// that of the same name but for a version in it, "jquery-3.3.1.js" for
// "jquery-3.7.1.js".
func (c *configContent) follows(name string) string {
	plain := func(name string) string { return strings.ToLower(versionInName.ReplaceAllString(name, "*")) }
	at := slices.IndexFunc(c.old, func(old string) bool { return plain(old) == plain(name) })
	if at < 0 {
		return ""
	}
	return c.old[at]
}

// libraryItems are the item types Visual Studio gives files in a project that
// is no web application, as far as the samples of visual-studio show them.
var libraryItems = map[string]string{".js": "Content", ".txt": "Content", ".map": "None", ".config": "None"}

// itemType is the type of item for an added file that follows none.
func (c *configContent) itemType(file string) (string, error) {
	switch {
	case c.source != "" && strings.EqualFold(path.Ext(file), c.source):
		return "Compile", nil
	case c.web:
		return "Content", nil
	}
	if kind := libraryItems[strings.ToLower(path.Ext(file))]; kind != "" {
		return kind, nil
	}
	return "", fmt.Errorf("%s: guget cannot tell the item type of %s in a project that is no web application", c.files[strings.ToLower(file)].by, file)
}

// planContent plans what the update of assets[0] to the rest does to the
// files of a project, and the project file's items for them.
func (a *Adapter) planContent(ctx context.Context, pending []edit.Change, s scope, state *configState, manifest string, assets []configAssets) (_ []edit.Change, warnings []string, err error) {
	moved := movedAssemblies(assets)
	if len(moved) == 0 && !slices.ContainsFunc(assets, func(read configAssets) bool { return len(read.content) > 0 }) {
		return nil, nil, nil
	}
	project, err := edit.ReadAfter(pending, manifest)
	if err != nil {
		return nil, nil, err
	}
	c := newConfigContent(pending, manifest, project)
	var others []configAssets
	read := false
	err = c.remove(assets[0], func() ([]configAssets, error) {
		if read {
			return others, nil
		}
		var reads []configRead
		for _, id := range state.order {
			if entry := state.listed[id]; !strings.EqualFold(id, assets[0].id) {
				reads = append(reads, configRead{entry.ID, nugetversion.ParseSemVer(entry.Version), state.target})
			}
		}
		var err error
		others, err = a.configAssets(ctx, s, reads)
		read = err == nil
		return others, err
	})
	of := func(read configAssets, err error) error {
		if err != nil && !errors.Is(err, ecosystem.ErrNoAnswer) {
			err = fmt.Errorf("%s %s: %w", read.id, read.version, err)
		}
		return err
	}
	if err := of(assets[0], err); err != nil {
		return nil, nil, err
	}
	for _, read := range assets[1:] {
		if err := of(read, c.add(read)); err != nil {
			return nil, nil, err
		}
	}
	if err := c.redirect(moved); err != nil {
		return nil, nil, err
	}
	changes, removed, added, err := c.changes(assets[min(1, len(assets)-1)].named())
	if err != nil {
		return nil, nil, err
	}
	change, err := projectedit.SetFiles(pending, manifest, removed, added, c.itemType)
	if err != nil {
		return nil, nil, err
	}
	for _, warning := range c.warnings {
		warnings = append(warnings, assets[min(1, len(assets)-1)].named().String()+": "+warning)
	}
	if c.redirects != "" {
		warnings = append(warnings, c.redirects)
	}
	return append([]edit.Change{change}, changes...), warnings, nil
}
