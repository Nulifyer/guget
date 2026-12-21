package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Analysis is what one process's spans say.
type Analysis struct {
	Command   string `json:"command"`
	WallUS    int64  `json:"wall_us"`
	StartupUS int64  `json:"startup_us"`
	ProcessUS int64  `json:"process_us"`
	// Attr splits the command's wall time by what it waited on: at each
	// moment, a subprocess if one ran, else the network if a request was
	// in flight, else the disk, else CPU (which includes waiting on
	// locks and timers).
	Attr       map[string]int64 `json:"attr"`
	Groups     []GroupStat      `json:"groups"`
	Hosts      []HostStat       `json:"hosts"`
	Duplicates []Duplicate      `json:"duplicates,omitempty"`
	Serial     []Stretch        `json:"serial,omitempty"`
	SerialUS   int64            `json:"serial_us"`
	Marks      map[string]int64 `json:"marks,omitempty"`
	Stats      map[string]int64 `json:"stats,omitempty"`
	Findings   []string         `json:"findings,omitempty"`
	TopSelf    []SpanSelf       `json:"top_self,omitempty"`
	byGroup    map[string]*GroupStat
}

// GroupStat sums the spans of one kind/name.
type GroupStat struct {
	Group string `json:"group"`
	Count int    `json:"count"`
	// TotalUS adds every span's duration; CoveredUS is the time at least
	// one ran, which concurrent spans share.
	TotalUS   int64 `json:"total_us"`
	CoveredUS int64 `json:"covered_us"`
	SelfUS    int64 `json:"self_us"`
	MaxUS     int64 `json:"max_us"`
}

// SpanSelf is one span with much time of its own.
type SpanSelf struct {
	Group  string `json:"group"`
	Detail string `json:"detail"`
	SelfUS int64  `json:"self_us"`
	DurUS  int64  `json:"dur_us"`
}

// HostStat is the HTTP of one host.
type HostStat struct {
	Host      string `json:"host"`
	Count     int    `json:"count"`
	Memo      int    `json:"memo"`
	TotalUS   int64  `json:"total_us"`
	CoveredUS int64  `json:"covered_us"`
	P50US     int64  `json:"p50_us"`
	P90US     int64  `json:"p90_us"`
	MaxUS     int64  `json:"max_us"`
	TTFB50US  int64  `json:"ttfb50_us"`
	Bytes     int64  `json:"bytes"`
	MaxConc   int    `json:"max_concurrency"`
	Errors    int    `json:"errors"`
}

// Duplicate is a GET sent over the network more than once.
type Duplicate struct {
	Request string `json:"request"`
	Count   int    `json:"count"`
	TotalUS int64  `json:"total_us"`
}

// Stretch is a time with exactly one request in flight.
type Stretch struct {
	StartUS  int64    `json:"start_us"`
	DurUS    int64    `json:"dur_us"`
	Requests []string `json:"requests"`
}

// serialGap is how long no request may be in flight inside one stretch:
// a request that starts that soon after the last ended most likely
// waited for it.
const serialGap = 5000

