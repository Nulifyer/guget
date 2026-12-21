package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

// benchFlags are the flags bench, record and ab share.
type benchFlags struct {
	scenarios string
	cache     string
	n, warmup int
	warm      bool
	net       string
	latency   string
	only      string
	bin       string
	out       string
	timeout   time.Duration
	keepWork  bool
}

func (f *benchFlags) register(fs *flag.FlagSet, root string) {
	fs.StringVar(&f.scenarios, "scenarios", filepath.Join(root, "tools", "timing", "scenarios.json"), "scenarios file")
	fs.StringVar(&f.cache, "cache", defaultCache(), "cache of clones, recordings and results (GUGET_TIMING_CACHE)")
	fs.IntVar(&f.n, "n", 5, "measured runs per scenario")
	fs.IntVar(&f.warmup, "warmup", 1, "unmeasured runs first")
	fs.BoolVar(&f.warm, "warm", false, "keep one HOME across a scenario's runs instead of a new one per run")
	fs.StringVar(&f.net, "net", "replay", "network: replay (recorded answers only), live, or record")
	fs.StringVar(&f.latency, "latency", "recorded", "replay latency: recorded or none")
	fs.StringVar(&f.only, "only", "", "only scenarios matching this regexp")
	fs.StringVar(&f.bin, "bin", "", "guget built with -tags profile; default: build this tree")
	fs.StringVar(&f.out, "out", "", "results directory; default: a new one under the cache")
	fs.DurationVar(&f.timeout, "timeout", 5*time.Minute, "limit of one run")
	fs.BoolVar(&f.keepWork, "keep-work", false, "keep the copy a writing scenario ran on, beside its spans")
}

// bench holds what a run of scenarios needs.
type bench struct {
	flags     benchFlags
	root      string
	cfg       *Config
	scenarios []Scenario
	dirs      map[string]string // target → workspace
	pathDir   string            // the PATH guget runs with: git alone
	recorder  map[string]bool   // binary → whether it records spans
}

func newBench(f benchFlags, root string) (*bench, error) {
	cfg, err := loadConfig(f.scenarios)
	if err != nil {
		return nil, err
	}
	var only *regexp.Regexp
	if f.only != "" {
		if only, err = regexp.Compile(f.only); err != nil {
			return nil, err
		}
	}
	scenarios, err := cfg.scenarios(only)
	if err != nil {
		return nil, err
	}
	if len(scenarios) == 0 {
		return nil, errors.New("no scenario matches")
	}
	switch f.net {
	case "replay", "live", "record":
	default:
		return nil, fmt.Errorf("-net %q: want replay, live or record", f.net)
	}
	b := &bench{flags: f, root: root, cfg: cfg, scenarios: scenarios, dirs: map[string]string{}, recorder: map[string]bool{}}
	return b, b.prepare()
}

// prepare clones the repos and copies the fixtures the scenarios use, and
// makes the PATH guget runs with: git, which the workspace walk reads,
// and nothing else, so no package manager can run.
func (b *bench) prepare() error {
	b.pathDir = filepath.Join(b.flags.cache, "bin")
	if err := os.MkdirAll(b.pathDir, 0o755); err != nil {
		return err
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return err
	}
	link := filepath.Join(b.pathDir, "git")
	os.Remove(link)
	if err := os.Symlink(git, link); err != nil {
		return err
	}
	for _, s := range b.scenarios {
		t := s.Target
		if _, ok := b.dirs[t.Name]; ok {
			continue
		}
		switch {
		case t.Repo != "":
			r, ok := b.cfg.repo(t.Repo)
			if !ok {
				return fmt.Errorf("target %s: no repo %q", t.Name, t.Repo)
			}
			fmt.Fprintf(os.Stderr, "clone %s@%s\n", r.Name, r.SHA[:12])
			dir, err := clone(b.flags.cache, r)
			if err != nil {
				return err
			}
			b.dirs[t.Name] = dir
		case t.Fixture != "":
			// A copy, so nothing a command writes lands in the module.
			dir := filepath.Join(b.flags.cache, "fixtures", t.Name)
			os.RemoveAll(dir)
			if err := copyTree(filepath.Join(b.root, t.Fixture), dir); err != nil {
				return err
			}
			b.dirs[t.Name] = dir
		default:
			return fmt.Errorf("target %s has neither fixture nor repo", t.Name)
		}
	}
	return nil
}

