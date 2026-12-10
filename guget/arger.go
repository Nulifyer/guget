package main

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
)

var registeredFlags = make(map[string]IFlag)
var aliasToFlag = make(map[string]IFlag)

type IFlag interface {
	GetName() string
	GetDescription() string
	GetRequired() bool
	GetAliases() []string
	GetPositional() bool
	GetFlagType() string
	GetValueName() string
	GetDefault() any
	GetExpectedValues() []any
	parse(value string) (IParsedFlag, error)
	defaultParsed() IParsedFlag
}

type IParsedFlag interface {
	GetValue() any
	GetFlag() IFlag
}

type Flag[T any] struct {
	Name        string
	Description string
	Required    bool
	Default     *T
	DefaultFunc func() T
	Aliases     []string
	// ValueName is the placeholder help shows for the flag's value, such as
	// DIR. A flag that takes a value and names none shows VALUE.
	ValueName      string
	Positional     bool
	ExpectedValues []T
	Parser         func(string) (T, error)
}

func (f Flag[T]) GetName() string        { return f.Name }
func (f Flag[T]) GetDescription() string { return f.Description }
func (f Flag[T]) GetRequired() bool      { return f.Required }
func (f Flag[T]) GetAliases() []string   { return f.Aliases }
func (f Flag[T]) GetPositional() bool    { return f.Positional }
func (f Flag[T]) GetFlagType() string    { return fmt.Sprintf("%T", *new(T)) }
func (f Flag[T]) GetValueName() string {
	if _, isSwitch := any(f).(Flag[bool]); isSwitch && f.Parser == nil {
		return ""
	}
	if f.ValueName == "" {
		return "VALUE"
	}
	return f.ValueName
}
func (f Flag[T]) GetDefault() any {
	if f.Default != nil {
		return *f.Default
	}
	if f.DefaultFunc != nil {
		return f.DefaultFunc()
	}
	return nil
}
func (f Flag[T]) GetExpectedValues() []any {
	out := make([]any, len(f.ExpectedValues))
	for i, v := range f.ExpectedValues {
		out[i] = v
	}
	return out
}

func (f Flag[T]) parse(value string) (IParsedFlag, error) {
	var v T
	if f.Parser == nil {
		if stringValue, ok := any(&v).(*string); ok {
			*stringValue = value
		} else {
			_, err := fmt.Sscan(value, &v)
			if err != nil {
				flagError(f, "could not parse value %s: %v", value, err)
			}
		}
	} else {
		var err error
		v, err = f.Parser(value)
		if err != nil {
			flagError(f, "could not parse value %s: %v", value, err)
		}
	}

	// validate expected values
	if len(f.ExpectedValues) > 0 {
		valid := false
		for _, ev := range f.ExpectedValues {
			if strings.EqualFold(fmt.Sprintf("%v", ev), fmt.Sprintf("%v", v)) {
				valid = true
				break
			}
		}
		if !valid {
			flagError(f, "invalid value %s", value)
		}
	}

	return ParsedFlag[T]{flag: &f, Value: v}, nil
}

func (f Flag[T]) defaultParsed() IParsedFlag {
	if f.Default != nil {
		return ParsedFlag[T]{flag: &f, Value: *f.Default}
	}
	if f.DefaultFunc != nil {
		return ParsedFlag[T]{flag: &f, Value: f.DefaultFunc()}
	}
	return nil
}

type ParsedFlag[T any] struct {
	flag  *Flag[T]
	Value T
}

func (pf ParsedFlag[T]) GetValue() any  { return pf.Value }
func (pf ParsedFlag[T]) GetFlag() IFlag { return pf.flag }
func (pf ParsedFlag[T]) As() T          { return pf.Value }

func RegisterFlag(f IFlag) {
	validateFlag(f)

	for _, alias := range f.GetAliases() {
		if _, exists := aliasToFlag[alias]; exists {
			flagError(f, "Alias %s is already registered for another flag", alias)
		} else if alias == "--help" || alias == "-h" {
			flagError(f, "Alias %s is reserved for help flag", alias)
		} else if !strings.HasPrefix(alias, "--") && !strings.HasPrefix(alias, "-") {
			flagError(f, "Alias %s must start with - or -- per convention", alias)
		}
		aliasToFlag[alias] = f
	}
	registeredFlags[f.GetName()] = f
	logging.Debug("Registered flag %s with aliases %v", f.GetName(), f.GetAliases())
}