func analyze(t *Trace) *Analysis {
	lo, hi := t.Window()
	a := &Analysis{WallUS: hi - lo, StartupUS: lo, ProcessUS: t.Meta.WallUS, Attr: map[string]int64{}, Marks: map[string]int64{}, Stats: t.Meta.Stats, byGroup: map[string]*GroupStat{}}
	root := t.Root()
	if root != nil {
		a.Command = root.Name
	}
	for _, name := range []string{"first-frame", "loaded"} {
		if at := t.Mark(name); at >= 0 {
			a.Marks[name] = at
		}
	}

	var proc, network, disk []interval
	for _, s := range t.Spans {
		iv := interval{s.StartUS, s.End()}
		switch {
		case s.Kind == "process":
			proc = append(proc, iv)
		case s.Network():
			network = append(network, iv)
		case s.Kind == "disk":
			disk = append(disk, iv)
		}
	}
	p := union(proc, lo, hi)
	pn := union(append(slices.Clone(proc), network...), lo, hi)
	pnd := union(append(append(slices.Clone(proc), network...), disk...), lo, hi)
	a.Attr["process"] = p
	a.Attr["network"] = pn - p
	a.Attr["disk"] = pnd - pn
	a.Attr["cpu"] = a.WallUS - pnd

	groups := map[string][]interval{}
	for _, s := range t.Spans {
		if _, mark := s.attr("mark"); mark {
			continue
		}
		g := a.byGroup[s.Group()]
		if g == nil {
			g = &GroupStat{Group: s.Group()}
			a.byGroup[s.Group()] = g
		}
		self := t.Self(s)
		g.Count++
		g.TotalUS += s.DurUS
		g.SelfUS += self
		g.MaxUS = max(g.MaxUS, s.DurUS)
		groups[s.Group()] = append(groups[s.Group()], interval{s.StartUS, s.End()})
		if s.Kind != "http" && s.Kind != "command" {
			a.TopSelf = append(a.TopSelf, SpanSelf{Group: s.Group(), Detail: s.Detail, SelfUS: self, DurUS: s.DurUS})
		}
	}
	for name, g := range a.byGroup {
		g.CoveredUS = union(groups[name], 0, 1<<62)
		a.Groups = append(a.Groups, *g)
	}
	slices.SortFunc(a.Groups, func(x, y GroupStat) int { return cmp.Compare(y.CoveredUS, x.CoveredUS) })
	slices.SortFunc(a.TopSelf, func(x, y SpanSelf) int { return cmp.Compare(y.SelfUS, x.SelfUS) })
	if len(a.TopSelf) > 10 {
		a.TopSelf = a.TopSelf[:10]
	}

	a.hosts(t)
	a.serial(t, lo, hi)
	a.findings(t)
	return a
}

func percentile(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(p * float64(len(sorted)-1))
	return sorted[i]
}

// maxConcurrency is the most intervals overlapping at once.
func maxConcurrency(ivs []interval) int {
	type ev struct {
		at int64
		d  int
	}
	var evs []ev
	for _, iv := range ivs {
		evs = append(evs, ev{iv.a, 1}, ev{iv.b, -1})
	}
	slices.SortFunc(evs, func(x, y ev) int {
		if c := cmp.Compare(x.at, y.at); c != 0 {
			return c
		}
		return cmp.Compare(x.d, y.d) // ends first
	})
	n, best := 0, 0
	for _, e := range evs {
		n += e.d
		best = max(best, n)
	}
	return best
}

func (a *Analysis) hosts(t *Trace) {
	type acc struct {
		HostStat
		durs, ttfbs []int64
		ivs         []interval
	}
	hosts := map[string]*acc{}
	seen := map[string]*Duplicate{}
	for _, s := range t.Spans {
		if s.Kind != "http" {
			continue
		}
		host := s.str("host")
		h := hosts[host]
		if h == nil {
			h = &acc{HostStat: HostStat{Host: host}}
			hosts[host] = h
		}
		if s.Memo() {
			h.Memo++
			continue
		}
		h.Count++
		h.TotalUS += s.DurUS
		h.durs = append(h.durs, s.DurUS)
		if v, ok := s.attr("ttfb_us"); ok {
			h.ttfbs = append(h.ttfbs, int64(v))
		}
		if v, ok := s.attr("bytes"); ok {
			h.Bytes += int64(v)
		}
		if s.str("err") != "" {
			h.Errors++
		}
		h.ivs = append(h.ivs, interval{s.StartUS, s.End()})
		if s.Name == "GET" {
			key := s.Name + " " + s.Detail
			if v := s.str("range"); v != "" {
				key += " range=" + v
			}
			if v := s.str("accept"); v != "" {
				key += " accept=" + v
			}
			d := seen[key]
			if d == nil {
				d = &Duplicate{Request: key}
				seen[key] = d
			}
			d.Count++
			d.TotalUS += s.DurUS
		}
	}
	for _, h := range hosts {
		slices.Sort(h.durs)
		slices.Sort(h.ttfbs)
		h.P50US, h.P90US = percentile(h.durs, 0.5), percentile(h.durs, 0.9)
		if len(h.durs) > 0 {
			h.MaxUS = h.durs[len(h.durs)-1]
		}
		h.TTFB50US = percentile(h.ttfbs, 0.5)
		h.MaxConc = maxConcurrency(h.ivs)
		h.CoveredUS = union(h.ivs, 0, 1<<62)
		a.Hosts = append(a.Hosts, h.HostStat)
	}
	slices.SortFunc(a.Hosts, func(x, y HostStat) int { return cmp.Compare(y.TotalUS, x.TotalUS) })
	for _, d := range seen {
		if d.Count > 1 {
			a.Duplicates = append(a.Duplicates, *d)
		}
	}
	slices.SortFunc(a.Duplicates, func(x, y Duplicate) int { return cmp.Compare(y.TotalUS, x.TotalUS) })
}

