package npm

import "strings"

// localeCompare orders a and b as JavaScript's a.localeCompare(b, "en")
// does for the ASCII characters of package names, which is how npm sorts a
// dependency section: ICU's root collation, where punctuation sorts before
// digits and digits before letters, letters compare without case first,
// and lowercase sorts before uppercase only when nothing else differs.
// Characters outside ASCII sort after it, by code point.
func localeCompare(a, b string) int {
	if c := compareWeights(a, b, primaryWeight); c != 0 {
		return c
	}
	if c := compareWeights(a, b, caseWeight); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// icuPunctuation is ICU's root order of ASCII punctuation and symbols.
const icuPunctuation = "_-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$"

func primaryWeight(r rune) int {
	switch {
	case r <= ' ':
		return int(r)
	case strings.ContainsRune(icuPunctuation, r):
		return 100 + strings.IndexRune(icuPunctuation, r)
	case r >= '0' && r <= '9':
		return 200 + int(r-'0')
	case r >= 'a' && r <= 'z':
		return 300 + int(r-'a')
	case r >= 'A' && r <= 'Z':
		return 300 + int(r-'A')
	}
	return 1000 + int(r)
}

func caseWeight(r rune) int {
	if r >= 'A' && r <= 'Z' {
		return 1
	}
	return 0
}

func compareWeights(a, b string, weight func(rune) int) int {
	ra, rb := []rune(a), []rune(b)
	for i := 0; i < len(ra) && i < len(rb); i++ {
		if wa, wb := weight(ra[i]), weight(rb[i]); wa != wb {
			if wa < wb {
				return -1
			}
			return 1
		}
	}
	switch {
	case len(ra) < len(rb):
		return -1
	case len(ra) > len(rb):
		return 1
	}
	return 0
}
