package npm

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// skippedScripts reads an install's output and says which packages'
// install scripts the package manager did not run, and after "; " how to
// allow them, or is empty. The
// install succeeds either way, yet a package whose script did not run
// (esbuild fetching its binary, a native module's build) may leave the
// project unable to build, so a restore must not report a plain success.
// Each tool's text is matched as it prints it; testdata/installscripts
// holds captured output of each.
func skippedScripts(tool string, output []string) string {
	switch tool {
	case "", "npm":
		return npmBlockedScripts(output)
	case "pnpm":
		return pnpmIgnoredBuilds(output)
	case "bun":
		return bunBlockedScripts(output)
	}
	return ""
}

// npm 12 runs a dependency's install scripts only when the project's
// allowScripts approves them (npm/cli lib/utils/reify-output.js,
// unreviewedScriptsMessage, 12.2.3):
//
//	npm warn install-scripts 1 package had install scripts blocked because they are not covered by allowScripts:
//	npm warn install-scripts   esbuild@0.18.20 (postinstall: node install.js)
//
// npm 11 prints "1 package has install scripts not yet covered by
// allowScripts:" for the same packages but still runs their scripts
// (arborist's rebuild skips only a package allowScripts denies), so that
// warning is no notice.
var npmBlockedHeader = regexp.MustCompile(`(\d+) packages? had install scripts blocked because they are not covered by allowScripts:`)

func npmBlockedScripts(output []string) string {
	const prefix = "npm warn install-scripts "
	count := 0
	var names []string
	inList := false
	for _, line := range output {
		rest, ok := strings.CutPrefix(line, prefix)
		if !ok {
			inList = false
			continue
		}
		if m := npmBlockedHeader.FindStringSubmatch(rest); m != nil {
			count, _ = strconv.Atoi(m[1])
			inList = true
			continue
		}
		// A listed package: "  esbuild@0.18.20 (postinstall: node install.js)".
		if inList && strings.HasPrefix(rest, "  ") {
			if name, _, ok := strings.Cut(strings.TrimSpace(rest), " ("); ok {
				names = append(names, packageName(name))
			}
			continue
		}
		inList = false
	}
	if count == 0 {
		return ""
	}
	return "npm skipped " + scriptsOf(names, count, "install") + " (allowScripts); npm install-scripts ls reviews them and npm install-scripts approve <package> allows one, then restore again"
}

// pnpm 10 and 11 run no dependency's build scripts that the workspace has
// not approved (onlyBuiltDependencies in pnpm 10, allowBuilds in 11), and
// print, in a box when stdout is a terminal in pnpm 10 (cli/default-
// reporter reportIgnoredBuilds.js):
//
//	Ignored build scripts: esbuild@0.18.20.
//	Run "pnpm approve-builds" to pick which dependencies should be allowed to run scripts.
//
// pnpm 12 lists them under "Packages awaiting approval:", one per line
// with what awaits approval ("  esbuild  build"), and with its default
// strictDepBuilds, like pnpm 11's, fails the install instead.
func pnpmIgnoredBuilds(output []string) string {
	var text strings.Builder
	for i, line := range output {
		if strings.TrimSpace(line) == "Packages awaiting approval:" {
			var names []string
			for _, item := range output[i+1:] {
				fields := strings.Fields(item)
				if !strings.HasPrefix(item, "  ") || len(fields) == 0 {
					break
				}
				names = append(names, packageName(fields[0]))
			}
			if len(names) > 0 {
				return "pnpm skipped " + scriptsOf(names, len(names), "build") + " (not approved); pnpm approve allows them, then restore again"
			}
		}
		// The box's sides and its wrapping go; the message is one text.
		text.WriteString(strings.Trim(line, " │╭╮╰╯─"))
		text.WriteByte(' ')
	}
	_, after, ok := strings.Cut(text.String(), "Ignored build scripts: ")
	if !ok {
		return ""
	}
	list, _, ok := strings.Cut(after, `. Run "pnpm approve-builds`)
	if !ok {
		return ""
	}
	var names []string
	for _, name := range strings.Split(list, ",") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, packageName(name))
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "pnpm skipped " + scriptsOf(names, len(names), "build") + " (not approved); pnpm approve-builds allows them, then restore again"
}

// Bun runs the lifecycle scripts of its trusted dependencies only (its
// default list and the project's trustedDependencies), and counts the
// rest without naming them: "Blocked 2 postinstalls. Run `bun pm
// untrusted` for details." (bun 1.4.5).
var bunBlocked = regexp.MustCompile("^Blocked (\\d+) postinstalls?\\. Run `bun pm untrusted`")

const bunHow = "; bun pm untrusted lists them and bun pm trust runs them"

func bunBlockedScripts(output []string) string {
	for _, line := range output {
		if m := bunBlocked.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			n, _ := strconv.Atoi(m[1])
			if n == 1 {
				return "bun skipped 1 install script (trustedDependencies)" + bunHow
			}
			return fmt.Sprintf("bun skipped %d install scripts (trustedDependencies)", n) + bunHow
		}
	}
	return ""
}

// packageName is the name in "name@version", scoped or not.
func packageName(spec string) string {
	if i := strings.LastIndex(spec, "@"); i > 0 {
		return spec[:i]
	}
	return spec
}

// scriptsOf names whose scripts of kind (install, build) were skipped:
// "esbuild's install script", "esbuild's and sharp's install scripts", or
// "3 packages' install scripts" when there are more names, or fewer than
// count.
func scriptsOf(names []string, count int, kind string) string {
	switch {
	case count == 1 && len(names) == 1:
		return names[0] + "'s " + kind + " script"
	case count == 2 && len(names) == 2:
		return names[0] + "'s and " + names[1] + "'s " + kind + " scripts"
	}
	return fmt.Sprintf("%d packages' %s scripts", count, kind)
}
