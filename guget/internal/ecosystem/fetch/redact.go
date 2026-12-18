package fetch

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/nulifyer/guget/internal/logging"
)

// redacted replaces a secret in a message.
const redacted = logging.Redacted

func sensitiveParam(name string) bool { return logging.SensitiveParam(name) }

// Redact returns raw without credentials: user:pass@ is dropped, since a
// registry's user name is often a token, and the value of every query
// parameter whose name looks like a secret becomes *** as everywhere in
// Guget (logging.RedactURL).
func Redact(raw string) string { return logging.RedactURL(stripUserInfo(raw)) }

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