func validateFlag(f IFlag) {
	if f.GetName() == "" {
		flagError(f, "Flag name cannot be empty")
	}
	if _, exists := registeredFlags[f.GetName()]; exists {
		flagError(f, "Flag name %s is already registered", f.GetName())
	}
	if f.GetRequired() && f.GetDefault() != nil {
		flagError(f, "Flag --%s cannot be required and have a default value", f.GetName())
	}
	if len(f.GetAliases()) == 0 {
		flagError(f, "Flag --%s must have at least one alias", f.GetName())
	}
}

func ParseFlags() (map[string]IParsedFlag, []string) {
	if len(registeredFlags) == 0 && len(os.Args) > 1 {
		return nil, nil
	}

	args := os.Args[1:]
	logging.Trace("Start Parse args: %v", args)

	var (
		parsedFlags      = make(map[string]IParsedFlag)
		positionalValues []string
		lastFlag         IFlag
		extraArgs        []string
	)

	for pos, arg := range args {
		if arg == "--" {
			extraArgs = append(extraArgs, args[pos+1:]...)
			break
		} else if arg == "--help" || arg == "-h" {
			PrintUsage()
			os.Exit(0)
		} else if strings.HasPrefix(arg, "--") || strings.HasPrefix(arg, "-") {
			if mapped, exists := aliasToFlag[arg]; exists {
				lastFlag = mapped

				// handle switch flags directly
				if _, ok := lastFlag.(Flag[bool]); ok {
					if lastFlag.(Flag[bool]).Parser == nil {
						parsedFlags[lastFlag.GetName()] = ParsedFlag[bool]{flag: func() *Flag[bool] { f := lastFlag.(Flag[bool]); return &f }(), Value: true}
						logging.Debug("Set switch flag %s = true", lastFlag.GetName())
						lastFlag = nil
					}
				}
			} else {
				usageError("Unknown flag: %s", arg)
			}
		} else if lastFlag != nil {
			logging.Trace("Parsing value %s for flag %s", arg, lastFlag.GetName())
			pf, err := lastFlag.parse(arg)
			if err != nil {
				flagError(lastFlag, "Failed to parse value. %s", err.Error())
			}
			parsedFlags[lastFlag.GetName()] = pf
			logging.Debug("Parsed flag %s = %v", lastFlag.GetName(), pf.GetValue())
			lastFlag = nil
		} else {
			positionalValues = append(positionalValues, arg)
		}
	}

	if lastFlag != nil {
		flagError(lastFlag, "Flag --%s expects a value but none was provided", lastFlag.GetName())
	}

	// handle positional args
	for _, value := range positionalValues {
		found := false
		for _, flag := range registeredFlags {
			if _, exists := parsedFlags[flag.GetName()]; !exists && flag.GetPositional() {
				logging.Trace("Parsing positional value %s for flag %s", value, flag.GetName())
				pf, err := flag.parse(value)
				if err != nil {
					flagError(flag, "Failed to parse value. %s", err.Error())
				}
				parsedFlags[flag.GetName()] = pf
				logging.Debug("Assigned positional %s = %v", flag.GetName(), pf.GetValue())
				found = true
				break
			}
		}
		if !found {
			usageError("Unexpected positional argument: %s", value)
		}
	}

	// apply defaults
	for _, flag := range registeredFlags {
		if _, exists := parsedFlags[flag.GetName()]; !exists {
			if def := flag.defaultParsed(); def != nil {
				parsedFlags[flag.GetName()] = def
				logging.Debug("Applying default for flag %s = %v", flag.GetName(), def.GetValue())
			}
		}
	}

	// check required
	for _, flag := range registeredFlags {
		if flag.GetRequired() {
			if _, exists := parsedFlags[flag.GetName()]; !exists {
				flagError(flag, "Required flag not set")
			}
		}
	}

	aliasToFlag = nil
	registeredFlags = nil

	return parsedFlags, extraArgs
}

// usageEpilogue adds sections after the option list, for example to name
// the CLI commands that share the executable.
var usageEpilogue func(*helpDoc)

// usageSettings are the settings help is drawn with: color and theme.
var usageSettings = Settings{Color: true, Theme: "auto"}

