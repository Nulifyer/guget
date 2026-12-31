package pypi

import (
	"regexp"
	"slices"
	"strings"
)

func clauseCount(spec string) int {
	return len(slices.DeleteFunc(strings.Split(spec, ","), func(c string) bool { return strings.TrimSpace(c) == "" }))
}

// blockMark is the marker of a block's own line key, or "".
func blockMark(text, key string) string {
	_, rest, _ := strings.Cut(text, "\n"+key+" = ")
	line, _, _ := strings.Cut(rest, "\n")
	return strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(line, `"`), `"`), `\"`, `"`)
}

var pdmNameBreak = regexp.MustCompile(`[^A-Za-z0-9]+`)

// pdmListed is a dependency as a line of a block.
func pdmListed(dep string) string {
	return `    "` + strings.ReplaceAll(dep, `"`, `\"`) + "\",\n"
}
