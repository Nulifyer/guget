package pypi

import (
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/toml"
)

// compileRun is the run of pip-compile or uv pip compile that a compiled
// file's header records: where it ran, the one input it read, and its
// arguments as written.
type compileRun struct {
	tool     []string // "pip-compile", or "uv pip compile"
	dir      string   // the directory it ran in
	lockfile string
	// input is the absolute path of its input. arg is the input as the
	// header writes it, or "" when pip-compile took its default.
	input, arg string
	// output is the output as the header writes it, or "" for the default.
	output string
	// args are the header's arguments after the tool, values joined to
	// their options ("--resolver=backtracking").
	args []compileArg
	// unknown is set when a pip-compile header has a long option guget
	// does not know. pip-compile writes every option in its header as
	// --name or --name=value, so the input and output still read.
	unknown bool
}

type compileArg struct {
	name, value string
	hasValue    bool
	input       bool // the input, as written in name
	output      bool // -o or --output-file
}

// pipDefaultInputs are the files pip-compile reads when given no input,
// in its order.
var pipDefaultInputs = []string{"requirements.in", "setup.py", "pyproject.toml", "setup.cfg"}

// metadataInput reports whether pip-compile reads the file through its
// project metadata: setup.py, setup.cfg, pyproject.toml.
func metadataInput(name string) bool {
	switch filepath.Base(name) {
	case "setup.py", "setup.cfg", "pyproject.toml":
		return true
	}
	return false
}

// readCompileRun reads the run that wrote lockfile from its header. ok is
// false when the header names several inputs, an output other than
// lockfile, or an option guget does not read.
func readCompileRun(header []string, lockfile string) (compileRun, bool) {
	run := compileRun{lockfile: lockfile}
	var flags map[string]compileFlag
	switch {
	case len(header) > 0 && header[0] == "pip-compile":
		run.tool, flags = []string{"pip-compile"}, pipCompileFlags
	case len(header) > 2 && header[0] == "uv" && header[1] == "pip" && header[2] == "compile":
		run.tool, flags = []string{"uv", "pip", "compile"}, uvCompileFlags
	default:
		return run, false
	}
	pip := len(run.tool) == 1
	args := header[len(run.tool):]
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			if run.arg != "" {
				return run, false
			}
			run.arg = arg
			run.args = append(run.args, compileArg{name: arg, input: true})
			continue
		}
		name, value, hasValue := strings.Cut(arg, "=")
		output := name == "-o" || name == "--output-file"
		f, known := flags[name]
		if !known && !output {
			if !pip || !strings.HasPrefix(name, "--") {
				return run, false
			}
			run.unknown = true
			run.args = append(run.args, compileArg{name: name, value: value, hasValue: hasValue})
			continue
		}
		if output || f.value != nil {
			if !hasValue {
				if i+1 >= len(args) {
					return run, false
				}
				i++
				value = args[i]
			}
			if !output && !f.value(value) {
				return run, false
			}
		} else if hasValue {
			return run, false
		}
		if output {
			if run.output != "" {
				return run, false
			}
			run.output = value
		}
		run.args = append(run.args, compileArg{name: name, value: value, hasValue: output || f.value != nil, output: output})
	}
	if run.arg == "" && !pip {
		return run, false
	}
	// The output, relative to the directory the run was in.
	out := run.output
	if out == "" {
		switch {
		case !pip:
			out = filepath.Base(lockfile) // uv wrote to stdout
		case run.arg == "", metadataInput(run.arg):
			out = path.Join(path.Dir(filepath.ToSlash(run.arg)), "requirements.txt")
		default:
			stem := run.arg
			if i := strings.LastIndex(stem, "."); i >= 0 {
				stem = stem[:i]
			}
			out = stem + ".txt"
		}
	}
	switch {
	case filepath.IsAbs(out):
		if filepath.Clean(out) != filepath.Clean(lockfile) {
			return run, false
		}
		run.dir = filepath.Dir(lockfile)
	default:
		rel := filepath.Clean(filepath.FromSlash(out))
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return run, false
		}
		clean := filepath.Clean(lockfile)
		if !strings.HasSuffix(clean, string(filepath.Separator)+rel) {
			return run, false
		}
		run.dir = strings.TrimSuffix(clean, string(filepath.Separator)+rel)
		if run.dir == "" {
			run.dir = string(filepath.Separator)
		}
	}
	switch {
	case run.arg == "":
		for _, name := range pipDefaultInputs {
			if fileExists(filepath.Join(run.dir, name)) {
				run.input = filepath.Join(run.dir, name)
				break
			}
		}
		if run.input == "" {
			return run, false
		}
	case filepath.IsAbs(run.arg):
		run.input = filepath.Clean(run.arg)
	default:
		run.input = filepath.Join(run.dir, filepath.FromSlash(run.arg))
	}
	return run, true
}

// compiledRun reads the header of the compiled file at lockfile.
func compiledRun(lockfile string) (compileRun, bool) {
	data, err := os.ReadFile(lockfile)
	if err != nil {
		return compileRun{}, false
	}
	return readCompileRun(parseRequirements(data, func(string) string { return "" }).compile, lockfile)
}

