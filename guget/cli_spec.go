package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/updates"
)

// cliValueKind tells shell completion what a flag value or positional is.
type cliValueKind int

const (
	valueText   cliValueKind = iota // no completion
	valueFile                       // complete file names
	valueDir                        // complete directories
	valueChoice                     // complete Choices
)

// cliFlagSpec is the single description of one flag. Parsing, help, and every
// shell completion are generated from it, so an accepted flag is always
// documented.
type cliFlagSpec struct {
	Name        string
	Value       string // placeholder such as DIR; empty for a switch
	Description string
	Default     string // shown in help; also the parsed default for --timeout
	Repeatable  bool
	Kind        cliValueKind
	Choices     []string
	// Aliases are values accepted besides Choices. Errors and completion
	// leave them out.
	Aliases []string
	// List accepts several Choices in one value, separated by commas, as
	// well as repeated flags.
	List  bool
	Short string // deliberate alias such as "h" for --help
	// Group is the help section the flag is listed in; empty takes the
	// group flagGroups gives its name.
	Group string
}

func (f cliFlagSpec) takesValue() bool { return f.Value != "" }

type cliPositionalSpec struct {
	Name     string
	Optional bool
	Kind     cliValueKind
	Choices  []string
	// ChoicesFunc supplies choices known only after every verb registers.
	ChoicesFunc func() []string
	// After limits completion of Choices to when the previous positional is
	// one of these values, such as config keys after get, set, or unset. Such
	// positionals are validated by the verb rather than the parser.
	After []string
	// Unknown formats the error for a value outside Choices, given the value.
	Unknown string
}

func (p cliPositionalSpec) choices() []string {
	if p.ChoicesFunc != nil {
		return p.ChoicesFunc()
	}
	return p.Choices
}

// cliVerbSpec owns one command's contract: synopsis, positionals, flags,
// validation, and the row fields its templates may reference.
type cliVerbSpec struct {
	Name    string
	Order   int    // position in command listings
	Label   string // command listing label; defaults to the name and positionals
	Summary string
	// Group is the heading guget help lists the command under.
	Group string
	// Description opens the command's help: what it does, in a few lines.
	// Detail goes in Topics. An empty Description is the Summary.
	Description string
	Positionals []cliPositionalSpec
	Flags       []cliFlagSpec
	// Topics are the command's own help sections, after its options.
	Topics []helpTopic
	// Exits are the exit statuses the command's help explains.
	Exits []helpRow
	// Validate checks flag combinations before any workspace or network work.
	// Its errors are usage errors.
	Validate func(*cliInvocation) error
	// Row returns a zero row as the command renders it for this invocation;
	// its JSON keys are the fields --format templates may reference.
	Row func(*cliInvocation) any
	Run func(*cliRuntime, context.Context, *cliInvocation) ExitCode
}

func (s *cliVerbSpec) flag(name string) (cliFlagSpec, bool) {
	for _, flag := range s.Flags {
		if flag.Name == name || flag.Short != "" && flag.Short == name {
			return flag, true
		}
	}
	return cliFlagSpec{}, false
}

func (s *cliVerbSpec) hasFlag(name string) bool {
	_, ok := s.flag(name)
	return ok
}

var cliVerbRegistry = map[string]*cliVerbSpec{}

// registerCLIVerb adds a command. Built-in verbs register in cli.go; a new verb
// can register from its own file with an init function.
func registerCLIVerb(spec cliVerbSpec) {
	name := strings.ToLower(spec.Name)
	if _, exists := cliVerbRegistry[name]; exists {
		panic("duplicate CLI verb " + name)
	}
	seen := make(map[string]bool)
	for _, flag := range spec.Flags {
		if seen[flag.Name] || flag.Short != "" && seen[flag.Short] {
			panic("duplicate flag --" + flag.Name + " for CLI verb " + name)
		}
		seen[flag.Name] = true
		if flag.Short != "" {
			seen[flag.Short] = true
		}
	}
	copy := spec
	cliVerbRegistry[name] = &copy
}

