package npm

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem"
	"github.com/nulifyer/guget/internal/logging"
)

// denoJsr is a fake jsr registry: @std/a needs @std/b, and @x/n needs the
// npm package s.
var denoJsr = []fakeJsrPkg{
	{name: "@std/a", releases: []fakeJsrRelease{jsrRel("1.0.0", 0, "jsr:@std/b@^1.0.0")}},
	{name: "@std/b", releases: []fakeJsrRelease{jsrRel("1.0.0", 0), jsrRel("1.0.10", 0), jsrRel("1.0.9", 0), jsrRel("1.1.0", 1)}},
	{name: "@x/n", releases: []fakeJsrRelease{jsrRel("1.0.0", 0, "npm:s@^1.0.0")}},
}

const denoMain = `import "jsr:@std/a@^1.0.0";
import "npm:s@^1.0.0";
`

// denoAuto lets the code import npm packages package.json does not name.
const denoAuto = `{"nodeModulesDir":"auto"}` + "\n"

// denoJsrScenarios are deno.lock files with jsr packages, remote modules
// and npm packages that package.json does not name, from deno.json or
// from the code.
var denoJsrScenarios = []lockScenario{
	{
		name:     "jsr-config-npm-edit",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1))},
		jsr:      denoJsr,
		files: map[string]string{
			"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`),
			"deno.json":    `{"imports":{"@std/a":"jsr:@std/a@^1.0.0","@std/b":"jsr:@std/b@1.0.9"}}` + "\n",
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		// The code's npm:s@^1.0.0 moves to the new s 1.2.0 q needs.
		name: "jsr-code-npm-moves",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("p", rel("1.0.0", 0)),
			fpkg("q", rel("1.0.0", 1).with("s", "^1.2.0"))},
		jsr:   denoJsr,
		deno0: "deno install && deno cache main.ts",
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0"}`), "main.ts": denoMain, "deno.json": denoAuto},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","q":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("q", "1.0.0")},
	},
	{
		// deno.jsonc with comments, subpaths, a local path and an npm
		// import: deno.json's npm:s@1 moves to the s 1.2.0 q brings, and
		// package.json's s, also in deno.json, stays when it goes.
		name: "jsr-config-npm-imports",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("p", rel("1.0.0", 0)),
			fpkg("q", rel("1.0.0", 1).with("s", "^1.2.0"))},
		jsr: denoJsr,
		files: map[string]string{
			"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","s":"^1.0.0"}`),
			"deno.jsonc": `{
  // the import map
  "imports": {
    "@std/a/": "jsr:/@std/a@^1.0.0/", /* a subpath */
    "@std/b": "jsr:@std/b@~1.0.9/mod.ts",
    "s": "npm:s@^1.0.0",
    "local/": "./src/",
  },
  "nodeModulesDir": "auto"
}
`,
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","q":"^1.0.0"}`)},
		moves: []ecosystem.LockMove{pin("q", "1.0.0")},
	},
	{
		// jsr packages only the code imports, with no deno.json.
		name:     "jsr-code-only",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1))},
		jsr:      denoJsr,
		deno0:    "deno install && deno cache main.ts",
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`), "main.ts": `import "jsr:@std/a@^1.0.0";` + "\n"},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		// A jsr package's npm dependency, and package.json names the same
		// package: the jsr entry then writes its range.
		name:     "jsr-npm-dependency-named-twice",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("p", rel("1.0.0", 0))},
		jsr:      denoJsr,
		files: map[string]string{
			"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0"}`),
			"deno.json":    `{"imports":{"@x/n":"jsr:@x/n@^1.0.0"}}` + "\n",
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","s":"~1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("s", "1.1.0")},
	},
	{
		// The same, back: package.json drops its s.
		name:     "jsr-npm-dependency-named-once-again",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1)), fpkg("p", rel("1.0.0", 0))},
		jsr:      denoJsr,
		files: map[string]string{
			"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","s":"~1.1.0"}`),
			"deno.json":    `{"imports":{"@x/n":"jsr:@x/n@^1.0.0"}}` + "\n",
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0"}`)},
	},
	{
		// package.json drops the npm requirement the code also has.
		name:     "jsr-code-npm-removed-from-package-json",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0)), fpkg("p", rel("1.0.0", 0))},
		jsr:      denoJsr,
		deno0:    "deno install && deno cache main.ts",
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0","s":"^1.0.0"}`), "main.ts": denoMain, "deno.json": denoAuto},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"p":"^1.0.0"}`)},
	},
	{
		name:     "remote-and-redirects",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1))},
		remote: map[string]fakeRemote{
			"x.ts":   {redirect: "x@1.ts"},
			"x@1.ts": {body: "import \"./y.ts\";\nexport const x = 1;\n"},
			"y.ts":   {body: "export const y = 1;\n"},
		},
		deno0: `printf 'import "%sx.ts";\n' "$REMOTE" > main.ts && deno install && deno cache --allow-import main.ts`,
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
}

