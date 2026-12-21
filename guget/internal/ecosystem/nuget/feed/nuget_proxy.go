package feed

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"

	nugetconfig "github.com/nulifyer/guget/internal/ecosystem/nuget/config"
	"github.com/nulifyer/guget/internal/logging"
)

// proxyTransports shares one transport per NuGet.Config proxy, so sources
// behind the same proxy reuse connections as they do without one.
var proxyTransports sync.Map // nugetconfig.Proxy → http.RoundTripper

// idleConnsPerHost is how many idle connections a transport keeps per
// host. A lockfile write asks a feed for dozens of packages at once;
// with the default of 2, the connections past it close after one request
// and the next ones pay a TLS handshake each.
const idleConnsPerHost = 64

// direct holds the transport of sources without a NuGet.Config proxy:
// a clone of http.DefaultTransport, which takes the proxy from
// HTTP_PROXY, HTTPS_PROXY, and NO_PROXY, keeping idleConnsPerHost. It is
// cloned again when http.DefaultTransport is replaced.
var direct struct {
	sync.Mutex
	base, transport http.RoundTripper
}

func directTransport() http.RoundTripper {
	base := http.DefaultTransport
	t, ok := base.(*http.Transport)
	if !ok {
		return base
	}
	direct.Lock()
	defer direct.Unlock()
	if direct.base != base {
		clone := t.Clone()
		clone.MaxIdleConnsPerHost = idleConnsPerHost
		direct.base, direct.transport = base, clone
	}
	return direct.transport
}

// sourceTransport returns the base transport for a source. Without a
// NuGet.Config proxy it is directTransport. With one, every request goes
// through it unless no_proxy bypasses the host, as in NuGet's WebProxy.
func sourceTransport(proxy nugetconfig.Proxy) http.RoundTripper {
	if proxy.URL == "" {
		return directTransport()
	}
	if cached, ok := proxyTransports.Load(proxy); ok {
		return cached.(http.RoundTripper)
	}
	choose, err := nugetProxyFunc(proxy)
	if err != nil {
		logging.Warn("NuGet.Config http_proxy is not a valid URL; using the environment's proxy: %v", err)
		return directTransport()
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = idleConnsPerHost
	transport.Proxy = choose
	actual, _ := proxyTransports.LoadOrStore(proxy, http.RoundTripper(transport))
	return actual.(http.RoundTripper)
}

// nugetProxyFunc follows NuGet's WebProxy: an address without a scheme is
// http, and each no_proxy entry is a wildcard (* and ?) matched without case
// anywhere in the request's scheme://host[:port], the port only when it is
// not the scheme's default.
func nugetProxyFunc(proxy nugetconfig.Proxy) (func(*http.Request) (*url.URL, error), error) {
	address := proxy.URL
	if !strings.Contains(address, "://") {
		address = "http://" + address
	}
	proxyURL, err := url.Parse(address)
	if err != nil {
		return nil, err
	}
	if proxy.Username != "" {
		logging.RegisterSecret(proxy.Password)
		proxyURL.User = url.UserPassword(proxy.Username, proxy.Password)
	}
	var bypass []*regexp.Regexp
	for _, entry := range strings.Split(proxy.Bypass, ",") {
		if entry == "" {
			continue
		}
		pattern := strings.NewReplacer(`\*`, ".*?", `\?`, ".").Replace(regexp.QuoteMeta(entry))
		if compiled, err := regexp.Compile("(?i)" + pattern); err == nil {
			bypass = append(bypass, compiled)
		}
	}
	return func(request *http.Request) (*url.URL, error) {
		target := request.URL.Scheme + "://" + request.URL.Hostname()
		if port := request.URL.Port(); port != "" && !(request.URL.Scheme == "http" && port == "80" || request.URL.Scheme == "https" && port == "443") {
			target += ":" + port
		}
		for _, pattern := range bypass {
			if pattern.MatchString(target) {
				return nil, nil
			}
		}
		return proxyURL, nil
	}, nil
}
