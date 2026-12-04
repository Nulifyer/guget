package fetch

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
)

// redacted replaces a secret in a URL.
const redacted = "REDACTED"

// sensitiveParams are substrings of query parameter names whose values are
// treated as secrets: ?token=, ?access_token=, ?api_key=, ?sig=, ?password=.
var sensitiveParams = []string{"token", "key", "secret", "pass", "pwd", "auth", "sig", "cred", "session"}

func sensitiveParam(name string) bool {
	name = strings.ToLower(name)
	for _, s := range sensitiveParams {
		if strings.Contains(name, s) {
			return true
		}
	}
	return false
}

// Redact returns raw without credentials: user:pass@ is dropped and the
// value of every query parameter whose name looks like a secret is replaced.
// A string that does not parse as a URL is still stripped of user info.
func Redact(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		// Not an absolute URL: return it as written, minus secrets.
		return redactQuery(stripUserInfo(raw))
	}
	u.User = nil
	u.RawQuery = redactRawQuery(u.RawQuery)
	if u.RawQuery == "" {
		u.ForceQuery = false
	}
	return u.String()
}

// stripUserInfo drops what lies between "://" and the last @ of the
// authority, for strings url.Parse rejects.
func stripUserInfo(raw string) string {
	scheme := strings.Index(raw, "://")
	if scheme < 0 {
		return raw
	}
	rest := raw[scheme+3:]
	end := strings.IndexAny(rest, "/?#")
	if end < 0 {
		end = len(rest)
	}
	if at := strings.LastIndexByte(rest[:end], '@'); at >= 0 {
		return raw[:scheme+3] + rest[at+1:]
	}
	return raw
}

// redactQuery replaces sensitive values in the query part of a URL string
// url.Parse rejects.
func redactQuery(s string) string {
	i := strings.IndexByte(s, '?')
	if i < 0 {
		return s
	}
	query, fragment := s[i+1:], ""
	if j := strings.IndexByte(query, '#'); j >= 0 {
		query, fragment = query[:j], query[j:]
	}
	return s[:i+1] + redactRawQuery(query) + fragment
}

// redactRawQuery replaces sensitive values in a raw query string, keeping
// parameter order and encoding.
func redactRawQuery(query string) string {
	if query == "" {
		return ""
	}
	parts := strings.Split(query, "&")
	for i, part := range parts {
		name, _, hasValue := strings.Cut(part, "=")
		if decoded, err := url.QueryUnescape(name); err == nil {
			name = decoded
		}
		if hasValue && sensitiveParam(name) {
			parts[i] = part[:strings.IndexByte(part, '=')+1] + redacted
		}
	}
	return strings.Join(parts, "&")
}

// Host is the host[:port] of raw for messages, or raw redacted when it has
// none.
func Host(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return Redact(raw)
}

// scrub removes from a message every secret r carries, in case a transport
// error repeats part of the URL or a header.
func scrub(msg string, r Request) string {
	var secrets []string
	if r.URL != "" {
		secrets = append(secrets, r.URL)
	}
	if u, err := url.Parse(r.URL); err == nil {
		if u.User != nil {
			secrets = append(secrets, u.User.String()+"@")
			if pass, ok := u.User.Password(); ok && pass != "" {
				secrets = append(secrets, pass)
			}
		}
		for name, values := range u.Query() {
			if sensitiveParam(name) {
				for _, v := range values {
					if v != "" {
						secrets = append(secrets, v)
					}
				}
			}
		}
	}
	if r.Auth != "" {
		secrets = append(secrets, r.Auth)
		if _, token, ok := strings.Cut(r.Auth, " "); ok && token != "" {
			secrets = append(secrets, token)
		}
	}
	for _, s := range secrets {
		replacement := redacted
		if s == r.URL {
			replacement = Redact(r.URL)
		}
		msg = strings.ReplaceAll(msg, s, replacement)
	}
	return msg
}

// keySalt makes credential identities differ between processes, so a cache
// key reveals nothing about the credential behind it.
var keySalt = func() []byte {
	b := make([]byte, 32)
	rand.Read(b)
	return b
}()

// CredentialID identifies the credentials a URL and an Authorization value
// carry without containing them: a salted digest, or "" when there are none.
func CredentialID(rawURL, auth string) string {
	var parts []string
	if u, err := url.Parse(rawURL); err == nil {
		if u.User != nil {
			parts = append(parts, "user="+u.User.String())
		}
		for name, values := range u.Query() {
			if sensitiveParam(name) {
				parts = append(parts, name+"="+strings.Join(values, ","))
			}
		}
	} else if stripped := stripUserInfo(rawURL); stripped != rawURL {
		parts = append(parts, "raw="+rawURL)
	}
	if auth != "" {
		parts = append(parts, "auth="+auth)
	}
	if len(parts) == 0 {
		return ""
	}
	mac := hmac.New(sha256.New, keySalt)
	for _, p := range parts {
		mac.Write([]byte(p))
		mac.Write([]byte{0})
	}
	return hex.EncodeToString(mac.Sum(nil)[:12])
}

// Key is the cache key for r: its method, redacted URL, Accept header, and
// the identity of its credentials. Two requests that differ only in their
// credentials get different keys, and no key contains a credential.
func Key(r Request) string {
	key := r.method() + " " + Redact(r.URL)
	if accept := r.Header.Get("Accept"); accept != "" {
		key += " accept=" + accept
	}
	if id := CredentialID(r.URL, r.Auth); id != "" {
		key += " cred=" + id
	}
	return key
}