// probe finds out whether bin records spans, from a run of guget version.
// One that does not predates internal/timing: it cannot replay or record,
// and it runs without GUGET_PROFILE_DIR, so the CPU profile and trace its
// profiling build would write do not slow it down.
func (b *bench) probe(bin, label string) error {
	dir, err := os.MkdirTemp("", "guget-timing-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command(bin, "version")
	cmd.Env = []string{"PATH=" + b.pathDir, "HOME=" + dir, "GUGET_PROFILE_DIR=" + dir, "GUGET_PROFILE=spans"}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s version: %v\n%s", bin, err, out)
	}
	_, err = os.Stat(filepath.Join(dir, "spans.jsonl"))
	b.recorder[bin] = err == nil
	if !b.recorder[bin] {
		if b.flags.net != "live" {
			return fmt.Errorf("%s records no spans, so it cannot %s the network; use -net live", label, b.flags.net)
		}
		fmt.Fprintf(os.Stderr, "%s records no spans: only its outside wall time compares\n", label)
	}
	return nil
}

// store is where a target's recorded answers are.
func (b *bench) store(t Target) string { return filepath.Join(b.flags.cache, "net", t.Name) }

// Run is one measured run of a scenario.
type Run struct {
	ExtUS  int64            `json:"ext_us"`
	Exit   []int            `json:"exit"`
	Misses int64            `json:"misses"`
	Values map[string]int64 `json:"values"`
	Dir    string           `json:"dir"`
}

// ScenarioResult is a scenario's runs.
type ScenarioResult struct {
	Name    string             `json:"name"`
	Target  string             `json:"target"`
	Command string             `json:"command"`
	Runs    []Run              `json:"runs"`
	Median  map[string]float64 `json:"median"`
	MAD     map[string]float64 `json:"mad"`
}

// Results is results.json.
type Results struct {
	Commit    string            `json:"commit"`
	Dirty     bool              `json:"dirty"`
	Label     string            `json:"label,omitempty"`
	Go        string            `json:"go"`
	CPU       string            `json:"cpu"`
	CPUs      int               `json:"cpus"`
	OS        string            `json:"os"`
	Mode      map[string]string `json:"mode"`
	Started   time.Time         `json:"started"`
	Scenarios []*ScenarioResult `json:"scenarios"`
}

func (b *bench) newResults(bin, commit string, dirty bool) *Results {
	r := &Results{Commit: commit, Dirty: dirty, Go: goVersionOf(bin), CPU: cpuModel(), CPUs: runtime.NumCPU(), OS: runtime.GOOS + "/" + runtime.GOARCH,
		Started: time.Now(), Mode: map[string]string{"net": b.flags.net, "latency": b.flags.latency, "warm": fmt.Sprint(b.flags.warm),
			"n": fmt.Sprint(b.flags.n), "warmup": fmt.Sprint(b.flags.warmup)}}
	if b.flags.net == "live" {
		delete(r.Mode, "latency")
	}
	for _, s := range b.scenarios {
		r.Scenarios = append(r.Scenarios, &ScenarioResult{Name: s.Name, Target: s.Target.Name, Command: s.Command})
	}
	return r
}

func goVersionOf(bin string) string {
	out, err := exec.Command("go", "version", bin).Output()
	if err != nil {
		return runtime.Version()
	}
	_, v, _ := strings.Cut(strings.TrimSpace(string(out)), ": ")
	return v
}

// homes are the HOMEs a scenario's runs use; warm keeps one.
type homes struct {
	warm bool
	dir  string
	n    int
}

