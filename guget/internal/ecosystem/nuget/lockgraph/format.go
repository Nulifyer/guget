package lockgraph

import (
	"strings"

	nugetversion "github.com/nulifyer/guget/internal/ecosystem/nuget/version"
)

// RangeString is VersionRange.ToNormalizedString: "[1.0.0, )",
// "[1.0.0, 2.0.0)", "[1.0.0, 1.0.0]".
func RangeString(r nugetversion.VersionRange) string {
	var b strings.Builder
	if r.HasMin && r.IncludeMin {
		b.WriteByte('[')
	} else {
		b.WriteByte('(')
	}
	switch {
	case r.HasMin && r.IsFloating():
		b.WriteString(r.Float.String())
	case r.HasMin:
		b.WriteString(r.Min.Normalized())
	}
	b.WriteString(", ")
	if r.HasMax {
		b.WriteString(r.Max.Normalized())
	}
	if r.HasMax && r.IncludeMax {
		b.WriteByte(']')
	} else {
		b.WriteByte(')')
	}
	return b.String()
}

// ShortRangeString is VersionRange.ToLegacyShortString: "1.0.0" for
// "[1.0.0, )", "[1.0.0]" for an exact version, else RangeString.
func ShortRangeString(r nugetversion.VersionRange) string {
	switch {
	case r.HasMin && r.IncludeMin && !r.HasMax:
		return r.Min.Normalized()
	case r.HasMin && r.HasMax && r.IncludeMin && r.IncludeMax && r.Min.Compare(r.Max) == 0:
		return "[" + r.Min.Normalized() + "]"
	}
	return RangeString(r)
}
