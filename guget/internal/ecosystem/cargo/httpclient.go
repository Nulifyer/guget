package cargo

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// clientFor is the client for requests Cargo would send under cfg: through
// http.proxy (or CARGO_HTTP_PROXY), trusting the certificates in
// http.cainfo (or CARGO_HTTP_CAINFO) instead of the system's, as libcurl's
// CAINFO does. It is nil when neither is set, and the adapter's own client,
// which follows the usual proxy environment variables, is used.
func (a *Adapter) clientFor(cfg cargoConfig) *fetch.Client {
	if cfg.proxy == nil && cfg.cainfo == "" {
		return nil
	}
	key := cfg.cainfo + "\x00"
	if cfg.proxy != nil {
		key += "proxy=" + *cfg.proxy
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.clients[key]; ok {
		return c
	}
	c := fetch.New(fetch.Options{HTTP: a.httpDoer(cfg)})
	a.clients[key] = c
	return c
}

// httpDoer builds the HTTP client for cfg's settings. A setting guget cannot
// use fails every request with the reason, as Cargo would fail.
func (a *Adapter) httpDoer(cfg cargoConfig) ecosystem.HTTPDoer {
	var base *http.Transport
	switch h := a.baseHTTP.(type) {
	case nil:
		base = http.DefaultTransport.(*http.Transport).Clone()
	case *http.Client:
		t, ok := h.Transport.(*http.Transport)
		if h.Transport == nil {
			t, ok = http.DefaultTransport.(*http.Transport), true
		}
		if !ok {
			return a.baseHTTP // a test's own transport
		}
		base = t.Clone()
	default:
		return a.baseHTTP
	}
	if cfg.cainfo != "" {
		pool, err := readCAInfo(cfg.cainfo)
		if err != nil {
			return failing{err}
		}
		if base.TLSClientConfig == nil {
			base.TLSClientConfig = &tls.Config{}
		}
		base.TLSClientConfig.RootCAs = pool
	}
	if cfg.proxy != nil {
		proxy, err := proxyURL(*cfg.proxy)
		if err != nil {
			return failing{err}
		}
		if proxy == nil {
			base.Proxy = nil // an empty http.proxy turns proxies off
		} else {
			base.Proxy = http.ProxyURL(proxy)
		}
	}
	return &http.Client{Transport: base}
}

// httpWarning describes an http.cainfo or http.proxy guget cannot use, or
// is empty.
func httpWarning(cfg cargoConfig) string {
	if cfg.cainfo != "" {
		if _, err := readCAInfo(cfg.cainfo); err != nil {
			return err.Error() + "; requests to registries fail until it is fixed"
		}
	}
	if cfg.proxy != nil {
		if _, err := proxyURL(*cfg.proxy); err != nil {
			return err.Error() + "; requests to registries fail until it is fixed"
		}
	}
	return ""
}

// failing is a client whose every request fails with err.
type failing struct{ err error }

func (f failing) Do(*http.Request) (*http.Response, error) { return nil, f.err }

// readCAInfo reads a PEM bundle of trusted certificates.
func readCAInfo(path string) (*x509.CertPool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("couldn't read http.cainfo %s", path)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("http.cainfo %s holds no PEM certificates", path)
	}
	return pool, nil
}

// proxyURL reads http.proxy in libcurl's form, [protocol://]host[:port],
// where no protocol means http. An empty value means no proxy.
func proxyURL(s string) (*url.URL, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return nil, errors.New("http.proxy is not a proxy address")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	}
	return nil, fmt.Errorf("guget cannot use a %s proxy from http.proxy", u.Scheme)
}