// denoNameScenarios have names deno.lock could mistake for peer suffixes.
var denoNameScenarios = []lockScenario{
	{
		name:     "underscore-names",
		registry: []fakePkg{fpkg("string_decoder", rel("1.1.1", 0)), fpkg("@x/std__fmt", rel("1.0.0", 0).with("string_decoder", "^1.1.0"), rel("1.1.0", 1).with("string_decoder", "^1.1.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"@std/fmt":"npm:@x/std__fmt@^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"@std/fmt":"npm:@x/std__fmt@^1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("@std/fmt", "1.1.0")},
	},
}

// denoRefreshScenarios: after any change deno reads every package again
// and writes deprecated as the registry has it now. A package's
// dependencies are in the order of the names it gives them.
var denoRefreshScenarios = []lockScenario{
	{
		name: "deprecated-follows-the-registry",
		registry: []fakePkg{
			fpkg("y", fakeRelease{v: "1.0.0", deprecated: "old", deprecatedFrom: 1}),
			fpkg("z", fakeRelease{v: "1.0.0", deprecated: "oops", deprecatedUntil: 1}),
			fpkg("w", rel("1.0.0", 0).with("y", "^1.0.0")),
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1)),
			fpkg("string-width", rel("1.0.0", 0), rel("2.0.0", 0)), fpkg("t", rel("1.0.0", 0).with("string-width-cjs", "npm:string-width@^1.0.0", "string-width", "^1.0.0", "strip", "npm:string-width@1.0.0")),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"w":"^1.0.0","z":"^1.0.0","a":"^1.0.0","t":"^1.0.0","sw":"npm:string-width@^2.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"w":"^1.0.0","z":"^1.0.0","a":"^1.1.0","t":"^1.0.0","sw":"npm:string-width@^2.0.0"}`)},
		moves: []ecosystem.LockMove{pin("a", "1.1.0")},
	},
}

// denoRemoveProbes find out what deno re-resolves when a requirement goes.
var denoRemoveProbes = []lockScenario{
	{
		// s and s2 share s 1.1.0; dropping s2 takes s's lock too.
		name:     "remove-unlocks-a-shared-version",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0","s2":"npm:s@~1.1.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0"}`)},
	},
	{
		// The same for an edit: s2 moves past s's version.
		name:     "edit-unlocks-a-shared-version",
		registry: []fakePkg{fpkg("s", rel("1.1.0", 0), rel("1.2.0", 1), rel("1.3.0", 1)), fpkg("t", rel("1.0.0", 0).with("s", "^1.0.0"))},
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0","s2":"npm:s@~1.1.0","t":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"s":"^1.0.0","s2":"npm:s@~1.2.0","t":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("s2", "1.2.0")},
	},
}

// denoSharedScenarios: deno moves every requirement of a package to one
// version when all of them allow one, also those locked higher.
var denoSharedScenarios = []lockScenario{
	{
		name:     "locked-above-what-the-update-allows",
		registry: denoSharedRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","o":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^2.0.0","o":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "2.0.0")},
	},
	{
		name:     "direct-locked-above-what-the-update-allows",
		registry: denoSharedRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","t":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^2.0.0","t":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "2.0.0")},
	},
	{
		// w needs t ^1.5.0: no version suits all, so each requirement takes
		// the newest it allows.
		name:     "locked-above-and-needed",
		registry: denoSharedRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","o":"^1.0.0","w":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^2.0.0","o":"^1.0.0","w":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "2.0.0")},
	},
	{
		// Both parents of t move, so nothing locks it.
		name:     "updates-that-share-a-new-version",
		registry: denoSharedRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0","o":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^2.0.0","o":"^2.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "2.0.0"), pin("o", "2.0.0")},
	},
	{
		// k needs p too, and moves to the picked 2.0.0 with it. The u that
		// p 1.0.0 locked stays, although 1.1.0 is out.
		name: "picked-version-keeps-a-locked-dependency",
		registry: []fakePkg{
			fpkg("p", rel("1.0.0", 0).with("u", "^1.0.0"), rel("2.0.0", 1).with("u", "^1.0.0")),
			fpkg("k", rel("1.0.0", 0).with("p", ">=1.0.0")),
			fpkg("u", rel("1.0.0", 0), rel("1.1.0", 1)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"k":"^1.0.0","p":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"k":"^1.0.0","p":"^2.0.0"}`)},
		moves: picked("package.json", "p", "2.0.0"),
	},
	{
		// deno meets the new ranges of t breadth first: n's ~1.1.0 brings
		// t 1.1.0 before v, a level below, asks for ^1.0.0, which then
		// takes it rather than 1.2.0.
		name: "updates-with-overlapping-ranges",
		registry: []fakePkg{
			fpkg("m", rel("1.0.0", 0), rel("2.0.0", 1).with("t", ">=1.0.0")),
			fpkg("n", rel("1.0.0", 0), rel("2.0.0", 1).with("t", "~1.1.0", "v", "^1.0.0")),
			fpkg("v", rel("1.0.0", 0).with("t", "^1.0.0")),
			fpkg("z", rel("1.0.0", 0), rel("2.0.0", 1).with("t", "^2.0.0")),
			fpkg("t", rel("1.1.0", 0), rel("1.2.0", 0), rel("2.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"m":"^1.0.0","n":"^1.0.0","z":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"m":"^2.0.0","n":"^2.0.0","z":"^2.0.0"}`)},
		moves: []ecosystem.LockMove{pin("m", "2.0.0"), pin("n", "2.0.0"), pin("z", "2.0.0")},
	},
}

