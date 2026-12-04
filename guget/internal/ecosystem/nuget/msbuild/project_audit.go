package msbuild

import (
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
)

// ProjectAudit is a project's NuGet audit configuration.
type ProjectAudit struct {
	Disabled bool // NuGetAudit is false
	// MinSeverity is NuGetAuditLevel: 0 low (the default), 1 moderate,
	// 2 high, 3 critical.
	MinSeverity int
	// Suppressed are the NuGetAuditSuppress advisory URLs. NuGet matches
	// them exactly (AuditUtility keys a Dictionary<string, bool> with the
	// default ordinal comparer by Url.OriginalString).
	Suppressed []string
}

// AuditSettings reads a project's audit configuration from its static
// evaluation. A value static evaluation cannot decide, or an invalid one,
// leaves NuGet's default (audit on, level low), and a suppression it cannot
// decide is not applied, so guget never hides an advisory restore reports.
// Values follow NuGet RestoreAuditProperties.TryParseEnableAudit and
// TryParseAuditLevel.
func AuditSettings(projectPath string, evaluation *Evaluation) ProjectAudit {
	var audit ProjectAudit
	if text, known, set := evaluation.Property("NuGetAudit"); known && set {
		switch value := strings.TrimSpace(text); {
		case value == "", strings.EqualFold(value, "true"), strings.EqualFold(value, "enable"), strings.EqualFold(value, "default"):
		case strings.EqualFold(value, "false"), strings.EqualFold(value, "disable"):
			audit.Disabled = true
		default:
			logging.Warn("%s: NuGetAudit %q is not true or false; auditing as NuGet does (NU1014)", projectPath, value)
		}
	}
	if text, known, set := evaluation.Property("NuGetAuditLevel"); known && set && strings.TrimSpace(text) != "" {
		level := strings.TrimSpace(text)
		switch {
		case strings.EqualFold(level, "low"):
		case strings.EqualFold(level, "moderate"):
			audit.MinSeverity = 1
		case strings.EqualFold(level, "high"):
			audit.MinSeverity = 2
		case strings.EqualFold(level, "critical"):
			audit.MinSeverity = 3
		default:
			logging.Warn("%s: NuGetAuditLevel %q is not low, moderate, high, or critical; using low as NuGet does (NU1014)", projectPath, level)
		}
	}
	for _, suppression := range evaluation.AuditSuppressions {
		if suppression.Conditional {
			logging.Debug("%s: NuGetAuditSuppress %s depends on a condition static evaluation cannot decide; not applied", projectPath, suppression.URL)
			continue
		}
		if !slices.Contains(audit.Suppressed, suppression.URL) {
			audit.Suppressed = append(audit.Suppressed, suppression.URL)
		}
	}
	return audit
}

// Reports says whether restore reports an advisory with this severity
// (0 low to 3 critical) and URL for this project. As in NuGet, an advisory
// of unknown severity passes the level.
func (a ProjectAudit) Reports(severity int, advisoryURL string) bool {
	if a.Disabled {
		return false
	}
	if severity >= 0 && severity <= 3 && severity < a.MinSeverity {
		return false
	}
	return !slices.Contains(a.Suppressed, advisoryURL)
}
