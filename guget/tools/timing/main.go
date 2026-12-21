// Command timing reads the spans a profiling build of guget records and
// benchmarks guget's commands on fixed workspaces.
//
//	go run ./tools/timing report DIR|spans.jsonl...
//	go run ./tools/timing record [flags]
//	go run ./tools/timing bench [flags]
//	go run ./tools/timing compare OLD/results.json NEW/results.json
//	go run ./tools/timing ab [flags] REV REV
//	go run ./tools/timing list
//
// It is not part of guget: guget's release build has no recorder.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"time"
)

const usage = `usage: go run ./tools/timing COMMAND [flags]

  report [-top N] [-json] PATH...  analyze spans.jsonl files or GUGET_PROFILE_DIR directories
  record [flags]                   run each scenario once against the registries, saving their answers
  bench [flags]                    run the scenarios, write results.json and print a summary
  compare OLD NEW                  compare two results.json, flagging changes above the noise
  ab [flags] REV REV               build two revisions and bench them with runs interleaved
  list [flags]                     list the scenarios

Run "go run ./tools/timing COMMAND -h" for a command's flags.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "report":
		err = cmdReport(args)
	case "bench":
		err = cmdBench(ctx, args, "bench")
	case "record":
		err = cmdBench(ctx, args, "record")
	case "compare":
		err = cmdCompare(args)
	case "ab":
		err = cmdAB(ctx, args)
	case "list":
		err = cmdList(args)
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "timing: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "timing:", err)
		os.Exit(1)
	}
}

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	top := fs.Int("top", 15, "rows per table")
	asJSON := fs.Bool("json", false, "print the analysis as JSON")
	paths := parseAll(fs, args)
	if len(paths) == 0 {
		return fmt.Errorf("report: name a spans.jsonl or a directory holding one")
	}
	for i, path := range paths {
		t, err := loadTrace(path)
		if err != nil {
			return err
		}
		a := analyze(t)
		if *asJSON {
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			if err := enc.Encode(a); err != nil {
				return err
			}
			continue
		}
		if i > 0 {
			fmt.Println()
		}
		if len(paths) > 1 {
			fmt.Printf("== %s\n", path)
		}
		printAnalysis(os.Stdout, a, *top)
	}
	return nil
}

func cmdList(args []string) error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	var f benchFlags
	fs := flag.NewFlagSet("list", flag.ExitOnError)
	f.register(fs, root)
	fs.Parse(args)
	cfg, err := loadConfig(f.scenarios)
	if err != nil {
		return err
	}
	scenarios, err := cfg.scenarios(nil)
	if err != nil {
		return err
	}
	for _, s := range scenarios {
		where := s.Target.Fixture
		if s.Target.Repo != "" {
			r, _ := cfg.repo(s.Target.Repo)
			where = r.URL + "@" + short(r.SHA)
		}
		fmt.Printf("%-42s %v  %s\n", s.Name, s.Steps, where)
	}
	return nil
}

// cmdBench runs bench, or record: each scenario once against the network,
// saving the answers that bench then replays.
func cmdBench(ctx context.Context, args []string, mode string) error {
	root, err := moduleRoot()
	if err != nil {
		return err
	}
	var f benchFlags
	fs := flag.NewFlagSet(mode, flag.ExitOnError)
	f.register(fs, root)
	keep := fs.Bool("keep", false, "record: keep earlier recordings instead of starting the stores afresh")
	fs.Parse(args)
	if mode == "record" {
		f.net, f.warmup = "record", 0
		if !flagSet(fs, "n") {
			f.n = 1
		}
	}
	b, err := newBench(f, root)
	if err != nil {
		return err
	}
	if mode == "record" && !*keep {
		done := map[string]bool{}
		for _, s := range b.scenarios {
			if store := b.store(s.Target); !done[store] {
				done[store] = true
				os.RemoveAll(store)
			}
		}
	}
	bin := f.bin
	if bin == "" {
		tmp, err := os.MkdirTemp("", "guget-timing-bin-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		bin = filepath.Join(tmp, "guget")
		fmt.Fprintln(os.Stderr, "build guget -tags profile")
		if err := buildProfile(root, bin); err != nil {
			return err
		}
	}
	commit, dirty := headCommit(root)
	out := f.out
	if out == "" {
		out = filepath.Join(f.cache, "results", time.Now().Format("20060102-150405")+"-"+short(commit))
	}
	if err := b.probe(bin, bin); err != nil {
		return err
	}
	results := b.newResults(bin, commit, dirty)
	if err := b.runAll(ctx, []string{bin}, []*Results{results}, []string{out}); err != nil {
		return err
	}
	path, err := writeResults(out, results)
	if err != nil {
		return err
	}
	if mode == "record" {
		fmt.Fprintf(os.Stderr, "recorded; replay with: go run ./tools/timing bench\n")
		return nil
	}
	printSummary(os.Stdout, results)
	fmt.Printf("\nresults: %s\n", path)
	return nil
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func cmdCompare(args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("compare: want OLD NEW results.json")
	}
	old, err := readResults(args[0])
	if err != nil {
		return err
	}
	cur, err := readResults(args[1])
	if err != nil {
		return err
	}
	printCompare(os.Stdout, old, cur, args[0], args[1])
	return nil
}

// parseAll parses flags placed before, between or after the positional
// arguments, and returns the positional ones.
func parseAll(fs *flag.FlagSet, args []string) []string {
	var positional []string
	for {
		fs.Parse(args)
		if fs.NArg() == 0 {
			return positional
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}