// serial finds the stretches with one request in flight, joined across
// gaps shorter than serialGap.
func (a *Analysis) serial(t *Trace, lo, hi int64) {
	var reqs []*Span
	for _, s := range t.Spans {
		if s.Network() && s.End() > lo && s.StartUS < hi {
			reqs = append(reqs, s)
		}
	}
	type ev struct {
		at int64
		d  int
		s  *Span
	}
	var evs []ev
	for _, s := range reqs {
		evs = append(evs, ev{s.StartUS, 1, s}, ev{s.End(), -1, s})
	}
	slices.SortFunc(evs, func(x, y ev) int {
		if c := cmp.Compare(x.at, y.at); c != 0 {
			return c
		}
		return cmp.Compare(x.d, y.d)
	})
	var cur *Stretch
	var curSet map[*Span]bool
	n := 0
	var since, lastEnd int64
	flush := func() {
		if cur != nil && cur.DurUS > 0 {
			a.Serial = append(a.Serial, *cur)
			a.SerialUS += cur.DurUS
		}
		cur, curSet = nil, nil
	}
	var inFlight []*Span
	for _, e := range evs {
		// Close the interval [since, e.at) at the current count.
		if n == 1 && e.at > since {
			if cur == nil {
				cur, curSet = &Stretch{StartUS: since}, map[*Span]bool{}
			}
			cur.DurUS += e.at - since
			for _, s := range inFlight {
				if !curSet[s] {
					curSet[s] = true
					cur.Requests = append(cur.Requests, s.Name+" "+s.Detail)
				}
			}
		}
		if n == 0 && cur != nil && e.at-lastEnd > serialGap {
			flush()
		}
		if e.d > 0 {
			inFlight = append(inFlight, e.s)
		} else {
			inFlight = slices.DeleteFunc(inFlight, func(s *Span) bool { return s == e.s })
			lastEnd = e.at
		}
		n += e.d
		if n >= 2 {
			flush()
		}
		since = e.at
	}
	flush()
	slices.SortFunc(a.Serial, func(x, y Stretch) int { return cmp.Compare(y.DurUS, x.DurUS) })
}

func pct(part, whole int64) float64 {
	if whole <= 0 {
		return 0
	}
	return 100 * float64(part) / float64(whole)
}

