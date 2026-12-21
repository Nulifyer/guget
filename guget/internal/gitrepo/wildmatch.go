package gitrepo

import "strings"

const (
	wmMatch = iota
	wmNoMatch
	wmAbortAll
	wmAbortToStarStar
)

// wildmatch follows git's wildmatch for patterns without bracket
// expressions; callers leave those to git. pathname is WM_PATHNAME, where
// "*" and "?" stop at "/" and "**/" spans directories; fold is WM_CASEFOLD.
func wildmatch(pattern, text string, pathname, fold bool) bool {
	return dowild(pattern, 0, text, pathname, fold) == wmMatch
}

func isGlobSpecial(c byte) bool {
	return c == '*' || c == '?' || c == '[' || c == '\\'
}

func dowild(pattern string, p int, text string, pathname, fold bool) int {
	at := func(s string, i int) byte {
		if i < len(s) {
			return s[i]
		}
		return 0
	}
	start, t := p, 0
	for ; at(pattern, p) != 0; t, p = t+1, p+1 {
		pc := at(pattern, p)
		tc := at(text, t)
		if tc == 0 && pc != '*' {
			return wmAbortAll
		}
		if fold {
			tc, pc = toLower(tc), toLower(pc)
		}
		switch pc {
		case '\\':
			p++
			pc = at(pattern, p)
			if tc != pc {
				return wmNoMatch
			}
			continue
		default:
			if tc != pc {
				return wmNoMatch
			}
			continue
		case '?':
			if pathname && tc == '/' {
				return wmNoMatch
			}
			continue
		case '*':
			matchSlash := !pathname
			p++
			if at(pattern, p) == '*' {
				prev := p
				for p++; at(pattern, p) == '*'; p++ {
				}
				if !pathname {
					matchSlash = true
				} else if (prev-start < 2 || pattern[prev-2] == '/') &&
					(at(pattern, p) == 0 || at(pattern, p) == '/' || at(pattern, p) == '\\' && at(pattern, p+1) == '/') {
					if at(pattern, p) == '/' && dowild(pattern, p+1, text[t:], pathname, fold) == wmMatch {
						return wmMatch
					}
					matchSlash = true
				} else {
					matchSlash = false
				}
			}
			if at(pattern, p) == 0 {
				if !matchSlash && strings.IndexByte(text[t:], '/') >= 0 {
					return wmNoMatch
				}
				return wmMatch
			} else if !matchSlash && at(pattern, p) == '/' {
				slash := strings.IndexByte(text[t:], '/')
				if slash < 0 {
					return wmNoMatch
				}
				t += slash
				// The loop step consumes the slash in both strings.
				continue
			}
			for {
				if tc == 0 {
					break
				}
				if next := at(pattern, p); !isGlobSpecial(next) {
					if fold {
						next = toLower(next)
					}
					for {
						tc = at(text, t)
						if tc == 0 || !matchSlash && tc == '/' {
							break
						}
						if fold {
							tc = toLower(tc)
						}
						if tc == next {
							break
						}
						t++
					}
					if tc != next {
						if matchSlash {
							return wmAbortAll
						}
						return wmAbortToStarStar
					}
				}
				if matched := dowild(pattern, p, text[t:], pathname, fold); matched != wmNoMatch {
					if !matchSlash || matched != wmAbortToStarStar {
						return matched
					}
				} else if !matchSlash && tc == '/' {
					return wmAbortToStarStar
				}
				t++
				tc = at(text, t)
			}
			return wmAbortAll
		}
	}
	if t < len(text) {
		return wmNoMatch
	}
	return wmMatch
}