func (h *homes) next(base string) (string, error) {
	if h.warm && h.dir != "" {
		return h.dir, nil
	}
	h.n++
	dir := filepath.Join(base, fmt.Sprintf("home-%d", h.n))
	for _, sub := range []string{".config", ".cache", ".local/share", ".local/state", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return "", err
		}
	}
	h.dir = dir
	return dir, nil
}

// runOnce runs s once with bin; out holds its spans and output.
func (b *bench) runOnce(ctx context.Context, bin string, s Scenario, home, out string) (Run, error) {
	run := Run{Values: map[string]int64{}, Dir: out}
	workspace := b.dirs[s.Target.Name]
	if s.Spec.Writes {
		work := filepath.Join(out, "work")
		if err := copyTree(workspace, work); err != nil {
			return run, err
		}
		workspace = work
	}
	env := []string{
		"PATH=" + b.pathDir, "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "XDG_DATA_HOME=" + filepath.Join(home, ".local/share"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local/state"), "TMPDIR=" + filepath.Join(home, "tmp"), "LANG=C.UTF-8",
		"GUGET_PROFILE=spans", "GUGET_TIMING_LATENCY=" + b.flags.latency,
	}
	switch b.flags.net {
	case "replay":
		env = append(env, "GUGET_TIMING_NET=replay:"+b.store(s.Target))
	case "record":
		env = append(env, "GUGET_TIMING_NET=record:"+b.store(s.Target))
	}
	if !b.recorder[bin] {
		env = slices.DeleteFunc(env, func(v string) bool { return strings.HasPrefix(v, "GUGET_PROFILE=") })
	}
	steps := s.Steps
	if s.Spec.TUI {
		steps = [][]string{{"--no-update-check", "--no-mouse", "--theme", "dracula"}}
	}
	for i, step := range steps {
		dir := filepath.Join(out, fmt.Sprintf("step%d", i+1))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return run, err
		}
		argv := append(slices.Clone(step), "--project", workspace)
		stepEnv := slices.Clone(env)
		if b.recorder[bin] {
			stepEnv = append(stepEnv, "GUGET_PROFILE_DIR="+dir)
		}
		runCtx, cancel := context.WithTimeout(ctx, b.flags.timeout)
		var ext time.Duration
		var code int
		var err error
		if s.Spec.TUI {
			stepEnv = append(stepEnv, "TERM=xterm-256color", "GUGET_TIMING_TUI_EXIT=loaded")
			ext, code, err = runTUI(runCtx, bin, argv, stepEnv, dir)
		} else {
			ext, code, err = runCLI(runCtx, bin, argv, stepEnv, dir)
		}
		cancel()
		if err != nil {
			return run, fmt.Errorf("%s step %d: %v", s.Name, i+1, err)
		}
		run.ExtUS += ext.Microseconds()
		run.Exit = append(run.Exit, code)
		t, err := loadTrace(dir)
		if err != nil {
			// A build without the recorder writes no spans; the outside
			// wall time still counts.
			continue
		}
		a := analyze(t)
		run.Misses += a.Stats["net.replay.miss"] + a.Stats["net.replay.blocked"]
		for k, v := range valuesOf(a) {
			run.Values[k] += v
		}
	}
	run.Values["ext"] = run.ExtUS
	return run, nil
}

// valuesOf are the numbers compare looks at.
func valuesOf(a *Analysis) map[string]int64 {
	v := map[string]int64{"wall": a.WallUS, "startup": a.StartupUS}
	for k, x := range a.Attr {
		v["attr/"+k] = x
	}
	for _, g := range a.Groups {
		v["covered/"+g.Group] = g.CoveredUS
		v["self/"+g.Group] = g.SelfUS
	}
	var reqs, memo, bytes int64
	for _, h := range a.Hosts {
		reqs += int64(h.Count)
		memo += int64(h.Memo)
		bytes += h.Bytes
	}
	v["count/http"], v["count/memo"], v["count/bytes"] = reqs, memo, bytes
	v["serial"] = a.SerialUS
	for name, at := range a.Marks {
		v["mark/"+name] = at
	}
	return v
}

