package main

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/userconfig"
)

// The ecosystems setting chooses which package ecosystems guget reads:
// "all", or a list such as "nuget" for a NuGet-only guget.

const allEcosystems = "all"

// parseEcosystems normalizes an ecosystems value: "all", or the listed ids
// in section order without repeats. Commas or spaces separate the ids.
func parseEcosystems(value string) (string, error) {
	fields := strings.FieldsFunc(strings.ToLower(value), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	if len(fields) == 0 {
		return "", fmt.Errorf("list at least one of %s, or all", strings.Join(ecosystemChoices, ", "))
	}
	chosen := map[string]bool{}
	for _, field := range fields {
		if field == allEcosystems {
			return allEcosystems, nil
		}
		if !slices.Contains(ecosystemChoices, field) {
			return "", fmt.Errorf("unknown ecosystem %q; expected %s, or all", field, strings.Join(ecosystemChoices, ", "))
		}
		chosen[field] = true
	}
	if len(chosen) == len(ecosystemChoices) {
		return allEcosystems, nil
	}
	var ordered []string
	for _, id := range ecosystemChoices {
		if chosen[id] {
			ordered = append(ordered, id)
		}
	}
	return strings.Join(ordered, ","), nil
}

// enabledEcosystems holds the ecosystems the setting turns on; nil means
// all of them.
var enabledEcosystems atomic.Pointer[map[ecosystem.ID]bool]

// setEnabledEcosystems applies a parsed ecosystems value for this process.
func setEnabledEcosystems(value string) {
	if value == "" || value == allEcosystems {
		enabledEcosystems.Store(nil)
		return
	}
	on := map[ecosystem.ID]bool{}
	for _, id := range strings.Split(value, ",") {
		on[ecosystem.ID(id)] = true
	}
	enabledEcosystems.Store(&on)
}

// ecosystemEnabled reports whether the ecosystems setting turns id on.
func ecosystemEnabled(id ecosystem.ID) bool {
	on := enabledEcosystems.Load()
	return on == nil || (*on)[id]
}

// nugetDisabledMessage explains a NuGet command refused by the setting,
// naming where the setting comes from and how to change it there.
func nugetDisabledMessage() string {
	settings := effectiveSettings()
	setting, _ := settings.Values.Get(settingEcosystems)
	switch setting.Source {
	case userconfig.SourceEnv:
		return fmt.Sprintf("NuGet is turned off by %s=%s; unset it or add nuget to it", setting.EnvVar, setting.Value)
	case userconfig.SourceFile:
		where := "the settings file"
		if settings.Values.Path != "" {
			where = settings.Values.Path
		}
		return fmt.Sprintf("NuGet is turned off by ecosystems = %q in %s; run guget config set ecosystems all, or add nuget to the list", setting.Value, where)
	}
	return "NuGet is turned off by the ecosystems setting; run guget config set ecosystems all, or add nuget to the list"
}

// settingWarnings are the warnings about the settings commands read: an
// invalid ecosystems or update-target value, from the environment or the
// settings file, is ignored with a warning.
func settingWarnings(values userconfig.Values) []string {
	var out []string
	for _, warning := range values.Warnings {
		lower := strings.ToLower(warning)
		if strings.Contains(lower, "ecosystems") || strings.Contains(lower, "update-target") || strings.Contains(lower, "update_target") {
			out = append(out, warning)
		}
	}
	return out
}
