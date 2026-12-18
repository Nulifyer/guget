package logging

import (
	"strings"
	"testing"
)

func TestRedactURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://user:secret@feed.example/v3/index.json": "https://user:***@feed.example/v3/index.json",
		"https://token@feed.example/index.json":          "https://***@feed.example/index.json",
		"https://u:p@ss@feed.example/index.json":         "https://u:***@feed.example/index.json",
		"https://feed.example/index.json":                "https://feed.example/index.json",
		"https://feed.example/path@v2/index.json":        "https://feed.example/path@v2/index.json",
		`Get "https://a:b@x.test/q": dial failed`:        `Get "https://a:***@x.test/q": dial failed`,
		`/local/feed`:                    `/local/feed`,
		"https://user:pa'ss@host/":       "https://user:***@host/",
		"https://tok'secret@host/":       "https://***@host/",
		"https://:secret@host/":          "https://***@host/",
		"https://@host/":                 "https://***@host/",
		"https://user:secret@host":       "https://user:***@host",
		"https://user:secret@host?x=1":   "https://user:***@host?x=1",
		"HTTPS://user:secret@host/":      "HTTPS://user:***@host/",
		"git+ssh://user:secret@host/":    "git+ssh://user:***@host/",
		"https://user%3Asecret@host/":    "https://***@host/",
		"https://host/?next=https://a@b": "https://host/?next=https://***@b",
		"no scheme ://user:secret@host":  "no scheme ://user:secret@host",
	} {
		if got := RedactCredentials(raw); got != want {
			t.Errorf("RedactCredentials(%q) = %q, want %q", raw, got, want)
		}
		if strings.Contains(raw, " ") {
			continue
		}
		if got := RedactURL(raw); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", raw, got, want)
		}
	}
}

// TestRedactURLHidesEveryUserinfoCharacter covers the RFC 3986 userinfo
// characters: unreserved, percent-encoded, sub-delims, and ':' and '@' in
// the password, plus characters a hand-written URL may carry anyway.
func TestRedactURLHidesEveryUserinfoCharacter(t *testing.T) {
	characters := []string{"-", ".", "_", "~", "%20", "%40", "!", "$", "&", "'", "(", ")", "*", "+", ",", ";", "=", `"`, "<", ">", "[", "]", "{", "}", "|", "\\", "^", "`", "é"}
	for _, c := range characters {
		secret := "pa" + c + "ss"
		for _, test := range []struct{ raw, want string }{
			{"https://us" + c + "er:" + secret + "@host.test/index.json", "https://us" + c + "er:***@host.test/index.json"},
			{"https://us" + c + "er:" + secret + ":" + secret + "@host.test/index.json", "https://us" + c + "er:***@host.test/index.json"},
			{"https://us" + c + "er:" + secret + "@" + secret + "@host.test/index.json", "https://us" + c + "er:***@host.test/index.json"},
			{"https://to" + c + secret + "@host.test/index.json", "https://***@host.test/index.json"},
		} {
			if got := RedactURL(test.raw); got != test.want {
				t.Errorf("RedactURL(%q) = %q, want %q", test.raw, got, test.want)
			}
			for _, text := range []string{
				`Get "` + test.raw + `": dial tcp: refused`,
				`source '` + test.raw + `' failed`,
				"(" + test.raw + ")\nnext line",
				test.raw + "\tcolumn",
			} {
				got := RedactCredentials(text)
				if strings.Contains(got, secret) || !strings.Contains(got, test.want) {
					t.Errorf("RedactCredentials(%q) = %q, want it to contain %q", text, got, test.want)
				}
			}
		}
	}
}

func TestRedactHidesSecretParametersAndKeepsTheRest(t *testing.T) {
	for raw, want := range map[string]string{
		"http://127.0.0.1:8080/500/?token=QTOKENX/":           "http://127.0.0.1:8080/500/?token=***",
		"https://pypi.example/simple/?api_key=PIPQK&page=2":   "https://pypi.example/simple/?api_key=***&page=2",
		"https://alice:pw@h.example/?token=QTOKENX/":          "https://alice:***@h.example/?token=***",
		"https://h.example/f?X-Amz-Credential=a%2Fb&x=1#frag": "https://h.example/f?X-Amz-Credential=***&x=1#frag",
		"https://h.example/f?token=":                          "https://h.example/f?token=",
		"https://h.example/f?page=2":                          "https://h.example/f?page=2",
		"https://h.example/f?token=***":                       "https://h.example/f?token=***",
		"https://h.example/a=b/token=c":                       "https://h.example/a=b/token=c",
	} {
		if got := RedactURL(raw); got != want {
			t.Errorf("RedactURL(%q) = %q, want %q", raw, got, want)
		}
	}
	for text, want := range map[string]string{
		`t: http://alice:pw@127.0.0.1:9/?token=QTOKENX/ has no search`: `t: http://alice:***@127.0.0.1:9/?token=*** has no search`,
		`GET http://h.test/500/?token=QTOKENX/): 500`:                  `GET http://h.test/500/?token=***): 500`,
		`Get "https://h.test/?api_key=K&x=1": EOF`:                     `Get "https://h.test/?api_key=***&x=1": EOF`,
		"token=abc on stderr":                                          "token=*** on stderr",
		"Password=hunter2; Server=db":                                  "Password=***; Server=db",
		"--api-key=K1 --verbose":                                       "--api-key=*** --verbose",
		`{"source": "https://h.test/?token=a\"b"}`:                     `{"source": "https://h.test/?token=***\"b"}`,
		"TargetFramework=net8.0":                                       "TargetFramework=net8.0",
	} {
		if got := RedactCredentials(text); got != want {
			t.Errorf("RedactCredentials(%q) = %q, want %q", text, got, want)
		}
		if got := RedactMessage(text); got != want {
			t.Errorf("RedactMessage(%q) = %q, want %q", text, got, want)
		}
	}
}
