package logging

import (
	"net/url"
	"strings"
)

// redactedSecret replaces every secret Guget hides: URL userinfo, the value
// of a secret-looking parameter, an Authorization value, a registered secret.
const redactedSecret = "***"

// Redacted is the text that stands in for a hidden secret.
const Redacted = redactedSecret

// sensitiveParams are substrings of parameter names whose values are secrets:
// ?token=, ?access_token=, ?api_key=, ?sig=, ?password=, X-Amz-Credential=.
var sensitiveParams = []string{"token", "key", "secret", "pass", "pwd", "auth", "sig", "cred", "session"}

// SensitiveParam reports whether a query or key=value parameter named name
// carries a secret. Percent-encoded names are decoded first.
func SensitiveParam(name string) bool {
	if decoded, err := url.QueryUnescape(name); err == nil {
		name = decoded
	}
	name = strings.ToLower(name)
	for _, s := range sensitiveParams {
		if strings.Contains(name, s) {
			return true
		}
	}
	return false
}

// RedactURL hides the secrets of one URL: https://user:pass@host becomes
// https://user:***@host, and ?token=abc becomes ?token=***. A userinfo
// without a password is redacted entirely, because feeds commonly accept an
// access token in the username position. Every other character is kept. A
// value net/url cannot parse is redacted as free text.
func RedactURL(raw string) string {
	return redactQuery(redactURLUserinfo(raw), false)
}

func redactURLUserinfo(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.User == nil || !strings.HasPrefix(raw[len(u.Scheme):], "://") {
		return redactUserinfoText(raw)
	}
	start := len(u.Scheme) + len("://")
	end := start + authorityLength(raw[start:], false)
	at := strings.LastIndexByte(raw[start:end], '@')
	if at < 0 {
		return redactUserinfoText(raw)
	}
	_, hasPassword := u.User.Password()
	return raw[:start] + redactUserinfo(raw[start:start+at], hasPassword && u.User.Username() != "") + raw[start+at:]
}

// RedactCredentials hides the secrets in free text, such as an error
// message: the userinfo of every URL and the value of every secret-looking
// parameter (see SensitiveParam), in a query or written as name=value. The
// rest of the text is kept as written. This is Guget's one redaction policy:
// source lists, JSON output, status lines and the log all use it.
func RedactCredentials(text string) string {
	return redactQuery(redactUserinfoText(text), true)
}

// redactUserinfoText redacts the userinfo of every URL found in free text.
// A URL's authority runs from "scheme://" to the first '/', '?', '#', or
// whitespace, and its userinfo is everything before the last '@' in it, so
// any character other than those may appear in a user name or password,
// quotes included.
func redactUserinfoText(text string) string {
	if !strings.Contains(text, "@") || !strings.Contains(text, "://") {
		return text
	}
	var b strings.Builder
	done := 0
	for search := 0; ; {
		found := strings.Index(text[search:], "://")
		if found < 0 {
			break
		}
		separator := search + found
		start := separator + len("://")
		search = start
		if !hasScheme(text[:separator]) {
			continue
		}
		end := start + authorityLength(text[start:], true)
		at := strings.LastIndexByte(text[start:end], '@')
		if at < 0 {
			search = end
			continue
		}
		userinfo := text[start : start+at]
		user, _, hasPassword := strings.Cut(userinfo, ":")
		b.WriteString(text[done:start])
		b.WriteString(redactUserinfo(userinfo, hasPassword && user != ""))
		done = start + at
		search = end
	}
	b.WriteString(text[done:])
	return b.String()
}

// authorityLength returns the length of the URL authority at the start of s:
// up to the first '/', '?', or '#', and in free text also whitespace.
func authorityLength(s string, freeText bool) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '/', '?', '#':
			return i
		case ' ', '\t', '\n', '\r', '\f', '\v':
			if freeText {
				return i
			}
		}
	}
	return len(s)
}

// hasScheme reports whether before ends with a URL scheme: a letter
// followed by letters, digits, '+', '-', or '.'.
func hasScheme(before string) bool {
	i := len(before)
	for i > 0 && isSchemeByte(before[i-1]) {
		i--
	}
	for ; i < len(before); i++ {
		if c := before[i]; c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
			return true
		}
	}
	return false
}

func isSchemeByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'
}

// redactUserinfo keeps the user name of a user:password pair and hides the
// password; any other userinfo, a token in the user name position, is hidden
// entirely.
func redactUserinfo(userinfo string, keepUser bool) string {
	if keepUser {
		user, _, _ := strings.Cut(userinfo, ":")
		return user + ":" + redactedSecret
	}
	return redactedSecret
}

// redactQuery replaces the value of every name=value parameter whose name
// looks like a secret. In a URL (freeText false) a parameter starts after
// '?' or '&' and its value runs to the next '&' or '#'. In free text a
// parameter may also start after whitespace or punctuation, its value also
// ends at whitespace or a quote, and trailing punctuation such as "):" stays
// visible, so the text around a URL is kept.
func redactQuery(text string, freeText bool) string {
	if !strings.Contains(text, "=") {
		return text
	}
	var b strings.Builder
	done := 0
	for i := 0; i < len(text); {
		eq := strings.IndexByte(text[i:], '=')
		if eq < 0 {
			break
		}
		eq += i
		start := eq
		for start > 0 && isParamNameByte(text[start-1]) {
			start--
		}
		i = eq + 1
		if start == eq || !paramStart(text, start, freeText) || !SensitiveParam(text[start:eq]) {
			continue
		}
		end := eq + 1
		for end < len(text) && !valueEnds(text[end], freeText) {
			end++
		}
		if freeText {
			for end > eq+1 && strings.IndexByte(")]}>,;:.!", text[end-1]) >= 0 {
				end--
			}
		}
		if end == eq+1 || text[eq+1:end] == redactedSecret {
			continue
		}
		b.WriteString(text[done : eq+1])
		b.WriteString(redactedSecret)
		done, i = end, end
	}
	if done == 0 {
		return text
	}
	b.WriteString(text[done:])
	return b.String()
}

// paramStart reports whether a parameter name may start at text[start]: after
// '?' or '&', and in free text also at the start or after a space, quote,
// bracket, ',' or ';'.
func paramStart(text string, start int, freeText bool) bool {
	if start == 0 {
		return freeText
	}
	c := text[start-1]
	if c == '?' || c == '&' {
		return true
	}
	return freeText && strings.IndexByte(" \t\n\r\"'`([{,;", c) >= 0
}

func isParamNameByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == '%' || c == '[' || c == ']'
}

func valueEnds(c byte, freeText bool) bool {
	switch c {
	case '&', '#':
		return true
	case ' ', '\t', '\n', '\r', '\f', '\v', '"', '\'', '`', '<', '>', '\\':
		// A backslash ends a value in free text so a JSON escape such as
		// \" stays whole.
		return freeText
	}
	return false
}