// command is the run again as the header records it, in its directory:
// its arguments as written, without the upgrade options, and with -o for
// a uv run that wrote to its standard output.
func (run compileRun) command() []string {
	flags := pipCompileFlags
	if len(run.tool) > 1 {
		flags = uvCompileFlags
	}
	argv := append([]string(nil), run.tool...)
	for _, a := range run.args {
		switch {
		case a.input:
			argv = append(argv, a.name)
		case !a.output && flags[a.name].drop:
		case a.hasValue && !strings.HasPrefix(a.name, "--"):
			argv = append(argv, a.name, a.value) // -o x; -o=x would be "=x"
		case a.hasValue:
			argv = append(argv, a.name+"="+a.value)
		default:
			argv = append(argv, a.name)
		}
	}
	if run.output == "" && len(run.tool) > 1 {
		argv = append(argv, "-o", filepath.Base(run.lockfile))
	}
	return argv
}

// compiledOutput is a pip-compile (or uv pip compile) output whose input
// is a project's pyproject.toml, or the setup.py or setup.cfg beside it.
type compiledOutput struct {
	path      string
	pyproject string
	run       compileRun
	pins      lock
	// extras is set when the run selects extras (--extra, --all-extras).
	extras bool
	// index and extraIndexes are the --index-url and --extra-index-url
	// lines pip-compile wrote in it.
	index        string
	extraIndexes []string
}

func (o compiledOutput) pip() bool { return len(o.run.tool) == 1 }

// compiledOutputs finds the compiled outputs of the pyproject.toml files
// at paths, by pyproject.toml: among reqPaths, and the requirements files
// beside each pyproject.toml. A .txt file beside a .in file is that file's
// output (Load).
func compiledOutputs(paths, reqPaths []string, readPyproject func(string) *pyproject) map[string][]compiledOutput {
	projects := map[string]bool{}
	var candidates []string
	for _, path := range paths {
		projects[path] = true
		entries, _ := os.ReadDir(filepath.Dir(path))
		for _, e := range entries {
			if !e.IsDir() && filepath.Ext(e.Name()) == ".txt" && isRequirementsName(e.Name()) {
				candidates = append(candidates, filepath.Join(filepath.Dir(path), e.Name()))
			}
		}
	}
	for _, path := range reqPaths {
		if filepath.Ext(path) == ".txt" {
			candidates = append(candidates, path)
		}
	}
	out := map[string][]compiledOutput{}
	for _, path := range uniquePaths(candidates) {
		if fileExists(strings.TrimSuffix(path, ".txt") + ".in") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		f := parseRequirements(data, func(string) string { return "" })
		run, ok := readCompileRun(f.compile, path)
		if !ok || !metadataInput(run.input) {
			continue
		}
		pp := filepath.Join(filepath.Dir(run.input), "pyproject.toml")
		if !projects[pp] {
			continue
		}
		p := readPyproject(pp)
		if p == nil || filepath.Base(run.input) != "pyproject.toml" && !p.hasProject {
			continue
		}
		o := compiledOutput{path: path, pyproject: pp, run: run, pins: lock{}, index: f.index, extraIndexes: f.extras}
		for _, a := range run.args {
			o.extras = o.extras || a.name == "--extra" || a.name == "--all-extras"
		}
		for _, d := range f.decls {
			if d.pinned != "" {
				key := normalize(d.name)
				o.pins[key] = append(o.pins[key], lockEntry{version: d.pinned})
			}
		}
		out[pp] = append(out[pp], o)
	}
	return out
}

// primaryOutput is the output that is the project's lockfile: its only
// pip-compile output, or the only one that selects no extras.
func primaryOutput(outs []compiledOutput) string {
	var pip, plain []string
	for _, o := range outs {
		if o.pip() {
			pip = append(pip, o.path)
			if !o.extras {
				plain = append(plain, o.path)
			}
		}
	}
	switch {
	case len(pip) == 1:
		return pip[0]
	case len(plain) == 1:
		return plain[0]
	}
	return ""
}

