package nuget

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname"
	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/configmerge"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/framework"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/msbuild"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/projectedit"
	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
	"github.com/nulifyer/guget/internal/edit"
	"github.com/nulifyer/guget/internal/parallel"
)

// configAssembly is an assembly a project copies beside its output, and what
// it refers to.
type configAssembly struct {
	configmerge.Assembly        // without a Token when it is not strong-named
	file                 string // its name, or its path under the packages folder
	needs                []clrname.Reference
	unread               bool // what it refers to could not be read
}

func readAssembly(file string, data []byte) (configAssembly, clrname.Name, error) {
	name, needs, err := clrname.ReadReferences(data)
	out := configAssembly{file: file, needs: needs}
	if name.Name != "" {
		out.unread, err = err != nil, nil
		out.Assembly = configmerge.Assembly{Name: name.Name, Version: name.VersionText(), Culture: cmp.Or(name.Culture, "neutral")}
		if len(name.PublicKey) > 0 {
			out.Token = name.Token()
		}
	}
	return out, name, err
}

// configFiles are the assemblies read from disk, by path.
type configFiles struct {
	mu   sync.Mutex
	read map[string]configFile
}

type configFile struct {
	size     int64
	modified time.Time
	assembly configAssembly
	err      error
}

// assembly reads the assembly at path, once while it stays as it is.
func (c *configFiles) assembly(path string) (configAssembly, error) {
	info, err := os.Stat(path)
	if err != nil {
		return configAssembly{}, err
	}
	c.mu.Lock()
	known, ok := c.read[path]
	c.mu.Unlock()
	if ok && known.size == info.Size() && known.modified.Equal(info.ModTime()) {
		return known.assembly, known.err
	}
	if info.Size() > maxAssemblySize {
		return configAssembly{}, errors.New("too large")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return configAssembly{}, err
	}
	known = configFile{size: info.Size(), modified: info.ModTime()}
	known.assembly, _, known.err = readAssembly(filepath.Base(path), data)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.read == nil {
		c.read = map[string]configFile{}
	}
	c.read[path] = known
	return known.assembly, known.err
}

// frameworkAssemblies has a line for each assembly of .NET Framework 4 with
// its version from each framework on, as in the RedistList/FrameworkList.xml
// of the Microsoft.NETFramework.ReferenceAssemblies packages.
//
//go:embed framework_assemblies.txt
var frameworkAssemblies string

var frameworkFolders = []string{"net40", "net45", "net451", "net452", "net46", "net461", "net462", "net47", "net471", "net472", "net48", "net481"}

// frameworkVersions are the assemblies of target by lower-cased name, or nil
// for a framework guget has no list of.
func frameworkVersions(target framework.TargetFramework) map[string]nugetversion.SemVer {
	at := slices.Index(frameworkFolders, configFolder(target))
	if at < 0 {
		return nil
	}
	out := map[string]nugetversion.SemVer{}
	for line := range strings.Lines(frameworkAssemblies) {
		fields := strings.Fields(line)
		for _, field := range fields[1:] {
			from, version, _ := strings.Cut(field, "=")
			switch {
			case slices.Index(frameworkFolders, from) > at:
			case version == "none":
				delete(out, strings.ToLower(fields[0]))
			default:
				out[strings.ToLower(fields[0])] = nugetversion.ParseSemVer(version)
			}
		}
	}
	return out
}

// bindings is what guget finds out about the assemblies of a project.
type bindings struct {
	e         *configEdit
	pending   []edit.Change
	written   []configAssets // the packages of the edit, as it leaves them
	framework map[string]nugetversion.SemVer

	assemblies []configAssembly
	files      map[string]bool // the names of those, lower-cased
	projects   map[string]bool
	unchecked  []string // what it could not read

	mu sync.Mutex // for e.moved, which read asks from several goroutines
}

// needed are the assemblies the project needs a binding redirect of once
// pending is made: strong-named ones that another assembly refers to at
// another version (BindingRedirectResolver), but for those the framework has
// itself (FrameworkAssemblyResolver). unchecked names what of the project
// guget could not read.
func (e *configEdit) needed(ctx context.Context, pending []edit.Change, written []configAssets) (needed []configmerge.Assembly, unchecked []string, err error) {
	b := &bindings{e: e, pending: pending, written: written, framework: frameworkVersions(e.state.target), files: map[string]bool{}, projects: map[string]bool{}}
	if b.framework == nil {
		return nil, []string{"the assemblies of " + configFolder(e.state.target)}, nil
	}
	b.project(ctx, e.now)
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	type key struct{ name, token string }
	byKey := map[key]*configAssembly{}
	for i := range b.assemblies {
		a := &b.assemblies[i]
		if other := byKey[key{a.Name, a.Token}]; other != nil {
			// Visual Studio writes no redirect then.
			return nil, append(b.unchecked, path.Base(other.file)+" and "+path.Base(a.file)+", both "+a.Name), nil
		}
		byKey[key{a.Name, a.Token}] = a
	}
	for _, a := range b.assemblies {
		for _, need := range a.needs {
			target := byKey[key{need.Name, need.Token}]
			if target == nil || target.Token == "" || target.Version == need.Version || slices.Contains(needed, target.Assembly) {
				continue
			}
			if has, ok := b.framework[strings.ToLower(target.Name)]; ok && !nugetversion.ParseSemVer(target.Version).IsNewerThan(has) {
				continue
			}
			needed = append(needed, target.Assembly)
		}
	}
	return needed, b.unchecked, nil
}