func lookupCLIVerb(name string) *cliVerbSpec {
	return cliVerbRegistry[strings.ToLower(name)]
}

// isCLIVerb reports a verb or one of its aliases (cli_vocabulary.go).
func isCLIVerb(arg string) bool {
	return lookupCLIVerb(arg) != nil || lookupCLIAlias(arg) != nil
}

func cliVerbsInOrder() []*cliVerbSpec {
	specs := make([]*cliVerbSpec, 0, len(cliVerbRegistry))
	for _, spec := range cliVerbRegistry {
		specs = append(specs, spec)
	}
	sort.Slice(specs, func(i, j int) bool {
		if specs[i].Order != specs[j].Order {
			return specs[i].Order < specs[j].Order
		}
		return specs[i].Name < specs[j].Name
	})
	return specs
}

func cliVerbNames() []string {
	var names []string
	for _, spec := range cliVerbsInOrder() {
		names = append(names, spec.Name)
	}
	return names
}

// Shared flag definitions keep wording identical across verbs.
var (
	flagProject = cliFlagSpec{Name: "project", Value: "DIR", Kind: valueDir,
		Description: "workspace directory to discover projects in", Default: "current directory"}
	flagIncludeIgnored = cliFlagSpec{Name: includeIgnoredFlag,
		Description: "also search directories excluded by .gitignore (bin, obj, and other build output stay excluded)"}
	flagFormat = cliFlagSpec{Name: "format", Value: "FORMAT", Kind: valueChoice, Choices: []string{"table", "tsv", "json", "jsonl"},
		Description: "output format: " + cliFormatHelp,
		Default:     "table on a terminal, tsv otherwise"}
	flagOutput = cliFlagSpec{Name: "output", Value: "FILE", Kind: valueFile,
		Description: "write the result to FILE instead of stdout (- means stdout); never a workspace input"}
	flagNoHeaders = cliFlagSpec{Name: "no-headers",
		Description: "omit the header row of table, tsv, and table template output"}
	flagNoColor = cliFlagSpec{Name: "no-color",
		Description: "no color in help or in the output of the tools a restore runs; other CLI output is never colored"}
	flagHelp         = cliFlagSpec{Name: "help", Short: "h", Description: "show this help"}
	flagUpdateTarget = cliFlagSpec{Name: "update-target", Value: "TARGET", Kind: valueChoice, Choices: updates.PolicyNames(), Aliases: updates.PolicyAliases(), Group: groupFilter,
		Description: "update-target policy. " + updates.PolicyDefinitions(), Default: "the update-target setting"}
)

// flagInteractiveSignIn lets NuGet credential providers prompt on the
// commands that read package metadata.
var flagInteractiveSignIn = cliFlagSpec{Name: "interactive",
	Description: "let NuGet credential providers ask you to sign in (a device code for Azure Artifacts); prompts go to stderr, and only an explicit --timeout limits the wait"}

// interactiveMutationFlag is --interactive of add, update, and remove. add
// and update read package metadata, so providers may prompt for them too.
func interactiveMutationFlag(verb string) cliFlagSpec {
	if verb == "remove" {
		return cliFlagSpec{Name: "interactive", Description: "let dotnet restore prompt for package-source authentication; requires --restore"}
	}
	return cliFlagSpec{Name: "interactive", Description: "let NuGet credential providers ask you to sign in while reading package metadata, and dotnet restore prompt with --restore; prompts go to stderr"}
}

func timeoutFlag(defaultValue string) cliFlagSpec {
	flag := cliFlagSpec{Name: "timeout", Value: "DURATION",
		Description: "stop after DURATION such as 30s or 2m and exit 124"}
	if defaultValue != "" {
		flag.Default = defaultValue
	} else {
		flag.Default = "none"
	}
	return flag
}

func workspaceFlags() []cliFlagSpec { return []cliFlagSpec{flagProject, flagIncludeIgnored} }

func outputFlags() []cliFlagSpec { return []cliFlagSpec{flagFormat, flagOutput, flagNoHeaders} }

func tailFlags() []cliFlagSpec { return []cliFlagSpec{flagNoColor, flagHelp} }