var denoSharedRegistry = []fakePkg{
	fpkg("a", rel("1.0.0", 0).with("t", "^1.0.0"), rel("2.0.0", 1).with("t", "~1.0.0")),
	fpkg("o", rel("1.0.0", 0).with("t", "^1.0.0"), rel("2.0.0", 1).with("t", "^1.0.0")),
	fpkg("w", rel("1.0.0", 0).with("t", "^1.5.0")),
	fpkg("t", rel("1.0.0", 0), rel("1.5.0", 0)),
}

// The log names the packages whose locked version made way.
func TestDenoLockLogsTheOldEntriesItRemoves(t *testing.T) {
	saved := logging.Current()
	t.Cleanup(func() { logging.Restore(saved) })
	logging.SetLevel(logging.LevelInfo)
	logging.SetColor(false)
	for i, want := range []string{"t", "t", "", ""} {
		var log strings.Builder
		logging.SetOutput(&log)
		sc := withLockfile(denoSharedScenarios, "deno.lock")[i]
		if _, _, ok, why, err := replayLockScenario(t, filepath.Join("testdata", "locks", "deno", sc.name), sc, nil); !ok || err != nil {
			t.Fatalf("%s: ok %v, why %q, err %v", sc.name, ok, why, err)
		}
		_, got, _ := strings.Cut(log.String(), "deno.lock: old entries removed to resolve: ")
		if strings.TrimSpace(got) != want {
			t.Errorf("%s: the log names %q, want %q:\n%s", sc.name, got, want, log.String())
		}
	}
}

