package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/nulifyer/guget/internal/updates"
	"github.com/nulifyer/guget/internal/userconfig"
)

// Setting names in the user settings file.
const (
	settingTheme        = "theme"
	settingSort         = "sort"
	settingMouse        = "mouse"
	settingUpdateCheck  = "update-check"
	settingVerbosity    = "verbosity"
	settingColor        = "color"
	settingUpdateTarget = "update-target"
	settingEcosystems   = "ecosystems"
	settingToolTimeout  = "tool-timeout"
)

var verbosityLevels = []string{"none", "error", "err", "warn", "warning", "info", "debug", "dbg", "trace", "trc"}

// oneOf returns a validator that accepts allowed values in any case and
// normalizes them to lower case.
func oneOf(allowed []string) func(string) (string, error) {
	return func(value string) (string, error) {
		lower := strings.ToLower(strings.TrimSpace(value))
		for _, candidate := range allowed {
			if lower == candidate {
				return lower, nil
			}
		}
		return "", fmt.Errorf("expected one of %s", strings.Join(allowed, ", "))
	}
}

// validUpdateTarget accepts an update-target policy name or alias and
// returns the canonical name.
func validUpdateTarget(value string) (string, error) {
	if policy, ok := parseUpdateTarget(value); ok {
		return string(policy), nil
	}
	return "", fmt.Errorf("expected one of %s", strings.Join(updates.PolicyNames(), ", "))
}

// settingKeys defines every user setting. Flags override these values; see
// registerCLIFlags.
func settingKeys() []userconfig.Key {
	return []userconfig.Key{
		{
			Name: settingTheme, Default: "auto", Validate: oneOf(validThemeNames),
			Description: "TUI color theme (--theme)",
		},
		{
			Name: settingSort, Default: "status:asc", Validate: parseSortBy,
			Description: "initial TUI package sort: status, name, source, requested, or available, with optional :asc or :desc (--sort-by)",
		},
		{
			Name: settingMouse, Kind: userconfig.Bool, Default: "true",
			Description: "mouse navigation in the TUI (false is --no-mouse)",
		},
		{
			Name: settingUpdateCheck, Kind: userconfig.Bool, Default: "true",
			Description: "automatic TUI checks for new Guget releases (false is --no-update-check)",
			Aliases: []userconfig.EnvAlias{{Name: "GUGET_NO_UPDATE_CHECK", Map: func(value string) (string, bool) {
				return "false", value == "1"
			}}},
		},
		{
			Name: settingVerbosity, Default: "warn", Validate: oneOf(verbosityLevels),
			Description: "TUI log level: none, error, warn, info, debug, or trace (--verbose)",
			Aliases:     []userconfig.EnvAlias{{Name: "LOG_LEVEL", Map: func(value string) (string, bool) { return value, true }}},
		},
		{
			Name: settingColor, Kind: userconfig.Bool, Default: "true",
			Description: "color in the TUI, help, and the tools a restore runs (false is --no-color)",
			// https://no-color.org: any non-empty value disables color.
			Aliases: []userconfig.EnvAlias{{Name: "NO_COLOR", Map: func(string) (string, bool) { return "false", true }}},
		},
		{
			Name: settingUpdateTarget, Default: "compatible-stable", Validate: validUpdateTarget,
			Description: "versions package updates aim for: " + strings.Join(updates.PolicyNames(), ", ") + "; aliases: " + strings.Join(updates.PolicyAliases(), ", "),
		},
		{
			Name: settingEcosystems, Default: allEcosystems, Validate: parseEcosystems,
			Description: "package ecosystems guget reads: all, or a list such as nuget or nuget,npm",
		},
		{
			Name: settingToolTimeout, Default: "10m", Validate: validToolTimeout,
			Description: "time limit of each restore or lockfile update command guget runs, such as 10m or 1h; 0 means no limit",
		},
	}
}

// Settings are the effective user settings before command-line flags apply.
type Settings struct {
	Theme        string
	Sort         string
	Mouse        bool
	UpdateCheck  bool
	Verbosity    string
	Color        bool
	UpdateTarget string
	Ecosystems   string
	// ToolTimeout limits each external tool run; negative means no limit.
	ToolTimeout time.Duration

	Values userconfig.Values
}

// loadSettings reads settings from env and the settings file it locates.
func loadSettings(env userconfig.Environment) Settings {
	values := userconfig.Load(settingKeys(), env)
	get := func(name string) string {
		setting, _ := values.Get(name)
		return setting.Value
	}
	return Settings{
		Theme:        get(settingTheme),
		Sort:         get(settingSort),
		Mouse:        get(settingMouse) == "true",
		UpdateCheck:  get(settingUpdateCheck) == "true",
		Verbosity:    get(settingVerbosity),
		Color:        get(settingColor) == "true",
		UpdateTarget: get(settingUpdateTarget),
		Ecosystems:   get(settingEcosystems),
		ToolTimeout:  parseToolTimeout(get(settingToolTimeout)),
		Values:       values,
	}
}

// effectiveSettings returns the settings of the current process environment
// and the user's settings file. It reads the file on every call.
func effectiveSettings() Settings {
	return loadSettings(userconfig.Environment{})
}

// validToolTimeout accepts a Go duration such as 90s, 10m or 1h30m, or 0 for
// no limit.
func validToolTimeout(value string) (string, error) {
	value = strings.TrimSpace(value)
	d, err := time.ParseDuration(value)
	if value == "0" || err == nil && d >= time.Second {
		return value, nil
	}
	return "", fmt.Errorf("expected a duration of at least 1s such as 10m or 1h, or 0 for no limit")
}

// parseToolTimeout is the run time limit of a valid tool-timeout value: a
// negative duration for 0, which means no limit.
func parseToolTimeout(value string) time.Duration {
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return -1
	}
	return d
}
