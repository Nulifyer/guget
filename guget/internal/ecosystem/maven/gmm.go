package maven

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem/fetch"
)

// Gradle Module Metadata (the .module file Gradle publishes beside a POM,
// https://github.com/gradle/gradle/blob/master/platforms/documentation/docs/src/docs/design/gradle-module-metadata-latest-specification.md)
// describes a module's variants: their attributes, dependencies,
// dependency constraints, and the module a variant is available at. Gradle
// reads it instead of the POM when the POM carries the marker comment
// below, so guget's Gradle tree does too.

// gmmMarker is the comment Gradle writes into a POM published with module
// metadata.
const gmmMarker = "published-with-gradle-metadata"

type gmmFile struct {
	FormatVersion string `json:"formatVersion"`
	Component     struct {
		Attributes map[string]any `json:"attributes"`
	} `json:"component"`
	Variants []gmmVariant `json:"variants"`
}

type gmmVariant struct {
	Name         string          `json:"name"`
	Attributes   map[string]any  `json:"attributes"`
	AvailableAt  *gmmAvailableAt `json:"available-at"`
	Deps         []gmmDep        `json:"dependencies"`
	Constraints  []gmmDep        `json:"dependencyConstraints"`
	Capabilities []gmmCapability `json:"capabilities"`
}

// gmmCapability is one capability a variant declares; a variant that
// declares none has its module's own.
type gmmCapability struct {
	Group   string `json:"group"`
	Name    string `json:"name"`
	Version string `json:"version"`
}

type gmmAvailableAt struct {
	Group   string `json:"group"`
	Module  string `json:"module"`
	Version string `json:"version"`
}

type gmmDep struct {
	Group   string `json:"group"`
	Module  string `json:"module"`
	Version struct {
		Requires string   `json:"requires"`
		Strictly string   `json:"strictly"`
		Prefers  string   `json:"prefers"`
		Rejects  []string `json:"rejects"`
	} `json:"version"`
	Excludes   []struct{ Group, Module string } `json:"excludes"`
	Attributes map[string]any                   `json:"attributes"`
	// What the lock writer does not resolve, and refuses when present.
	RequestedCapabilities []json.RawMessage `json:"requestedCapabilities"`
	EndorseStrictVersions bool              `json:"endorseStrictVersions"`
	ThirdParty            json.RawMessage   `json:"thirdPartyCompatibility"`
}

// spec is the version a dependency or constraint asks for: the strict
// version, else the required one, else the preferred one.
func (d gmmDep) spec() string {
	switch {
	case d.Version.Strictly != "":
		return d.Version.Strictly
	case d.Version.Requires != "":
		return d.Version.Requires
	}
	return d.Version.Prefers
}

func attr(attrs map[string]any, name string) string {
	s, _ := attrs[name].(string)
	return s
}

// gmmConsumer is what one of the project's classpaths asks of a variant.
type gmmConsumer struct {
	android  bool
	platform bool // the dependency asks for a platform (category platform)
	api      bool // for a compile classpath
}

// score rates variant v for consumer c: -1 when it does not fit, else
// higher for a better fit, as Gradle's attribute matching prefers exact
// matches and then compatible ones.
func (c gmmConsumer) score(v gmmVariant) int {
	category := attr(v.Attributes, "org.gradle.category")
	switch {
	case c.platform && category != "platform" && category != "enforced-platform":
		return -1
	case !c.platform && category != "" && category != "library":
		return -1
	}
	usage := attr(v.Attributes, "org.gradle.usage")
	if c.api && (usage == "java-api" || usage == "java-api-jars") {
		usage = "java-runtime" // the one asked for
	} else if c.api && usage == "java-runtime" {
		usage = "java-runtime-jars" // taken when there is no better
	}
	if usage != "" && usage != "java-runtime" && usage != "java-runtime-jars" {
		if !c.platform || usage != "java-api" {
			return -1
		}
	}
	s := 1
	if usage == "java-runtime" {
		s += 2
	}
	switch attr(v.Attributes, "org.jetbrains.kotlin.platform.type") {
	case "":
	case "androidJvm":
		if !c.android {
			return -1
		}
		s += 8
	case "jvm":
		s += 4
	default:
		return -1 // common metadata, JS, native, Wasm
	}
	switch attr(v.Attributes, "org.gradle.jvm.environment") {
	case "android":
		if !c.android {
			return -1
		}
		s += 2
	case "standard-jvm", "":
		s++
	default:
		return -1
	}
	switch attr(v.Attributes, "com.android.build.api.attributes.BuildTypeAttr") {
	case "", "release":
	default:
		s-- // debug and others, when nothing better fits
	}
	return s
}

// variant picks the variant of f the consumer gets, or nil.
func (c gmmConsumer) variant(f *gmmFile) *gmmVariant {
	best, bestScore := -1, -1
	for i, v := range f.Variants {
		if s := c.score(v); s > bestScore {
			best, bestScore = i, s
		}
	}
	if best < 0 {
		return nil
	}
	return &f.Variants[best]
}

// moduleMetadata is g's Gradle Module Metadata from the repository that
// served its POM, when the POM says it was published with one; nil
// otherwise or when it cannot be read, so that the POM is used.
func (gr *gradleResolver) moduleMetadata(ctx context.Context, repos []string, g gav) *gmmFile {
	p, repo, err := gr.a.getPOM(ctx, repos, gr.r.creds, g.group, g.artifact, g.version)
	if err != nil || p == nil || !bytes.Contains(p.data, []byte(gmmMarker)) {
		return nil
	}
	f, err := gr.a.moduleFile(ctx, repo, gr.a.credIn(gr.r.creds, repo), g)
	if err != nil {
		return nil
	}
	return f
}

// moduleURL is where repo keeps g's Gradle Module Metadata: beside its
// POM, as <artifact>-<version>.module.
func moduleURL(repo string, g gav) string {
	return strings.TrimSuffix(pomURL(repo, g.group, g.artifact, g.version), ".pom") + ".module"
}

// moduleFile is g's Gradle Module Metadata from repo, asked with cred
// (nil for none). It is nil, with no error, when repo has none or it is
// not a format guget reads. A published file does not change, so the
// answer, found or not, is kept as POMs are.
func (a *Adapter) moduleFile(ctx context.Context, repo string, cred *credential, g gav) (*gmmFile, error) {
	req := fetch.Request{URL: moduleURL(repo, g), Header: http.Header{"Accept": {"application/json, */*;q=0.5"}}, MaxBody: maxMetadataSize}
	cctx := cred.apply(ctx, &req)
	data, err := a.poms.Get(cctx, cacheKey(req), func(ctx context.Context, _ *[]byte) ([]byte, error) {
		if data := localFile(ctx, g.group, g.artifact, g.version, g.artifact+"-"+g.version+".module"); data != nil {
			return data, nil
		}
		resp, err := a.fetch.Do(ctx, req)
		switch {
		case fetch.IsNotFound(err):
			return nil, nil
		case err != nil:
			return nil, err
		}
		return resp.Body, nil
	})
	if err != nil || data == nil {
		return nil, err
	}
	var f gmmFile
	if json.Unmarshal(data, &f) != nil || !strings.HasPrefix(f.FormatVersion, "1.") {
		return nil, nil
	}
	return &f, nil
}