func (b *bindings) miss(what string) {
	if !slices.Contains(b.unchecked, what) {
		b.unchecked = append(b.unchecked, what)
	}
}

func (b *bindings) add(a configAssembly) {
	if name := strings.ToLower(path.Base(a.file)); !b.files[name] {
		b.files[name] = true
		b.assemblies = append(b.assemblies, a)
	}
}

// project adds the assemblies of p's References and those of the projects it
// references (EnvDTEProjectUtility.GetAssemblyClosureAsync).
func (b *bindings) project(ctx context.Context, p *msbuild.ParsedProject) {
	if b.projects[p.FilePath] {
		return
	}
	b.projects[p.FilePath] = true
	data, err := edit.ReadAfter(b.pending, p.FilePath)
	if err != nil {
		b.miss(p.FileName)
		return
	}
	references, err := projectedit.ReferencedFiles(data)
	if err != nil {
		b.miss(p.FileName)
		return
	}
	found := make([][]configAssembly, len(references))
	parallel.For(len(references), func(i int) {
		if references[i].Path != "" {
			found[i] = b.read(ctx, p, references[i].Path)
		}
	})
	for i, r := range references {
		_, framework := b.framework[strings.ToLower(r.Assembly)]
		switch {
		case r.Path == "" && !r.Unclear && (framework || strings.EqualFold(r.Assembly, "mscorlib")):
		case r.Path == "":
			b.miss(r.Assembly)
		case found[i] == nil:
			b.miss(path.Base(r.Path))
		default:
			for _, a := range found[i] {
				if a.unread {
					b.miss(path.Base(a.file))
				}
				b.add(a)
			}
		}
	}
	for _, file := range p.ProjectReferences {
		b.e.a.mu.Lock()
		at := slices.IndexFunc(b.e.a.workspace, func(o *msbuild.ParsedProject) bool { return sameFile(o.FilePath, file) })
		var other *msbuild.ParsedProject
		if at >= 0 {
			other = b.e.a.workspace[at]
		}
		b.e.a.mu.Unlock()
		if other == nil || !other.UsesPackagesConfig() && (other.UsesPackageReference || other.Packages.Len() > 0) {
			b.miss(filepath.Base(file))
			continue
		}
		b.project(ctx, other)
	}
}

// read is the assembly file names in p, as the edits leave it: from the edit's
// packages, the packages folder or, for one that is not restored, its package.
// A package that moves later in the same update gives all of its new
// version's. It is nil for one that cannot be read.
func (b *bindings) read(ctx context.Context, p *msbuild.ParsedProject, file string) []configAssembly {
	lower := "/" + strings.ToLower(file)
	in := func(packages []configAssets) []configAssembly {
		for _, read := range packages {
			for _, a := range read.assemblies {
				if strings.HasSuffix(lower, "/"+strings.ToLower(a.file)) {
					return []configAssembly{a}
				}
			}
		}
		return nil
	}
	if found := in(b.written); found != nil {
		return found
	}
	var listed []configRead
	var inside string
	if p == b.e.now {
		// The folder of a package that file is in, by any spelling of its
		// version, and file's path inside it.
		parts := strings.Split(file, "/")
		for _, entry := range b.e.state.listed {
			folder := slices.IndexFunc(parts[:len(parts)-1], func(name string) bool { return isFolderOf(name, entry) })
			if folder < 0 {
				continue
			}
			inside = strings.Join(parts[folder+1:], "/")
			at := nugetversion.ParseSemVer(entry.Version)
			listed = []configRead{{entry.ID, at, b.e.state.target}}
			if b.e.moved == nil {
				continue
			}
			b.mu.Lock()
			target := b.e.moved.To(p.FilePath, entry.ID)
			b.mu.Unlock()
			if to := nugetversion.ParseSemVer(target); to.IsValid() && !to.Equal(at) {
				listed[0].version = to
				packages, err := b.e.a.configAssets(ctx, b.e.scope, listed)
				if err != nil {
					return nil
				}
				return append([]configAssembly{}, packages[0].assemblies...)
			}
		}
	}
	a, err := b.e.a.configFiles.assembly(filepath.Join(filepath.Dir(p.FilePath), filepath.FromSlash(file)))
	switch {
	case err == nil:
		return []configAssembly{a}
	case errors.Is(err, clrname.ErrNotAssembly):
		return []configAssembly{}
	case errors.Is(err, fs.ErrNotExist) && listed != nil:
		if packages, err := b.e.a.configAssets(ctx, b.e.scope, listed); err == nil {
			for _, a := range packages[0].assemblies {
				if _, path, _ := strings.Cut(a.file, "/"); strings.EqualFold(path, inside) {
					return []configAssembly{a}
				}
			}
		}
	}
	return nil
}

