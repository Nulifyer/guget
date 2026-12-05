package gomod

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/nulifyer/guget/internal/ecosystem"
)

// GoListEnv opts in, when set to 1, to asking the go command about modules
// guget cannot fetch through a module proxy: those GOPRIVATE or GONOPROXY
// names, and those GOPROXY sends to direct. The go command fetches them
// from version control with the user's own git credentials.
const GoListEnv = "GUGET_GO_LIST"

// goListTimeout bounds one `go list` run.
const goListTimeout = 60 * time.Second

// sourceGoList is Assessment.Source and PackageInfo.Source for what the go
// command answered.
const sourceGoList = "go list"

// sourceOf is the Source to report for what proxy answered, or for the go
// command when proxy is "".
func sourceOf(proxy string) string {
	if proxy == "" {
		return sourceGoList
	}
	return redact(proxy)
}

func (a *Adapter) goListEnabled() bool {
	return a.goList || a.env.lookup(GoListEnv) == "1"
}

// needsGoList reports whether err, from looking path up through the
// proxies, leaves a module the go command would fetch directly and the user
// asked guget to ask the go command about it.
func (a *Adapter) needsGoList(r route, err error) bool {
	if !a.goListEnabled() || !r.goList {
		return false
	}
	return len(r.proxies) == 0 || errors.Is(err, errDirect)
}

// goListSafe reports whether the go command may be asked about path without
// a private module's path reaching a public service on the way: path is
// public, or the go command would not check it against a checksum database
// (GOSUMDB off or unset, or path matches GONOSUMDB, which defaults to
// GOPRIVATE). The caller also keeps a private module away from a GOPROXY
// that lists the public proxy.
func (e *goEnv) goListSafe(path string) bool {
	if e.privateSetting(path) == "" {
		return true
	}
	if db := e.sumDB(); db == "off" || db == "" {
		return true
	}
	pattern := e.get("GONOSUMDB")
	if pattern == "" {
		pattern = e.get("GOPRIVATE")
	}
	return pattern != "" && module.MatchPrefixPatterns(pattern, path)
}

// goListModule asks the go command, in project's directory, for the
// versions of path: `go list -m -u -versions -json path@latest`, which
// leaves out retracted versions and pseudo-versions, reports the module's
// deprecation, and names the version the go command takes as latest. It runs with GOTOOLCHAIN=local and GOFLAGS=-mod=mod,
// and GOWORK=off for a go.mod, and writes nothing. The go command fetches
// the module the way it always would, from version control for a private
// module, with the user's git credentials.
func (a *Adapter) goListModule(ctx context.Context, project ecosystem.Project, path string) (*moduleInfo, error) {
	dir := filepath.Dir(project.Manifest)
	key := "go list " + dir + " " + path
	return a.client.modules.Get(ctx, key, func(ctx context.Context, _ **moduleInfo) (*moduleInfo, error) {
		env := []string{localToolchain, "GOFLAGS=-mod=mod"}
		if filepath.Base(project.Manifest) != "go.work" {
			env = append(env, "GOWORK=off")
		}
		run := a.run
		if run == nil {
			run = runCommand
		}
		cctx, cancel := context.WithTimeout(ctx, goListTimeout)
		defer cancel()
		out, err := run(cctx, ecosystem.Command{Dir: dir, Env: env,
			Argv: []string{"go", "list", "-m", "-u", "-versions", "-json", path + "@latest"}})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			msg, _, _ := strings.Cut(err.Error(), "\n")
			return nil, fmt.Errorf("%s: %s", sourceGoList, msg)
		}
		var doc struct {
			Path, Version, Deprecated string
			Versions                  []string
		}
		if err := json.Unmarshal(out, &doc); err != nil {
			return nil, fmt.Errorf("%s: %v", sourceGoList, err)
		}
		info := &moduleInfo{deprecated: doc.Deprecated}
		for _, v := range doc.Versions {
			if semver.IsValid(v) && module.CheckPathMajor(v, pathMajor(path)) == nil {
				info.versions = append(info.versions, v)
			}
		}
		if semver.IsValid(doc.Version) && !contains(info.versions, doc.Version) {
			// An untagged module: @latest is a pseudo-version.
			info.versions = append(info.versions, doc.Version)
		}
		semver.Sort(info.versions)
		// @latest follows the go command's rule for +incompatible
		// versions (legacyLatest), so it answers that question too.
		info.legacy = semver.Build(doc.Version) == "+incompatible" &&
			slices.ContainsFunc(info.versions, func(v string) bool { return semver.Build(v) != "+incompatible" })
		if len(info.versions) == 0 {
			return nil, fmt.Errorf("%w by %s", errNotFound, sourceGoList)
		}
		return info, nil
	})
}
