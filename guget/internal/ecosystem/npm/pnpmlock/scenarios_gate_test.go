package pnpmlock

import "strconv"

// justOut publishes v within the last day.
func (v fakeVersion) justOut() fakeVersion { v.young = true; return v }

func old(v string) fakeVersion { fv := ver(v); fv.deprecated = "old"; return fv }

// A release-age gate holds back versions published within the last day:
// pnpm 11 and later by default, pnpm 10 where minimumReleaseAge is set.
func init() {
	tagged := func(p fakePackage, latest, next string) fakePackage {
		if latest != "" {
			p.latest = map[int]string{0: latest}
		}
		if next != "" {
			p.tags = map[string]string{"next": next}
		}
		return p
	}
	undeprecated := ver("1.1.0")
	undeprecated.undeprecated = true
	registry := []fakePackage{
		// The new version is a day old at most.
		pkg("g", ver("1.0.0"), ver("1.1.0"), ver("1.2.0").justOut()),
		// latest names an older version than the highest.
		tagged(pkg("gb", ver("1.0.0"), ver("1.1.0").justOut(), ver("1.3.0")), "1.1.0", ""),
		// All of latest's major is new.
		pkg("gm", ver("1.0.0"), ver("1.4.0"), ver("2.0.0").justOut()),
		// So it is, but for a prerelease.
		pkg("gp", ver("1.0.0"), ver("2.0.0-rc.1"), ver("2.0.0").justOut()),
		// The next one down is deprecated.
		pkg("gd", ver("1.0.0"), old("1.1.0"), ver("1.2.0").justOut()),
		// A tag other than latest stays in its major.
		tagged(pkg("gn", ver("1.0.0"), ver("2.0.0"), ver("2.1.0").justOut()), "", "2.1.0"),
		// Its deprecation was taken back.
		tagged(pkg("gu", ver("1.0.0"), undeprecated, ver("1.2.0")), "1.1.0", ""),
		pkg("ga", ver("1.0.0").justOut()),
		pkg("w", ver("1.0.0"), ver("2.0.0", "g", "^1.0.0", "gb", "*", "gd", "*", "gm", "*", "gp", "*")),
	}
	young := func(name, before, after string, refused ...int) scenario {
		sc := scenario{name: "young-" + name, registry: registry, files: map[string]string{"package.json": app(before)},
			after: map[string]string{"package.json": app(after)}, majors: []int{11, 12}, refused: refused}
		scenarios = append(scenarios, sc)
		return sc
	}
	configured := func(sc scenario) {
		sc.name += "-configured"
		sc.majors = []int{10}
		sc.files = map[string]string{"package.json": sc.files["package.json"], "pnpm-workspace.yaml": "minimumReleaseAge: 1440\n"}
		scenarios = append(scenarios, sc)
	}
	older := func(sc scenario, releases ...string) {
		name := sc.name
		for _, release := range releases {
			major, _ := strconv.Atoi(release[:2])
			sc.name, sc.pnpm, sc.majors = name+"-"+release, release, []int{major}
			scenarios = append(scenarios, sc)
		}
	}
	configured(young("range", `"w":"1.0.0"`, `"g":"^1.0.0","w":"1.0.0"`))
	for _, sc := range []scenario{
		young("below-the-highest", `"w":"1.0.0"`, `"gb":"*","w":"1.0.0"`),
		young("latest-major", `"w":"1.0.0"`, `"gm":"*","w":"1.0.0"`),
		young("prerelease", `"w":"1.0.0"`, `"gp":"latest","w":"1.0.0"`),
		young("deprecated", `"w":"1.0.0"`, `"gd":"*","w":"1.0.0"`),
	} {
		configured(sc)
		older(sc, "11.18.0", "11.20.0", "11.28.1", "11.28.5")
	}
	young("tag", `"w":"1.0.0"`, `"gn":"next","w":"1.0.0"`)
	young("dependencies", `"w":"1.0.0"`, `"w":"2.0.0"`)
	young("undeprecated", `"w":"1.0.0"`, `"gu":"^1.0.0","w":"1.0.0"`)
	// pnpm takes the new version and lets it through in pnpm-workspace.yaml.
	young("every-version", `"w":"1.0.0"`, `"ga":"^1.0.0","w":"1.0.0"`, 11, 12)

	// A deprecated version the lockfile prefers, or latest, makes way.
	live := scenario{
		name: "older-live-pick",
		registry: []fakePackage{
			tagged(pkg("ld", ver("1.0.0"), old("1.1.0")), "1.1.0", ""),
			pkg("w", ver("1.0.0")),
		},
		files: map[string]string{"package.json": app(`"w":"1.0.0"`)},
		after: map[string]string{"package.json": app(`"ld":"^1.0.0","w":"1.0.0"`)},
	}
	older(live, "11.27.1", "11.28.0", "12.15.0")
}