// redirect gives the project's config file the binding redirects the project
// needs, as Visual Studio does after each edit of its packages
// (RuntimeHelpers.AddBindingRedirectsAsync), and returns a warning for each
// project whose redirects guget could not check. Where it could not read all
// assemblies, a redirect there is of an assembly the edit moves follows it.
func (e *configEdit) redirect(ctx context.Context, c *configContent, pending []edit.Change, assets []configAssets) (warnings []string, err error) {
	if !slices.ContainsFunc(assets, func(read configAssets) bool { return len(read.assemblies) > 0 }) {
		return nil, nil
	}
	settings, err := nugetconfig.Load(c.dir, nugetconfig.Environment{LookupEnv: os.LookupEnv})
	if err == nil && settings.SkipBindingRedirects {
		return nil, nil
	}
	needed, unchecked, err := e.needed(ctx, pending, assets[1:])
	if err != nil {
		return nil, err
	}
	var moved []configmerge.Assembly
	for _, read := range assets[1:] {
		for _, a := range read.assemblies {
			if a.Token != "" {
				moved = append(moved, a.Assembly)
			}
		}
	}
	name := "app.config"
	if c.web {
		name = "web.config"
	}
	state, err := c.file(name)
	if err != nil {
		return nil, err
	}
	if linked := projectedit.LinkedItem(c.project, name); state.now == nil && linked != "" && len(needed)+len(unchecked) > 0 {
		needed, unchecked = nil, append(unchecked, linked)
	}
	follow := moved
	if len(unchecked) == 0 {
		follow = nil
	}
	after, err := configmerge.Redirects(state.now, needed, follow)
	if err != nil {
		return nil, errors.New(state.path + ": " + err.Error())
	}
	if !bytes.Equal(after, state.now) {
		state.now, state.config, state.item = c.lines(state, after), true, true
	}
	if len(unchecked) > 0 && len(moved)+len(needed) > 0 {
		warnings = append(warnings, notChecked(c.name, unchecked))
	}
	if len(moved) > 0 {
		for _, p := range e.dependents() {
			lists := slices.ContainsFunc(p.PackagesConfig.Packages, func(entry msbuild.ConfigPackage) bool { return strings.EqualFold(entry.ID, assets[1].id) })
			if !lists || e.moved == nil || e.moved.To(p.FilePath, assets[1].id) == "" { // else it has an edit of its own
				warnings = append(warnings, notChecked(p.FileName, []string{"it references " + c.name}))
			}
		}
	}
	return warnings, nil
}

// notChecked is the warning for a project whose redirects may lack some.
func notChecked(project string, what []string) string {
	const shown = 3
	text := strings.Join(what[:min(shown, len(what))], ", ")
	if more := len(what) - shown; more > 0 {
		text += ", +" + strconv.Itoa(more)
	}
	return "binding redirects not checked in " + project + ": " + text
}

// dependents are the packages.config projects that reference the project,
// which Visual Studio gives redirects too.
func (e *configEdit) dependents() []*msbuild.ParsedProject {
	e.a.mu.Lock()
	workspace := e.a.workspace
	e.a.mu.Unlock()
	reached := []*msbuild.ParsedProject{e.now}
	for i := 0; i < len(reached); i++ {
		for _, p := range workspace {
			if slices.ContainsFunc(p.ProjectReferences, func(file string) bool { return sameFile(file, reached[i].FilePath) }) &&
				!slices.ContainsFunc(reached, func(o *msbuild.ParsedProject) bool { return sameFile(o.FilePath, p.FilePath) }) {
				reached = append(reached, p)
			}
		}
	}
	return slices.DeleteFunc(reached[1:], func(p *msbuild.ParsedProject) bool { return !p.UsesPackagesConfig() })
}
