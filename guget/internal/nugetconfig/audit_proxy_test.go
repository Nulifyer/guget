package nugetconfig

import (
	"path/filepath"
	"strings"
	"testing"
)

func auditSources(entries ...string) string {
	return "<auditSources>" + strings.Join(entries, "") + "</auditSources>"
}

func TestLoadAuditSourcesMergeLikePackageSources(t *testing.T) {
	f := newFixture(t)
	f.write(f.userConfig(), auditSources(add("user-audit", "https://user.test/index.json")))
	f.write(filepath.Join(f.repo, "nuget.config"),
		sources("<clear/>", add("feed", "https://feed.test/index.json"))+
			auditSources(add("nuget.org", "https://data.nuget.org/v3/index.json"), add("off", "https://off.test/index.json"), add("private", "https://audit.test/index.json"))+
			"<disabledPackageSources>"+add("off", "true")+"</disabledPackageSources>"+
			credentials("private", add("Username", "u"), add("ClearTextPassword", "p")))

	settings := f.load()
	var got []string
	for _, source := range settings.AuditSources {
		got = append(got, source.Name)
	}
	if strings.Join(got, ",") != "nuget.org,private,user-audit" {
		t.Fatalf("audit sources = %v; want the enabled ones closest first", got)
	}
	if private := settings.AuditSources[1]; private.Username != "u" || private.Password != "p" {
		t.Fatalf("audit source credentials = %+v; want those of <packageSourceCredentials>", private)
	}
	if names := sourceNames(settings); strings.Join(names, ",") != "feed" {
		t.Fatalf("package sources = %v; audit sources must not become package sources", names)
	}
}

func TestLoadAuditSourcesClear(t *testing.T) {
	f := newFixture(t)
	f.write(f.userConfig(), auditSources(add("user-audit", "https://user.test/index.json")))
	f.write(filepath.Join(f.repo, "nuget.config"), sources("<clear/>", add("feed", "https://feed.test/index.json"))+auditSources("<clear/>"))
	if settings := f.load(); len(settings.AuditSources) != 0 {
		t.Fatalf("audit sources = %+v; <clear/> without sources leaves none, so restore uses the package sources", settings.AuditSources)
	}
}

func config(entries ...string) string {
	return "<config>" + strings.Join(entries, "") + "</config>"
}

func TestLoadProxyComesFromUserConfiguration(t *testing.T) {
	f := newFixture(t)
	f.vars["PROXY_HOST"] = "proxy.test:8080"
	f.write(f.userConfig(), sources(add("feed", "https://feed.test/index.json"))+auditSources(add("audit", "https://audit.test/index.json"))+
		config(add("http_proxy", "http://%PROXY_HOST%"), add("no_proxy", "*.internal.test,localhost")))
	settings := f.load()
	want := Proxy{URL: "http://proxy.test:8080", Bypass: "*.internal.test,localhost"}
	if got := sourceNamed(t, settings, "feed").Proxy; got != want {
		t.Fatalf("proxy = %+v, want %+v", got, want)
	}
	if got := settings.AuditSources[0].Proxy; got != want {
		t.Fatalf("audit source proxy = %+v, want %+v", got, want)
	}

	// NuGet reads the proxy from the user-level settings only, so a
	// repository file can neither set nor clear it.
	f.write(filepath.Join(f.repo, "nuget.config"), config("<clear/>", add("http_proxy", "http://repo-proxy.test")))
	if got := sourceNamed(t, f.load(), "feed").Proxy; got != want {
		t.Fatalf("proxy with repository config = %+v, want the user's %+v", got, want)
	}
}

func TestLoadProxyCredentialsAreWindowsOnly(t *testing.T) {
	f := newFixture(t)
	f.write(f.userConfig(), sources(add("feed", "https://feed.test/index.json"))+
		config(add("http_proxy", "http://proxy.test"), add("http_proxy.user", "me"), add("http_proxy.password", "encrypted")))
	settings := f.load()
	if got := sourceNamed(t, settings, "feed").Proxy; got.Username != "" || got.Password != "" || got.URL != "http://proxy.test" {
		t.Fatalf("proxy = %+v; NuGet ignores proxy credentials outside Windows", got)
	}
	if !strings.Contains(strings.Join(settings.Warnings, "\n"), "only on Windows") {
		t.Fatalf("warnings = %v; want the ignored credentials named", settings.Warnings)
	}
	for _, warning := range settings.Warnings {
		if strings.Contains(warning, "encrypted") {
			t.Fatalf("warning quotes the password: %q", warning)
		}
	}
}

func TestLoadWarnsAboutClientCertificates(t *testing.T) {
	f := newFixture(t)
	f.write(filepath.Join(f.repo, "nuget.config"), sources(add("feed", "https://feed.test/index.json"))+
		`<clientCertificates><fileCert packageSource="feed" path="cert.pfx" clearTextPassword="secret" /></clientCertificates>`)
	settings := f.load()
	warnings := strings.Join(settings.Warnings, "\n")
	if !strings.Contains(warnings, `source "feed": client certificates`) || strings.Contains(warnings, "secret") {
		t.Fatalf("warnings = %v; want the unsupported certificate named without its password", settings.Warnings)
	}
}

func TestLoadIgnoresMalformedConfigItems(t *testing.T) {
	f := newFixture(t)
	f.write(f.userConfig(), sources(add("feed", "https://feed.test/index.json"))+config(`<add key="globalPackagesFolder" />`, add("http_proxy", "proxy.test")))
	if got := sourceNamed(t, f.load(), "feed").Proxy.URL; got != "proxy.test" {
		t.Fatalf("proxy URL = %q", got)
	}
}
