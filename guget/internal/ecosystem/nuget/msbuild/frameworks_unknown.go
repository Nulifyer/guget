package msbuild

import (
	"regexp"
	"strings"
)

// propertyUse matches $(Name), a property used in a value.
var propertyUse = regexp.MustCompile(`\$\(\s*([A-Za-z_][A-Za-z0-9_.-]*)\s*\)`)

// FrameworksUnknown says, in a few words, why static evaluation found no
// target framework: "$(MyFrameworks) is not set" for a TargetFramework or
// TargetFrameworks written with a property that nothing Guget read sets,
// "no TargetFramework" when neither is written anywhere, or "TargetFramework
// unknown". The caller asks only when TargetFrameworks has none it can use.
func (e *Evaluation) FrameworksUnknown() string {
	for i := len(e.frameworkTexts) - 1; i >= 0; i-- {
		for _, use := range propertyUse.FindAllStringSubmatch(e.frameworkTexts[i], -1) {
			text, known, set := e.Property(use[1])
			if known && (!set || strings.TrimSpace(text) == "") {
				return "$(" + use[1] + ") is not set"
			}
		}
	}
	for _, name := range []string{"TargetFrameworks", "TargetFramework"} {
		if p, ok := e.props[strings.ToLower(name)]; ok && p.assigned {
			return "TargetFramework unknown"
		}
	}
	if e.legacyFramework() == "" {
		if _, _, set := e.Property("TargetFrameworkVersion"); !set {
			return "no TargetFramework"
		}
	}
	return "TargetFramework unknown"
}
