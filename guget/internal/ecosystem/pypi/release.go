package pypi

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// timeNow is the clock relative upload limits are measured against; tests
// replace it.
var timeNow = time.Now

// uploadLimit is a release-age limit: uv's exclude-newer and
// exclude-newer-package, and pip's --uploaded-prior-to. A version counts
// only when one of its files was uploaded before the cutoff; a file the
// index gives no upload time is left out, as both tools leave it out.
type uploadLimit struct {
	cutoff time.Time
	// packages override cutoff by normalized name; a zero time exempts the
	// package (uv's exclude-newer-package = { name = false }).
	packages map[string]time.Time
	// text and texts are uv's settings as written, which uv.lock records.
	text  string
	texts map[string]string
}

// cutoffFor is the cutoff that applies to name, or zero when none does.
func (l uploadLimit) cutoffFor(name string) time.Time {
	if t, ok := l.packages[normalize(name)]; ok {
		return t
	}
	return l.cutoff
}

// uploadedBefore reports which versions of page had a file uploaded before
// cutoff. A version the page lists without files does not count.
func uploadedBefore(page *projectPage, cutoff time.Time) func(Version) bool {
	ok := map[string]bool{}
	for _, f := range page.files {
		if !f.uploaded.IsZero() && f.uploaded.Before(cutoff) {
			ok[f.version] = true
		}
	}
	return func(v Version) bool { return ok[v.String()] }
}

var (
	isoDuration      = regexp.MustCompile(`^P(?:(\d+)W)?(?:(\d+)D)?(?:T(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?)?$`)
	friendlyDuration = regexp.MustCompile(`(\d+)\s*([a-z]+)`)
)

// parseUVCutoff reads an exclude-newer value the way uv does: an RFC 3339
// timestamp, a local date, a "friendly" duration ("1 week", "30 days",
// "24 hours"), or an ISO 8601 duration ("P7D", "PT24H"), the last two
// counted back from now with 24-hour days. Months and years are refused,
// as uv refuses them. ok is false for anything else.
// https://docs.astral.sh/uv/reference/settings/#exclude-newer
func parseUVCutoff(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(s)
	// uv takes a date as the whole day: files up to the next local
	// midnight count.
	if d, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return d.AddDate(0, 0, 1), true
	}
	if t, ok := parseTimestamp(s); ok {
		return t, true
	}
	if d, ok := parseDuration(s); ok {
		return now.Add(-d), true
	}
	return time.Time{}, false
}

// parsePipCutoff reads pip's --uploaded-prior-to: an ISO 8601 date or
// datetime, read in local time when it has no offset, or P<n>D.
// https://pip.pypa.io/en/stable/cli/pip_install/#cmdoption-uploaded-prior-to
func parsePipCutoff(s string, now time.Time) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if m := regexp.MustCompile(`^P(\d+)D$`).FindStringSubmatch(s); m != nil {
		days, err := strconv.Atoi(m[1])
		if err != nil {
			return time.Time{}, false
		}
		return now.Add(-time.Duration(days) * 24 * time.Hour), true
	}
	return parseTimestamp(s)
}

// parseTimestamp reads an RFC 3339 timestamp, a datetime without an offset
// (local time), or a date (local midnight).
func parseTimestamp(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z07:00", "2006-01-02 15:04:05Z07:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// parseDuration reads a friendly or ISO 8601 duration in seconds, minutes,
// hours, days, or weeks.
func parseDuration(s string) (time.Duration, bool) {
	upper := strings.ToUpper(s)
	if m := isoDuration.FindStringSubmatch(upper); m != nil && upper != "P" && upper != "PT" {
		var d time.Duration
		for i, unit := range []time.Duration{7 * 24 * time.Hour, 24 * time.Hour, time.Hour, time.Minute} {
			if m[i+1] != "" {
				n, err := strconv.Atoi(m[i+1])
				if err != nil {
					return 0, false
				}
				d += time.Duration(n) * unit
			}
		}
		if m[5] != "" {
			f, err := strconv.ParseFloat(m[5], 64)
			if err != nil {
				return 0, false
			}
			d += time.Duration(f * float64(time.Second))
		}
		return d, true
	}
	lower := strings.ToLower(s)
	matches := friendlyDuration.FindAllStringSubmatchIndex(lower, -1)
	if len(matches) == 0 {
		return 0, false
	}
	// Every character must belong to a "<n> <unit>" pair, separated by
	// spaces or commas.
	rest := friendlyDuration.ReplaceAllString(lower, "")
	if strings.Trim(rest, " ,") != "" {
		return 0, false
	}
	var d time.Duration
	for _, m := range matches {
		n, err := strconv.Atoi(lower[m[2]:m[3]])
		if err != nil {
			return 0, false
		}
		var unit time.Duration
		switch lower[m[4]:m[5]] {
		case "s", "sec", "secs", "second", "seconds":
			unit = time.Second
		case "m", "min", "mins", "minute", "minutes":
			unit = time.Minute
		case "h", "hr", "hrs", "hour", "hours":
			unit = time.Hour
		case "d", "day", "days":
			unit = 24 * time.Hour
		case "w", "week", "weeks":
			unit = 7 * 24 * time.Hour
		default:
			return 0, false
		}
		d += time.Duration(n) * unit
	}
	return d, true
}