func runCLI(ctx context.Context, bin string, argv, env []string, dir string) (time.Duration, int, error) {
	stdout, err := os.Create(filepath.Join(dir, "stdout.txt"))
	if err != nil {
		return 0, 0, err
	}
	defer stdout.Close()
	stderr, err := os.Create(filepath.Join(dir, "stderr.txt"))
	if err != nil {
		return 0, 0, err
	}
	defer stderr.Close()
	cmd := exec.CommandContext(ctx, bin, argv...)
	cmd.Env, cmd.Stdout, cmd.Stderr, cmd.Dir = env, stdout, stderr, dir
	start := time.Now()
	err = cmd.Run()
	took := time.Since(start)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ctx.Err() != nil {
			return took, -1, fmt.Errorf("timed out after %v", took.Round(time.Millisecond))
		}
		return took, exit.ExitCode(), nil
	}
	return took, 0, err
}

// runAll runs every scenario with each binary: warm-ups, then n measured
// runs, the binaries taking turns run by run (A B, then B A), so drift in
// the machine or the network hits both alike.
func (b *bench) runAll(ctx context.Context, bins []string, results []*Results, outs []string) error {
	for si, s := range b.scenarios {
		if s.Spec.TUI && !ptySupported {
			fmt.Fprintf(os.Stderr, "%s: skipped, the TUI runs in a terminal on Linux only\n", s.Name)
			continue
		}
		hs := make([]*homes, len(bins))
		for i := range bins {
			hs[i] = &homes{warm: b.flags.warm}
		}
		total := b.flags.warmup + b.flags.n
		for r := 0; r < total; r++ {
			order := make([]int, len(bins))
			for i := range order {
				order[i] = i
			}
			if r%2 == 1 {
				slices.Reverse(order)
			}
			for _, i := range order {
				measured := r >= b.flags.warmup
				label := "warmup"
				if measured {
					label = fmt.Sprint(r - b.flags.warmup + 1)
				}
				base := filepath.Join(outs[i], "runs", strings.ReplaceAll(s.Name, "/", "_"))
				out := filepath.Join(base, label)
				os.RemoveAll(out)
				home, err := hs[i].next(base)
				if err != nil {
					return err
				}
				run, err := b.runOnce(ctx, bins[i], s, home, out)
				if !b.flags.keepWork {
					os.RemoveAll(filepath.Join(out, "work"))
				}
				if err != nil {
					return err
				}
				tag := ""
				if len(bins) > 1 {
					tag = string(rune('A'+i)) + " "
				}
				fmt.Fprintf(os.Stderr, "%s%-40s %-6s %8s exit %v%s\n", tag, s.Name, label, ms(run.ExtUS), run.Exit, missNote(run.Misses))
				if measured {
					results[i].Scenarios[si].Runs = append(results[i].Scenarios[si].Runs, run)
				}
				if !b.flags.warm {
					os.RemoveAll(home)
				}
			}
		}
	}
	for _, r := range results {
		for _, s := range r.Scenarios {
			s.Median, s.MAD = summarize(s.Runs)
		}
	}
	return nil
}

func missNote(n int64) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(", %d requests not recorded", n)
}

// summarize is the median and median absolute deviation of each value.
func summarize(runs []Run) (median, mad map[string]float64) {
	median, mad = map[string]float64{}, map[string]float64{}
	keys := map[string]bool{}
	for _, r := range runs {
		for k := range r.Values {
			keys[k] = true
		}
	}
	for k := range keys {
		var xs []float64
		for _, r := range runs {
			xs = append(xs, float64(r.Values[k]))
		}
		m := med(xs)
		var dev []float64
		for _, x := range xs {
			dev = append(dev, abs(x-m))
		}
		median[k], mad[k] = m, med(dev)
	}
	return median, mad
}