func joinFlags(groups ...[]cliFlagSpec) []cliFlagSpec {
	var flags []cliFlagSpec
	for _, group := range groups {
		flags = append(flags, group...)
	}
	return flags
}

type cliArgs struct {
	positionals []string
	values      map[string][]string
	bools       map[string]bool
}

func (a cliArgs) value(name, fallback string) string {
	values := a.values[name]
	if len(values) == 0 {
		return fallback
	}
	return values[len(values)-1]
}

// wantsHelp reports a --help or -h before any "--" terminator. Help wins over
// every other argument so it behaves the same for every verb.
func wantsHelp(argv []string) bool {
	for _, arg := range argv {
		if arg == "--" {
			return false
		}
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

// parseVerbArgs parses long flags (--name VALUE or --name=VALUE) anywhere among
// the positionals. A repeated single-value flag keeps its last value.
func parseVerbArgs(spec *cliVerbSpec, argv []string) (cliArgs, error) {
	parsed := cliArgs{values: make(map[string][]string), bools: make(map[string]bool)}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if arg == "--" {
			parsed.positionals = append(parsed.positionals, argv[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			parsed.positionals = append(parsed.positionals, arg)
			continue
		}
		var name, inline string
		var hasInline bool
		if strings.HasPrefix(arg, "--") {
			name, inline, hasInline = strings.Cut(arg[2:], "=")
		} else {
			name = arg[1:]
			flag, ok := spec.flag(name)
			if !ok || flag.Short != name {
				return cliArgs{}, fmt.Errorf("unknown flag %q for guget %s; use long flags such as --project", arg, spec.Name)
			}
		}
		flag, ok := spec.flag(name)
		if !ok || strings.HasPrefix(arg, "--") && flag.Name != name {
			return cliArgs{}, fmt.Errorf("unknown flag --%s for guget %s", name, spec.Name)
		}
		if !flag.takesValue() {
			if hasInline {
				return cliArgs{}, fmt.Errorf("flag --%s does not take a value", flag.Name)
			}
			parsed.bools[flag.Name] = true
			continue
		}
		value := inline
		if !hasInline {
			i++
			if i >= len(argv) {
				return cliArgs{}, fmt.Errorf("flag --%s requires a value", flag.Name)
			}
			value = argv[i]
		}
		values := []string{value}
		if flag.List {
			values = strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' })
			if len(values) == 0 {
				return cliArgs{}, fmt.Errorf("flag --%s requires a value", flag.Name)
			}
		}
		for _, value := range values {
			if flag.Kind == valueChoice && flag.Name != "format" && !containsFold(flag.Choices, value) && !containsFold(flag.Aliases, value) {
				return cliArgs{}, fmt.Errorf("invalid --%s %q (expected %s)", flag.Name, value, strings.Join(flag.Choices, ", "))
			}
			if flag.List {
				value = strings.ToLower(value)
			}
			parsed.values[flag.Name] = append(parsed.values[flag.Name], value)
		}
	}
	minArgs, maxArgs := 0, len(spec.Positionals)
	for _, positional := range spec.Positionals {
		if !positional.Optional {
			minArgs++
		}
	}
	if len(parsed.positionals) < minArgs || len(parsed.positionals) > maxArgs {
		if maxArgs == 0 {
			return cliArgs{}, fmt.Errorf("guget %s does not accept arguments; got %q", spec.Name, strings.Join(parsed.positionals, " "))
		}
		return cliArgs{}, fmt.Errorf("wrong number of arguments\nUsage: %s", verbSynopsis(spec))
	}
	for i, value := range parsed.positionals {
		if positional := spec.Positionals[i]; positional.Kind == valueChoice && len(positional.After) == 0 && !containsFold(positional.choices(), value) {
			if positional.Unknown != "" {
				return cliArgs{}, fmt.Errorf(positional.Unknown, value)
			}
			return cliArgs{}, fmt.Errorf("invalid %s %q (expected %s)", positional.Name, value, strings.Join(positional.choices(), ", "))
		}
	}
	return parsed, nil
}

// cliInvocation is one parsed command. It records whether a result was
// written so failures can still produce one JSON document.
type cliInvocation struct {
	spec       *cliVerbSpec
	args       cliArgs
	format     cliFormat
	noHeaders  bool
	outputPath string
	timeout    time.Duration
	// impliedAll is set when neither --file nor --all was given and the
	// command takes the scope of --all (defaultScope).
	impliedAll bool

	runtime  *cliRuntime
	document cliDocument
	// settingWarnings report ignored setting values; result documents
	// start their warnings with them.
	settingWarnings []string
	failure         string
	written         bool // a result was written or a write was attempted
	blocked         bool // the --output destination was refused
}

// prepareInvocation validates everything that needs no workspace: flags,
// positionals, --format (including template fields), --timeout, and the verb's
// flag combinations.
func (r *cliRuntime) prepareInvocation(spec *cliVerbSpec, argv []string) (*cliInvocation, error) {
	args, err := parseVerbArgs(spec, argv)
	if err != nil {
		return nil, err
	}
	inv := &cliInvocation{spec: spec, args: args, runtime: r, noHeaders: args.bools["no-headers"], outputPath: args.value("output", "")}
	if spec.hasFlag("format") {
		if raw := args.value("format", ""); raw != "" {
			inv.format, err = parseCLIFormat(raw)
			if err != nil {
				return nil, err
			}
		} else {
			inv.format = defaultCLIFormat(r.stdout, inv.outputPath)
		}
	}
	if flag, ok := spec.flag("timeout"); ok {
		raw := args.value("timeout", "")
		if raw == "" && flag.Default != "none" {
			raw = flag.Default
		}
		if raw != "" {
			duration, err := time.ParseDuration(raw)
			if err != nil || duration <= 0 {
				return nil, fmt.Errorf("invalid --timeout %q (expected a positive duration such as 30s)", raw)
			}
			inv.timeout = duration
		}
	}
	if spec.Validate != nil {
		if err := spec.Validate(inv); err != nil {
			return nil, err
		}
	}
	if inv.format.isTemplate() && spec.Row != nil {
		row := spec.Row(inv)
		if err := inv.format.validateTemplateFields(cliTemplateKeys(row)); err != nil {
			return nil, err
		}
		if err := inv.format.validateTemplateSample(row); err != nil {
			return nil, err
		}
		inv.format.listKeys = templateListKeys(row)
	}
	return inv, nil
}

// cliGlobalValueFlags lists long flags that take a separate value when they
// appear before a verb, so the value is not mistaken for the verb.
func cliGlobalValueFlags() map[string]bool {
	flags := map[string]bool{
		Flag_Verbosity: true, "verbose": true, Flag_LogFile: true, Flag_Theme: true, Flag_SortBy: true, Flag_Select: true,
	}
	for _, spec := range cliVerbRegistry {
		for _, flag := range spec.Flags {
			if flag.takesValue() {
				flags[flag.Name] = true
			}
		}
	}
	// Before a verb, --version is the TUI's switch, not add/update's value flag.
	delete(flags, Flag_Version)
	return flags
}

// routeCLIArgs moves long flags that precede a verb to after it, so
// `guget --project . list` runs the list verb. It reports false when the
// arguments start the TUI instead, such as `guget`, `guget DIR`, or flags
// without a verb.
func routeCLIArgs(args []string) ([]string, bool) {
	valueFlags := cliGlobalValueFlags()
	i := 0
	for i < len(args) {
		arg := args[i]
		if arg == "--" || !strings.HasPrefix(arg, "--") {
			break
		}
		name, _, inline := strings.Cut(arg[2:], "=")
		i++
		if !inline && valueFlags[name] && i < len(args) {
			i++
		}
	}
	if i >= len(args) || !isCLIVerb(args[i]) {
		return nil, false
	}
	routed := make([]string, 0, len(args))
	routed = append(routed, args[i])
	routed = append(routed, args[:i]...)
	routed = append(routed, args[i+1:]...)
	return routed, true
}