// deno22Scenarios show deno 2.2, which writes deno.lock version 4,
// resolving otherwise than 2.9: it keeps s 1.1.0 for p where 2.9 moves
// every s to 1.2.0. Which deno a version 4 lockfile meets is not known, so
// guget leaves it to deno.
func deno22Scenarios() []lockScenario {
	var out []lockScenario
	for _, sc := range denoScenarios() {
		if sc.name == "edit-inside-range" || sc.name == "probe-transitive-locked-kept" {
			sc.why = "deno.lock version 4; guget writes 5"
			out = append(out, sc)
		}
	}
	return out
}

// denoV4Probes: deno 2.9 keeps a version 4 deno.lock it has nothing to
// change in.
var denoV4Probes = []lockScenario{
	{
		name:     "probe-v4-unchanged",
		registry: []fakePkg{fpkg("a", rel("1.0.0", 0).with("b", "^1.0.0")), fpkg("b", rel("1.0.0", 0))},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.0.0"}`), "deno.lock": `{
  "version": "4",
  "specifiers": {
    "npm:a@1": "1.0.0"
  },
  "npm": {
    "a@1.0.0": {
      "integrity": "sha512-kpBBhpaC1xsDQhgXZO5N3HFV9SHR7ktuAm/InyxJY0rcrhTR6+RWqL6EFY2JS7QNHKI4PnWGGC0NPbgboeSVmQ==",
      "dependencies": [
        "b"
      ]
    },
    "b@1.0.0": {
      "integrity": "sha512-vsp7cXM3PL9an5ZqWCzx3aAAlUqX7nsdvqRF+RWYXv+1bDx8af7vLrskx6pYeYXJfcC5WyqoHh74KAms+qDqTg=="
    }
  },
  "workspace": {
    "packageJson": {
      "dependencies": [
        "npm:a@1"
      ]
    }
  }
}
`},
		after: map[string]string{"main.ts": "console.log(1);\n"},
		why:   "deno.lock version 4; guget writes 5",
	},
}

// denoPeerProbes: what deno does with packages locked with their peers
// (name@version_peer@version) when package.json changes.
var denoPeerRegistry = []fakePkg{
	fpkg("r", rel("1.0.0", 0), rel("1.1.0", 1), rel("2.0.0", 0)),
	fpkg("rd", fakeRelease{v: "1.0.0", peer: map[string]string{"r": "^1.0.0"}, deps: map[string]string{"sch": "^1.0.0"}}, fakeRelease{v: "1.0.0-x", peer: map[string]string{"r": "*"}}),
	fpkg("sch", rel("1.0.0", 0), rel("1.1.0", 1)),
	fpkg("plug", fakeRelease{v: "1.0.0", peer: map[string]string{"rd": "^1.0.0", "x": "*"}, peerOptional: []string{"x"}}),
	fpkg("x", rel("1.0.0", 0)),
	fpkg("a", rel("1.0.0", 0), rel("1.1.0", 1)),
	fpkg("b", rel("1.0.0", 1).with("sch", "^1.0.0")),
	fpkg("c", rel("1.0.0", 1).with("r", "^1.0.0")),
	fpkg("pd", fakeRelease{v: "1.0.0", peer: map[string]string{"r": "^1.0.0"}, deprecated: "old", deprecatedFrom: 1}),
	fpkg("op", fakeRelease{v: "1.0.0", peer: map[string]string{"x": "^1.0.0"}, peerOptional: []string{"x"}, deps: map[string]string{"sch": "^1.0.0"}}),
}

const denoPeerDeps = `"r":"^1.0.0","rd":"^1.0.0","plug":"^1.0.0","pd":"^1.0.0"`

var denoPeerProbes = []lockScenario{
	{
		// Deno 2.9 holds a version back for a day.
		name: "young-versions-are-held-back",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0).with("b", "^1.0.0"), rel("1.2.0", 0).young()),
			fpkg("b", rel("1.0.0", 0), rel("1.1.0", 0).young()),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
	},
	{
		name: "young-versions-excluded",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), rel("1.1.0", 0).with("b", "^1.0.0"), rel("1.2.0", 0).with("b", "^1.0.0").young()),
			fpkg("b", rel("1.0.0", 0), rel("1.1.0", 0).young()),
		},
		files: map[string]string{
			"package.json": pkgJSON(`"dependencies":{"a":"1.0.0"}`),
			"deno.json":    `{"minimumDependencyAge":{"age":"P2D","exclude":["npm:a"]}}` + "\n",
		},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
	},
	{
		name: "bundled-and-deprecated-without-a-text",
		registry: []fakePkg{
			fpkg("a", rel("1.0.0", 0), fakeRelease{v: "1.1.0", deps: map[string]string{"b": "^1.0.0", "c": "^1.0.0"}, extra: map[string]any{"bundleDependencies": []string{"b"}, "deprecated": ""}}),
			fpkg("b", rel("1.0.0", 0)),
			fpkg("c", rel("1.0.0", 0)),
		},
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"a":"^1.1.0"}`)},
	},
	{
		name:     "peers-untouched-edit",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `,"a":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `,"a":"^1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "1.1.0")},
	},
	{
		name:     "peers-untouched-remove",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `,"a":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `}`)},
	},
	{
		// b needs sch, which rd, locked with its peer, needs too.
		name:     "peers-shared-dependency-moves",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `,"b":"^1.0.0","sch":"^1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("b", "1.0.0"), pin("sch", "1.1.0")},
	},
	{
		name:     "peers-user-removed",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"r":"^1.0.0","rd":"^1.0.0","pd":"^1.0.0"}`)},
	},
	{
		name:     "peers-target-moves",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"r":"^1.1.0","rd":"^1.0.0","plug":"^1.0.0","pd":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("r", "1.1.0")},
	},
	{
		// op's optional peer x joins.
		name:     "peers-optional-joins",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"op":"^1.0.0","a":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"op":"^1.0.0","a":"^1.0.0","x":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("x", "1.0.0")},
	},
	{
		// op locked with its optional peer x, which deno lists again as
		// optionalPeers; sch moves under it.
		name:     "peers-optional-present",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{"op":"^1.0.0","x":"^1.0.0","a":"^1.0.0"}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{"op":"^1.0.0","x":"^1.0.0","a":"^1.1.0","sch":"^1.1.0"}`)},
		moves:    []ecosystem.LockMove{pin("a", "1.1.0"), pin("sch", "1.1.0")},
	},
	{
		// tl's optional peer @n/native, which the root names as an alias
		// of ts, is left unresolved; oo has optional dependencies alone,
		// and sch moves under it.
		name: "peers-optional-alias",
		registry: append(slices.Clone(denoPeerRegistry), fpkg("ts", rel("1.0.0", 0)),
			fpkg("tl", fakeRelease{v: "1.0.0", peer: map[string]string{"@n/native": "*"}, peerOptional: []string{"@n/native"}, deps: map[string]string{"sch": "^1.0.0"}}),
			fpkg("oo", fakeRelease{v: "1.0.0", opt: map[string]string{"sch": "^1.0.0"}})),
		files: map[string]string{"package.json": pkgJSON(`"dependencies":{"@n/native":"npm:ts@^1.0.0","tl":"^1.0.0","oo":"^1.0.0"}`)},
		after: map[string]string{"package.json": pkgJSON(`"dependencies":{"@n/native":"npm:ts@^1.0.0","tl":"^1.0.0","oo":"^1.0.0","sch":"^1.1.0"}`)},
		moves: []ecosystem.LockMove{pin("sch", "1.1.0")},
	},
	{
		// c needs r, a peer of rd: the r deno has already.
		name:     "peers-new-user-of-the-target",
		registry: denoPeerRegistry,
		files:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `}`)},
		after:    map[string]string{"package.json": pkgJSON(`"dependencies":{` + denoPeerDeps + `,"c":"^1.0.0"}`)},
		moves:    []ecosystem.LockMove{pin("c", "1.0.0")},
	},
}
