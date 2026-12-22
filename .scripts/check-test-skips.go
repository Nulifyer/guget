//go:build ignore

// check-test-skips prints the output of go test -v -json and fails when a
// test skipped for a reason that is not deliberate, such as a package
// manager that is not installed: an oracle that did not run proves nothing.
//
// Usage: go test -v -json ./... | go run .scripts/check-test-skips.go
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// deliberate are the reasons a test may skip with every tool installed. A
// reason not listed here fails.
var deliberate = []*regexp.Regexp{
	// Tests that record lockfiles or read a folder of real projects run
	// only when asked.
	regexp.MustCompile(`^set GUGET_[A-Z0-9_]+\b`),
	// Scenarios guget leaves to the tool have no lockfile of its own to
	// compare in this test; another test checks that it refuses them.
	regexp.MustCompile(`^left to the tool$`),
	regexp.MustCompile(`^the scenario's own lockfile is not the tool's$`),
	regexp.MustCompile(`^refused(:| anyway$)`),
	// Estimates listed as different from the tool's; the test fails when a
	// listed one matches after all.
	regexp.MustCompile(`^known difference: `),
}

// reason is a line t.Skip logs, from a test or a helper it calls:
// "    file_test.go:12: why".
var reason = regexp.MustCompile(`(?m)^\s+\w+\.go:\d+: (.*)$`)

type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

func main() {
	output := map[[2]string]*strings.Builder{}
	var bad []string
	tests, skipped := 0, 0
	in := bufio.NewReader(os.Stdin)
	for {
		line, err := in.ReadBytes('\n')
		if len(line) == 0 && err != nil {
			break
		}
		var e event
		if json.Unmarshal(line, &e) != nil {
			os.Stdout.Write(line)
			continue
		}
		fmt.Print(e.Output)
		if e.Test == "" {
			continue
		}
		key := [2]string{e.Package, e.Test}
		switch e.Action {
		case "output":
			if output[key] == nil {
				output[key] = &strings.Builder{}
			}
			output[key].WriteString(e.Output)
		case "pass", "fail":
			tests++
			delete(output, key)
		case "skip":
			skipped++
			if why, ok := allowed(output[key]); !ok {
				bad = append(bad, fmt.Sprintf("%s %s: %s", e.Package, e.Test, why))
			}
			delete(output, key)
		}
	}
	fmt.Printf("\n%d tests ran, %d skipped\n", tests, skipped)
	if tests == 0 {
		fmt.Println("::error::no test ran")
		os.Exit(1)
	}
	if len(bad) > 0 {
		for _, s := range bad {
			fmt.Println("::error::skipped: " + s)
		}
		os.Exit(1)
	}
}

// allowed is why a test skipped, and whether that is deliberate.
func allowed(out *strings.Builder) (string, bool) {
	if out == nil {
		return "no reason given", false
	}
	lines := reason.FindAllStringSubmatch(out.String(), -1)
	if len(lines) == 0 {
		return "no reason given", false
	}
	why := strings.TrimSpace(lines[len(lines)-1][1])
	for _, re := range deliberate {
		if re.MatchString(why) {
			return why, true
		}
	}
	return why, false
}
