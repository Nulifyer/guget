package main

import (
	"fmt"
	"io"
	"text/tabwriter"
)

// printAnalysis writes one process's report.
func printAnalysis(w io.Writer, a *Analysis, top int) {
	cmd := a.Command
	if cmd == "" {
		cmd = "(no command span)"
	}
	fmt.Fprintf(w, "%s: wall %s (process %s, %s before the command)\n", cmd, ms(a.WallUS), ms(a.ProcessUS), ms(a.StartupUS))
	for _, name := range []string{"first-frame", "loaded"} {
		if at, ok := a.Marks[name]; ok {
			fmt.Fprintf(w, "  %s at %s\n", name, ms(at))
		}
	}
	if n := a.Stats["net.replay.hit"] + a.Stats["net.replay.miss"]; n > 0 {
		fmt.Fprintf(w, "  replay: %d answered, %d missing, %d blocked\n", a.Stats["net.replay.hit"], a.Stats["net.replay.miss"], a.Stats["net.replay.blocked"])
	}

	fmt.Fprintln(w, "\nWall time by what it waited on")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	for _, k := range []string{"network", "cpu", "disk", "process"} {
		fmt.Fprintf(tw, "  %s\t%s\t%.1f%%\t\n", k, ms(a.Attr[k]), pct(a.Attr[k], a.WallUS))
	}
	tw.Flush()

	fmt.Fprintln(w, "\nSpans by covered time (concurrent spans share it)")
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  group\tcount\tcovered\ttotal\tself\tmax")
	for i, g := range a.Groups {
		if i == top {
			break
		}
		fmt.Fprintf(tw, "  %s\t%d\t%s\t%s\t%s\t%s\n", g.Group, g.Count, ms(g.CoveredUS), ms(g.TotalUS), ms(g.SelfUS), ms(g.MaxUS))
	}
	tw.Flush()

	if len(a.TopSelf) > 0 {
		fmt.Fprintln(w, "\nSpans with the most self time")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for i, s := range a.TopSelf {
			if i == top {
				break
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", s.Group, ms(s.SelfUS), ms(s.DurUS), shorten(s.Detail, 70))
		}
		tw.Flush()
	}

	if len(a.Hosts) > 0 {
		fmt.Fprintln(w, "\nHTTP by host")
		tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  host\treqs\tmemo\tcovered\ttotal\tp50\tp90\tmax\tttfb p50\tMB\tmax conc\terrors")
		for _, h := range a.Hosts {
			fmt.Fprintf(tw, "  %s\t%d\t%d\t%s\t%s\t%s\t%s\t%s\t%s\t%.2f\t%d\t%d\n", h.Host, h.Count, h.Memo, ms(h.CoveredUS), ms(h.TotalUS),
				ms(h.P50US), ms(h.P90US), ms(h.MaxUS), ms(h.TTFB50US), float64(h.Bytes)/(1<<20), h.MaxConc, h.Errors)
		}
		tw.Flush()
	}

	if len(a.Duplicates) > 0 {
		fmt.Fprintln(w, "\nGETs sent more than once without a memo hit (same method and path; queries are not recorded)")
		for i, d := range a.Duplicates {
			if i == top {
				fmt.Fprintf(w, "  … %d more\n", len(a.Duplicates)-top)
				break
			}
			fmt.Fprintf(w, "  ×%d  %s  %s\n", d.Count, ms(d.TotalUS), d.Request)
		}
	}

	if len(a.Serial) > 0 {
		fmt.Fprintf(w, "\nOne request in flight: %s in all (%.0f%% of wall); longest stretches\n", ms(a.SerialUS), pct(a.SerialUS, a.WallUS))
		for i, s := range a.Serial {
			if i == 5 || s.DurUS < 10000 {
				break
			}
			fmt.Fprintf(w, "  %s at %s, %d requests: %s\n", ms(s.DurUS), ms(s.StartUS), len(s.Requests), summarizeRequests(s.Requests, 3))
		}
	}

	if len(a.Findings) > 0 {
		fmt.Fprintln(w, "\nWhere to improve")
		for _, f := range a.Findings {
			fmt.Fprintln(w, "  - "+f)
		}
	}
}