// findings are the improvement candidates the numbers point at, largest
// first.
func (a *Analysis) findings(t *Trace) {
	add := func(format string, args ...any) { a.Findings = append(a.Findings, fmt.Sprintf(format, args...)) }
	if n := a.Stats["net.replay.miss"] + a.Stats["net.replay.blocked"]; n > 0 {
		add("replay: %d requests had no recording; record again (timing record) before trusting these numbers", n)
	}
	wall := a.WallUS
	net := a.Attr["network"]
	if pct(net, wall) >= 30 {
		add("network wait is %.0f%% of wall (%s)", pct(net, wall), ms(net))
	}
	if a.SerialUS > 0 && pct(a.SerialUS, wall) >= 15 {
		chains := 0
		for _, s := range a.Serial {
			if len(s.Requests) > 1 {
				chains++
			}
		}
		top := a.Serial[0]
		add("one request in flight for %s (%.0f%% of wall), %d stretches of chained requests; longest %s: %s",
			ms(a.SerialUS), pct(a.SerialUS, wall), chains, ms(top.DurUS), summarizeRequests(top.Requests, 4))
	}
	if len(a.Duplicates) > 0 {
		extra, total := 0, int64(0)
		for _, d := range a.Duplicates {
			extra += d.Count - 1
			total += d.TotalUS * int64(d.Count-1) / int64(d.Count)
		}
		add("%d URLs fetched over the network more than once without a memo hit (%d extra requests, about %s); first: %s ×%d",
			len(a.Duplicates), extra, ms(total), a.Duplicates[0].Request, a.Duplicates[0].Count)
	}
	for _, h := range a.Hosts {
		if h.Count >= 20 && h.MaxConc <= 4 {
			add("%s: %d requests, at most %d at once (covered %s, summed %s)", h.Host, h.Count, h.MaxConc, ms(h.CoveredUS), ms(h.TotalUS))
		}
		if h.Bytes >= 8<<20 {
			add("%s: %.1f MB downloaded in %d requests", h.Host, float64(h.Bytes)/(1<<20), h.Count)
		}
	}
	if cpu := a.Attr["cpu"]; pct(cpu, wall) >= 25 && cpu >= 20000 {
		var tops []string
		for _, s := range a.TopSelf {
			if len(tops) == 3 || s.SelfUS < 5000 {
				break
			}
			tops = append(tops, fmt.Sprintf("%s %s (%s self)", s.Group, shorten(s.Detail, 50), ms(s.SelfUS)))
		}
		line := fmt.Sprintf("no I/O in flight for %.0f%% of wall (%s)", pct(cpu, wall), ms(cpu))
		if len(tops) > 0 {
			line += "; most self time: " + strings.Join(tops, ", ")
		}
		add("%s", line)
	}
	if g := a.byGroup["phase/http.slot"]; g != nil && pct(g.CoveredUS, wall) >= 10 {
		add("requests waited for a free slot of their client's in-flight limit during %s (%.0f%% of wall; %s summed over %d requests)",
			ms(g.CoveredUS), pct(g.CoveredUS, wall), ms(g.TotalUS), g.Count)
	}
	if g := a.byGroup["phase/http.backoff"]; g != nil && g.TotalUS >= 10000 {
		add("retry backoff and rate-limit holds waited %s summed (%d waits)", ms(g.TotalUS), g.Count)
	}
	if g := a.byGroup["ecosystem/lookup"]; g != nil && g.SelfUS >= 50000 {
		add("lookups spend %s outside their requests and waits (parsing, other work) across %d lookups", ms(g.SelfUS), g.Count)
	}
	if p := a.Attr["process"]; p > 0 {
		add("subprocesses run for %s (%.0f%% of wall)", ms(p), pct(p, wall))
	}
	if a.StartupUS >= 20000 {
		add("%s pass before the command starts", ms(a.StartupUS))
	}
}

func summarizeRequests(reqs []string, n int) string {
	if len(reqs) <= n {
		return strings.Join(reqs, " → ")
	}
	return strings.Join(reqs[:n], " → ") + fmt.Sprintf(" → … (%d in all)", len(reqs))
}

func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	head := n / 2
	return s[:head] + "…" + s[len(s)-(n-head-1):]
}

func ms(us int64) string {
	switch {
	case us >= 10_000_000:
		return fmt.Sprintf("%.1fs", float64(us)/1e6)
	case us >= 1000:
		return fmt.Sprintf("%.0fms", float64(us)/1e3)
	default:
		return fmt.Sprintf("%.2fms", float64(us)/1e3)
	}
}
