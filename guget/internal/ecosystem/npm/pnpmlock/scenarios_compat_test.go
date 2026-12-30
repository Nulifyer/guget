package pnpmlock

// compatRegistry has packages pnpm knows to declare too little: each is
// named and versioned as an entry of its compatibility data, and leaves out
// what that entry adds.
var compatRegistry = []fakePackage{
	pkg("debug", ver("2.6.9", "ms", "2.0.0"), ver("4.1.0", "ms", "^2.1.1"), ver("4.4.0", "ms", "^2.1.3")),
	pkg("ms", ver("2.0.0"), ver("2.1.3")),
	pkg("supports-color", ver("7.0.0")),
	pkg("express", ver("4.17.1", "debug", "2.6.9", "qs", "6.7.0", "send", "0.17.1"), ver("4.21.2", "debug", "2.6.9", "qs", "6.13.0", "send", "0.19.0")),
	pkg("send", ver("0.17.1", "debug", "2.6.9"), ver("0.19.0", "debug", "2.6.9")),
	pkg("qs", ver("6.7.0"), ver("6.13.0")),
	pkg("got", ver("8.3.2"), ver("10.0.0"), ver("11.0.0")),
	pkg("@types/keyv", ver("3.1.1"), ver("3.1.4")),
	pkg("@types/responselike", ver("1.0.0")),
	pkg("terser", ver("5.10.0", "acorn", "~8.0.0")),
	pkg("acorn", ver("8.0.1"), ver("8.5.0")),
	pkg("react-color", ver("2.19.0")),
	pkg("react", ver("17.0.0"), ver("18.0.0")),
	pkg("@tailwindcss/aspect-ratio", ver("0.2.0"), ver("0.2.1")),
	pkg("tailwindcss", ver("2.0.2"), ver("3.0.0")),
	pkg("notistack", ver("3.0.1")),
	pkg("csstype", ver("3.0.10")),
	pkg("eslint-import-resolver-vite", ver("2.0.0")),
	pkg("resolve", ver("1.22.8")),
	pkg("@volar/typescript", ver("2.0.0")),
	pkg("typescript", ver("5.0.0")),
	pkg("@angular/build", ver("20.0.0")),
	pkg("tslib", ver("2.3.0")),
	pkg("gatsby-core-utils", ver("2.10.0")),
	pkg("@babel/runtime", ver("7.14.8")),
	pkg("x", ver("1.0.0")),
}

// compatApp is a project that pins the pnpm it is recorded with: which
// entries apply depends on the release.
func compatApp(deps string) string {
	return `{"name":"app","version":"1.0.0","dependencies":{` + deps + `}}` + "\n"
}

func init() {
	add := func(name, before, after string, more map[string]string) {
		files := map[string]string{"package.json": compatApp(before)}
		for k, v := range more {
			files[k] = v
		}
		scenarios = append(scenarios, scenario{name: name, registry: compatRegistry, files: files, after: map[string]string{"package.json": compatApp(after)}})
	}
	add("compat-peer-meta", `"debug":"4.4.0"`, `"debug":"4.1.0"`, nil)
	add("compat-peer-meta-deep", `"express":"4.17.1","qs":"6.7.0"`, `"express":"4.21.2"`, nil)
	add("compat-peer-meta-provided", `"debug":"4.4.0","supports-color":"7.0.0"`, `"debug":"4.1.0","supports-color":"7.0.0"`, nil)
	add("compat-dependencies", `"x":"1.0.0"`, `"got":"10.0.0","terser":"5.10.0","x":"1.0.0"`, nil)
	add("compat-out-of-range", `"got":"10.0.0"`, `"@tailwindcss/aspect-ratio":"0.2.1","got":"11.0.0"`, nil)
	add("compat-peers", `"react":"^17.0.0"`, `"react":"^17.0.0","react-color":"2.19.0"`, nil)
	add("compat-peers-missing", `"x":"1.0.0"`, `"@tailwindcss/aspect-ratio":"0.2.0","x":"1.0.0"`, nil)
	add("compat-since", `"x":"1.0.0"`, `"@angular/build":"20.0.0","@volar/typescript":"2.0.0","eslint-import-resolver-vite":"2.0.0","gatsby-core-utils":"2.10.0","notistack":"3.0.1","typescript":"5.0.0"`, nil)
	add("compat-ignored-npmrc", `"x":"1.0.0"`, `"debug":"4.1.0","got":"10.0.0"`, map[string]string{".npmrc": "ignore-compatibility-db=true\n"})
	add("compat-ignored-workspace", `"x":"1.0.0"`, `"debug":"4.1.0","got":"10.0.0"`, map[string]string{"pnpm-workspace.yaml": "packages:\n  - packages/*\nignoreCompatibilityDb: true\n"})
	scenarios = append(scenarios, scenario{
		// A project of the workspace has the name and version of an entry.
		name: "compat-project", registry: compatRegistry, refused: []int{9, 10},
		files: map[string]string{
			"package.json":              `{"name":"root","private":true}` + "\n",
			"pnpm-workspace.yaml":       "packages:\n  - packages/*\n",
			"packages/got/package.json": `{"name":"got","version":"10.0.0","dependencies":{"x":"1.0.0"}}` + "\n",
		},
		after: map[string]string{"packages/got/package.json": `{"name":"got","version":"10.0.0","dependencies":{"debug":"4.1.0","x":"1.0.0"}}` + "\n"},
	})
}