func med(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

func abs(x float64) float64 {
	if x < 0 {
		return -x
	}
	return x
}

func writeResults(dir string, r *Results) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "results.json")
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	return path, os.WriteFile(path, append(data, '\n'), 0o644)
}

// printSummary writes each scenario's medians and the findings of its
// median run.
func printSummary(w io.Writer, r *Results) {
	fmt.Fprintf(w, "commit %s%s, %s, %s (%d CPUs), net %s", short(r.Commit), map[bool]string{true: " (dirty)"}[r.Dirty], r.Go, r.CPU, r.CPUs, r.Mode["net"])
	if l := r.Mode["latency"]; l != "" {
		fmt.Fprintf(w, ", latency %s", l)
	}
	fmt.Fprintf(w, ", warm %s, n %s\n\n", r.Mode["warm"], r.Mode["n"])
	fmt.Fprintf(w, "%-42s %9s %9s %7s %7s %6s %6s %6s %5s\n", "scenario", "wall", "±MAD", "net", "cpu", "disk", "proc", "reqs", "miss")
	for _, s := range r.Scenarios {
		if len(s.Runs) == 0 {
			continue
		}
		m := s.Median
		wall := m["wall"]
		key, name := "ext", s.Name
		if _, ok := m["mark/loaded"]; ok && s.Command == "tui" {
			// The TUI waits for the network to go quiet before it quits.
			key, name = "mark/loaded", s.Name+" (loaded)"
		}
		var misses int64
		for _, run := range s.Runs {
			misses += run.Misses
		}
		fmt.Fprintf(w, "%-42s %9s %9s %6.0f%% %6.0f%% %5.0f%% %5.0f%% %6.0f %5d\n", name, ms(int64(m[key])), ms(int64(s.MAD[key])),
			pctf(m["attr/network"], wall), pctf(m["attr/cpu"], wall), pctf(m["attr/disk"], wall), pctf(m["attr/process"], wall), m["count/http"], misses)
	}
	fmt.Fprintln(w, "\nwall: outside wall time of the process, median of the runs (TUI: time to loaded); net/cpu/disk/proc: what the command waited on")
	for _, s := range r.Scenarios {
		run := medianRun(s)
		if run == nil {
			continue
		}
		var findings []string
		for i := 1; ; i++ {
			t, err := loadTrace(filepath.Join(run.Dir, fmt.Sprintf("step%d", i)))
			if err != nil {
				break
			}
			findings = append(findings, analyze(t).Findings...)
		}
		if len(findings) > 0 {
			fmt.Fprintf(w, "\n%s (run %s)\n", s.Name, filepath.Base(run.Dir))
			for _, f := range findings {
				fmt.Fprintln(w, "  - "+f)
			}
		}
	}
}

func pctf(part, whole float64) float64 {
	if whole <= 0 {
		return 0
	}
	return 100 * part / whole
}

// medianRun is the run whose outside wall time is the median.
func medianRun(s *ScenarioResult) *Run {
	if len(s.Runs) == 0 {
		return nil
	}
	idx := make([]int, len(s.Runs))
	for i := range idx {
		idx[i] = i
	}
	slices.SortFunc(idx, func(a, b int) int { return int(s.Runs[a].ExtUS - s.Runs[b].ExtUS) })
	return &s.Runs[idx[len(idx)/2]]
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// headCommit is the module's commit and whether the tree has changes.
func headCommit(root string) (string, bool) {
	out, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown", false
	}
	status, _ := exec.Command("git", "-C", root, "status", "--porcelain").Output()
	return strings.TrimSpace(string(out)), len(strings.TrimSpace(string(status))) > 0
}

// buildProfile builds guget with -tags profile from the module at src.
func buildProfile(src, out string) error {
	cmd := exec.Command("go", "build", "-tags", "profile", "-o", out, ".")
	cmd.Dir = src
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}