// pyprojectCompileInputs are the requirements pip-compile reads from run's
// project metadata before and after the edit, and how its annotations
// name the input ("demo (pyproject.toml)"). pip-compile reads
// pyproject.toml itself when its [project] table has a name and static
// dependencies; otherwise it asks the build backend, which guget does not
// run. unchanged is set when the edit leaves the metadata as it was: the
// file then stays as it is.
func pyprojectCompileInputs(run compileRun, read, readOld func(string) ([]byte, error)) (label string, before, after *pipInput, unchanged bool, why string, err error) {
	pp := filepath.Join(filepath.Dir(run.input), "pyproject.toml")
	oldData, err := readOld(pp)
	if err != nil {
		return "", nil, nil, false, "", err
	}
	newData, err := read(pp)
	if err != nil {
		return "", nil, nil, false, "", err
	}
	// pip-compile and the build backend read the project's metadata: an
	// edit that changes none of it leaves the file as it is.
	if same, err := sameMetadata(pp, oldData, newData, read, readOld); err != nil || same {
		return "", nil, nil, same, "", err
	}
	var extras []string
	all := false
	for _, a := range run.args {
		switch a.name {
		case "--extra":
			extras = append(extras, strings.Split(a.value, ",")...)
		case "--all-extras":
			all = true
		}
	}
	switch {
	case filepath.Base(run.input) != "pyproject.toml":
		return "", nil, nil, false, "pip-compile reads " + filepath.Base(run.input) + " through its build backend", nil
	case strings.Contains(filepath.ToSlash(run.arg), ".."):
		return "", nil, nil, false, "requirements.txt was compiled with options guget does not write", nil
	}
	label, before, bwhy := pyprojectStatic(oldData, extras, all)
	_, after, awhy := pyprojectStatic(newData, extras, all)
	arg := run.arg
	if arg == "" {
		arg = "pyproject.toml"
	}
	label += " (" + path.Clean(filepath.ToSlash(arg)) + ")"
	for _, why := range []string{bwhy, awhy} {
		switch why {
		case "":
		case "backend":
			return "", nil, nil, false, "pip-compile reads pyproject.toml through its build backend", nil
		case "dynamic":
			return "", nil, nil, false, "pyproject.toml has dynamic dependencies", nil
		default:
			return "", nil, nil, false, why, nil
		}
	}
	return label, before, after, false, "", nil
}

// pyprojectStatic is what pip-compile reads from pyproject.toml without
// its build backend (piptools build.py,
// maybe_statically_parse_project_metadata): the [project] dependencies,
// and those of the extras selected. why is "backend" or "dynamic" when
// pip-compile asks the backend instead, or why guget does not compile
// the requirements.
func pyprojectStatic(data []byte, extras []string, all bool) (name string, in *pipInput, why string) {
	var doc map[string]any
	if err := toml.Decode(data, &doc); err != nil {
		return "", nil, "backend"
	}
	project, ok := doc["project"].(map[string]any)
	if !ok {
		return "", nil, "backend"
	}
	if name, ok = project["name"].(string); !ok {
		return "", nil, "backend"
	}
	for _, d := range stringsOf(project["dynamic"]) {
		if d == "dependencies" || d == "optional-dependencies" {
			return "", nil, "dynamic"
		}
	}
	selected := map[string]bool{}
	for _, e := range extras {
		selected[normalize(e)] = true
	}
	in = &pipInput{reqs: map[string]string{}, names: map[string]string{}}
	add := func(list any) string {
		items, ok := list.([]any)
		if list != nil && !ok {
			return "pyproject.toml has requirements guget does not compile"
		}
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return "pyproject.toml has requirements guget does not compile"
			}
			r, err := parseRequirement(s)
			if err != nil || r.url != "" || len(r.extras) > 0 || strings.TrimSpace(r.marker) != "" || normalize(r.name) == normalize(name) {
				return "pyproject.toml has requirements guget does not compile"
			}
			// pip-compile combines the requirements on one package, from
			// the dependencies and the extras selected, into one.
			key := normalize(r.name)
			if old, dup := in.reqs[key]; dup {
				in.reqs[key] = strings.Join(append(nonEmpty(old), nonEmpty(r.spec)...), ",")
				continue
			}
			in.reqs[key], in.names[key] = r.spec, r.name
		}
		return ""
	}
	if why := add(project["dependencies"]); why != "" {
		return "", nil, why
	}
	optional, _ := project["optional-dependencies"].(map[string]any)
	if project["optional-dependencies"] != nil && optional == nil {
		return "", nil, "pyproject.toml has requirements guget does not compile"
	}
	keys := make([]string, 0, len(optional))
	for k := range optional {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if all || selected[normalize(k)] {
			if why := add(optional[k]); why != "" {
				return "", nil, why
			}
		}
	}
	return name, in, ""
}

// sameMetadata reports whether an edit of the pyproject.toml at pp leaves
// what a build backend reads as it was: its [project] and [build-system]
// tables, and the files [tool.setuptools.dynamic] names.
func sameMetadata(pp string, oldData, newData []byte, read, readOld func(string) ([]byte, error)) (bool, error) {
	var before, after map[string]any
	if toml.Decode(oldData, &before) != nil || toml.Decode(newData, &after) != nil {
		return false, nil
	}
	for _, table := range []string{"project", "build-system"} {
		if !reflect.DeepEqual(before[table], after[table]) {
			return false, nil
		}
	}
	p, err := parsePyproject(pp, newData)
	if err != nil {
		return false, nil
	}
	files := append([]string(nil), p.dynamicDeps...)
	for _, more := range p.dynamicOptional {
		files = append(files, more...)
	}
	for _, rel := range files {
		file := filepath.Join(filepath.Dir(pp), filepath.FromSlash(rel))
		disk, err := readOld(file)
		if err != nil {
			return false, nil
		}
		now, err := read(file)
		if err != nil || string(now) != string(disk) {
			return false, err
		}
	}
	return true, nil
}