// tuiSynopsis is the usage line of the TUI.
const tuiSynopsis = "guget [options] [DIRECTORY]"

// PrintUsage prints the TUI's option help on stdout.
func PrintUsage() {
	writeHelp(os.Stdout, usageSettings, argsDisableColor(os.Args[1:]), tuiOptionsHelp)
}

// flagUsageRow is a flag's line of the option help: its aliases with the
// short ones first, its value placeholder, its description, and the values
// it accepts.
func flagUsageRow(f IFlag, shortWidth int) helpRow {
	var short, long []string
	for _, alias := range f.GetAliases() {
		if strings.HasPrefix(alias, "--") {
			long = append(long, alias)
		} else {
			short = append(short, alias)
		}
	}
	term := strings.Join(long, ", ")
	if shortWidth > 0 {
		prefix := strings.Join(short, ", ")
		if prefix != "" {
			prefix += ","
		}
		term = fmt.Sprintf("%-*s %s", shortWidth+1, prefix, term)
	}
	if value := f.GetValueName(); value != "" {
		term += " " + value
	}
	text := f.GetDescription()
	if expected := f.GetExpectedValues(); len(expected) > 0 {
		values := make([]string, len(expected))
		for i, v := range expected {
			values[i] = fmt.Sprintf("%v", v)
			if values[i] == "" {
				values[i] = "<empty>"
			}
		}
		if text != "" {
			text = strings.TrimSuffix(text, ".") + ". "
		}
		text += "One of: " + strings.Join(values, ", ") + "."
	}
	return helpRow{Term: term, Text: text}
}

// tuiOptionsHelp is `guget --help`: the registered flags sorted by name, so
// the output is stable, then the epilogue.
func tuiOptionsHelp(pen helpPen) string {
	d := &helpDoc{pen: pen}
	d.usage(tuiSynopsis)
	d.blank()
	d.paragraph("Start the interactive TUI in DIRECTORY or the current directory.", 0)

	names := make([]string, 0, len(registeredFlags))
	shortWidth := 0
	for name, f := range registeredFlags {
		names = append(names, name)
		for _, alias := range f.GetAliases() {
			if !strings.HasPrefix(alias, "--") {
				shortWidth = max(shortWidth, len(alias))
			}
		}
	}
	sort.Strings(names)
	rows := make([]helpRow, len(names))
	for i, name := range names {
		rows[i] = flagUsageRow(registeredFlags[name], shortWidth)
	}
	d.heading("Options")
	d.rows(rows, 2)
	if usageEpilogue != nil {
		usageEpilogue(d)
	}
	return d.b.String()
}

func wrapText(s string, maxWidth int) []string {
	if s == "" || maxWidth <= 0 {
		return []string{}
	}
	var out []string
	words := strings.Fields(s)
	var line strings.Builder
	for i, w := range words {
		extra := 0
		if line.Len() > 0 {
			extra = 1
		}
		if line.Len()+len(w)+extra > maxWidth {
			out = append(out, line.String())
			line.Reset()
		}
		if line.Len() > 0 {
			line.WriteByte(' ')
		}
		line.WriteString(w)
		if i == len(words)-1 {
			out = append(out, line.String())
		}
	}
	return out
}

func Optional[T any](v T) *T { return &v }

// usageHint follows a usage error on stderr: the usage line and where the
// full help is. The error stays the last thing above it.
func usageHint() {
	fmt.Fprintf(os.Stderr, "Usage: %s\nRun \"guget --help\" for the TUI options, or \"guget help\" for the commands.\n", tuiSynopsis)
}

func usageError(format string, args ...any) {
	logging.Error(format, args...)
	usageHint()
	os.Exit(1)
}

func flagError(f IFlag, format string, args ...any) {
	logging.Error("error with flag %s (%s): %s", f.GetName(), strings.Join(f.GetAliases(), ", "), fmt.Sprintf(format, args...))
	usageHint()
	os.Exit(1)
}

func GetFlag[T any](flags map[string]IParsedFlag, name string) T {
	pf, exists := flags[name]
	if !exists {
		logging.Fatal("Flag %s was not registered", name)
	}
	typed, ok := pf.(ParsedFlag[T])
	if !ok {
		logging.Fatal("Flag %s is not of expected type", name)
	}
	return typed.Value
}
