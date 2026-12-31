# Manage Maven and Gradle dependencies

Guget manages the dependencies of JVM projects: Maven projects (`pom.xml`)
and Gradle builds written in Groovy or the Kotlin DSL, with version catalogs,
`gradle.properties`, and dependency lockfiles. That covers Java, Kotlin, and
Android projects.

Guget reads POMs and build scripts as files. It does not run Maven or Gradle
to list or update packages, to write a `gradle.lockfile` it covers, or to show
a dependency tree. It runs Gradle only when you restore.

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `pom.xml` | `<parent>`, `<dependencies>`, `<dependencyManagement>`, `<build><plugins>`, `<pluginManagement>`, `<extensions>`, `<properties>`, `<repositories>`, `<pluginRepositories>`, and `<modules>`, including the modules of profiles, and the repositories of active profiles. |
| Parent POMs | The POM at `<relativePath>` (`../pom.xml` by default), or another POM of the workspace with the parent's coordinates, for properties, managed versions, and repositories. |
| `settings.gradle`, `settings.gradle.kts` | `include`, `projectDir`, `rootProject.name`, `includeBuild`, catalogs named in `versionCatalogs`, `pluginManagement` and `dependencyResolutionManagement` repositories, `repositoriesMode`, and plugins. |
| `build.gradle`, `build.gradle.kts` | `dependencies`, `constraints`, `plugins`, `repositories` with their content filters and `exclusiveContent`, and string variables and extra properties that hold versions. |
| `gradle/libs.versions.toml` and other catalogs | `[versions]`, `[libraries]`, `[plugins]`, and `[bundles]`. |
| `gradle.properties` | Properties a build script reads a version or a credential from, in the project's folder and the build's root. The build root's `systemProp.http.proxyHost` and related properties, for the proxy. |
| `~/.gradle/gradle.properties` | Properties a build script reads a credential from, and proxy properties, which win over the build's. `GRADLE_USER_HOME` moves it. |
| `~/.gradle/init.gradle(.kts)`, `~/.gradle/init.d/*.gradle(.kts)` | Nothing. Guget warns that they exist, because they can change a build's repositories. `GRADLE_USER_HOME` moves them. |
| `gradle.lockfile` | The installed version of each locked module. |
| `buildscript-gradle.lockfile`, `settings-gradle.lockfile` | The installed version of each locked `classpath` dependency. |
| `gradle/verification-metadata.xml` | The checksum kinds it holds, so a lockfile update also updates it. |
| `~/.m2/settings.xml` | `<mirrors>`, which replace the repositories they mirror; `<servers>`, which hold their credentials; `<profiles>` and `<activeProfiles>`, whose repositories the project uses; and `<proxies>`. A `-s` or `--settings` in `MAVEN_ARGS` names another file. |
| `conf/settings.xml` of the Maven installation | The same, for every user. The user's file wins for a mirror, server, proxy, or profile with the same ID. Guget finds the installation through `MAVEN_HOME` or the `mvn` on `PATH`, unless `MAVEN_ARGS` names a file with `-gs` or `--global-settings`. |
| `~/.m2/settings-security.xml` | The master password of encrypted passwords in `settings.xml`. A `-Dsettings.security=<file>` in `MAVEN_ARGS` or `MAVEN_OPTS` names another file. |

A POM's projects are its modules, followed through `<modules>`. A Gradle
build's projects are the root and each project `settings.gradle` includes.

A dependency's kind is its Maven scope (`compile`, `test`, `provided`,
`runtime`, `system`), `parent`, `managed` for a `<dependencyManagement>`
entry, `import` for a BOM, `plugin`, or `extension`. For Gradle it is the
configuration: `implementation`, `api`, `testImplementation`, `compileOnly`,
`runtimeOnly`, `platform`, `plugin`, and so on.

A version written as a property, such as `${jackson.version}`, a catalog
reference, or a `gradle.properties` value, is followed to the literal that
defines it. Changing that literal changes every declaration that uses it.
Guget shows a declaration read-only when it cannot pin the version to one
literal: a range such as `[1.0,2.0)`, a dynamic version such as `+` or
`latest.release`, a rich version constraint such as `strictly` with a range
or with `prefer` or `reject`, a property not defined in the workspace, or a
version managed by a parent or a BOM outside the workspace.

A fixed version is a pin: Maven's `[1.2.3]`, Gradle's `1.2.3!!`, and a
`strictly` that names one version, in a build script's
`version { strictly("1.2.3") }` block or a catalog's
`{ strictly = "1.2.3" }`. A `require` alone is an ordinary version. As in
every ecosystem, `u` and `v` move a pin only after a question with Cancel
focused, and `Ctrl+U` and `guget update --all` leave pins alone.
`guget update PACKAGE` asks before it moves one, with `--file` too. Where nobody
can answer it writes nothing, exits 4, and lists the pin in `alsoUpdates`.
`--dry-run` plans the move and exits 0. Pass `--include-pinned` to say yes in
advance. See [exact pins](../cli.md#exact-pins). The edit keeps the form: `[1.2.3]`
becomes `[1.3.0]`, `1.2.3!!` becomes `1.3.0!!`, and `strictly` keeps its
call or catalog entry.

A range with an upper bound, such as `[1.0,2.0)`, and a Gradle prefix such
as `1.2.+` are pinned by their range (the `held` field). `u` stays inside
them. A prefix moves past itself only after the pin question and keeps its
form, so `1.2.+` becomes `2.1.+`; a range stays read-only. See
[pinned ranges](../cli.md#pinned-ranges).

## Sources and privacy

The repositories a project uses are its sources.
`guget sources --ecosystem maven` and the TUI's `s` panel list them, public
repositories first. Each source row shows the scope `libraries`, `plugins`,
or `all`, with any content filter. Guget asks a repository about a package
only when Maven or Gradle would ask it, in the same order, so a private
package's name never reaches a repository the build does not use for it.

### Maven

Maven asks repositories in this order:

1. The repositories of the active `settings.xml` profiles. A profile is
   active when `<activeProfiles>` names it, when it is active by default,
   or when `-P` in `MAVEN_ARGS` names it. `-P !id` deactivates it.
2. The repositories of the POM's active profiles. A POM profile is active
   when `<activeProfiles>` or `-P` names it. A POM profile active by default
   is active only while no other profile of that POM is.
3. The POM's own repositories, then its parents'.
4. Maven Central, which every POM inherits.

Each profile Maven activates puts its repositories in front of the ones
before it, so the last active profile comes first. A repository keeps the
first place its ID appears, and later ones with the same ID are dropped. A
repository with the ID `central`, in a profile or a POM, replaces Maven
Central, so a company repository named `central` keeps every lookup away
from Maven Central. `<pluginRepositories>` serve plugins and extensions in
the same way.

A `<mirror>` in `~/.m2/settings.xml` replaces each repository it mirrors,
as Maven does: a mirror naming the repository's ID wins over `*`,
`external:*`, and `external:http:*`, and `!id` excludes a repository.

For versions and sources, Guget does not evaluate profile activation by JDK,
operating system, property, or file, or read `-P` from `.mvn/maven.config`.
Dependency trees do evaluate it; see [dependency trees](#dependency-trees).

### Gradle

Gradle asks only the repositories the build declares:

- A project's repositories are those in its own `repositories { }` block and
  in the root script's blocks for it: `allprojects { }`, `subprojects { }`,
  `project(":x") { }`, and `configure(...) { }`. The root script's own
  top-level `repositories { }` block serves only the root project.
- When a project declares any repositories, Gradle uses them and ignores the
  settings' `dependencyResolutionManagement` repositories. A project with
  none uses the settings' repositories.
- With `repositoriesMode` set to `PREFER_SETTINGS` or
  `FAIL_ON_PROJECT_REPOS`, Gradle uses only the settings' repositories.
  With `FAIL_ON_PROJECT_REPOS`, Gradle fails the build when a project
  declares repositories, and Guget warns.
- `classpath` dependencies of a `buildscript { }` block come from that
  block's repositories alone.
- Plugins come from the `pluginManagement` repositories, or the Gradle
  Plugin Portal when none are declared.

Content filters such as `includeGroup` and `excludeModule` are honored.
`exclusiveContent { forRepository { ... } filter { ... } }` sends the
groups and modules its filter includes to its repository only. No other
repository of the same block, Maven Central included, is asked for them,
even when it is declared first:

```kotlin
repositories {
    mavenCentral()
    exclusiveContent {
        forRepository { maven { url = uri("https://repo.corp.example/m2") } }
        filter { includeGroup("com.corp") }
    }
}
```

`mavenLocal()` is never asked. An init script, `init.gradle(.kts)` or a
script in `init.d/` in the Gradle user home (`GRADLE_USER_HOME`, else
`~/.gradle`), runs before every build and can change its repositories.
Guget does not run or read init scripts, so it warns when one exists.

### Proxies

Guget sends repository requests through the proxy Maven or Gradle would use:

- For Maven, the first active `<proxy>` in `settings.xml` whose
  `<protocol>` matches the repository's. A proxy for `http` also serves
  `https` repositories when there is no `https` proxy, as Maven does. Hosts
  in `<nonProxyHosts>`, such as `localhost|*.corp.example`, are reached
  directly. `<username>` and `<password>` go to the proxy.
- For Gradle, the `systemProp.https.proxyHost`, `proxyPort`, `proxyUser`, and
  `proxyPassword` properties for `https` repositories, and the
  `systemProp.http.*` ones for `http` repositories, from
  `~/.gradle/gradle.properties` or the build's root `gradle.properties`.
  `systemProp.http.nonProxyHosts` applies to both.

Without a configured proxy, Guget uses the `HTTPS_PROXY`, `HTTP_PROXY`, and
`NO_PROXY` environment variables.

### When a repository fails

When a repository fails, Guget asks the next one, as Maven and Gradle do.
If a later repository has the package, Guget uses its versions. The failed
repository may have had others, so the result is incomplete: the TUI marks
the package with `?` and names the repository, and `list`, `show --versions`,
`add`, and `update --all` warn and exit 7:

```text
maven: metadata may be incomplete: repo.corp.example: 401 Unauthorized (credentials missing) (org.slf4j:slf4j-api)
```

A repository that answers with a web page, such as a login page or a
captive portal, has not answered. Guget reports
`HOST: unreadable answer for GROUP:ARTIFACT`, and does not read the page
as a package with no versions.

A `401` or `403` says `(credentials missing)` when Guget sent none for the
repository, and `(credentials refused)` when the repository refused them.
See [credentials](#credentials).

### Credentials

Guget logs in to a private repository with the credentials Maven or Gradle
would use. A source row with credentials is marked as authenticated. Guget
never shows the credentials. It sends them only to the repository they
belong to. It never sends them to Maven Central, Google's Maven repository,
or the Gradle Plugin Portal. It never forwards them when a repository
redirects to another host.

For Maven, a `<server>` in `settings.xml` holds the credentials. Guget
matches the server's `<id>` to the repository's ID, or to the ID of the
mirror that replaces the repository, as Maven does:

```xml
<servers>
  <server>
    <id>corp</id>
    <username>deploy</username>
    <password>${env.CORP_PASSWORD}</password>
  </server>
  <server>
    <id>gitlab</id>
    <configuration>
      <httpHeaders>
        <property>
          <name>Private-Token</name>
          <value>${env.GITLAB_TOKEN}</value>
        </property>
      </httpHeaders>
    </configuration>
  </server>
</servers>
```

Guget sends `<username>` and `<password>` as basic authentication, and each
`<httpHeaders>` property as a header. `${env.NAME}` and `${user.home}` are
replaced as Maven replaces them. When a server's `${env.NAME}` is not set,
Guget warns, names the server, and asks the repository without credentials.
For a proxy, it connects without that proxy.

A server or proxy password encrypted with `mvn --encrypt-password`, written
as `{...}`, is decrypted with the master password in
`~/.m2/settings-security.xml`, as Maven 3 does, following a `<relocation>`
to another file. Guget warns, names the server, and asks the repository
without credentials when `settings-security.xml` is missing or its master
password does not decrypt the value. Maven 4's encrypted format,
`{[name=...,cipher=...]...}`, is not decrypted: Guget warns the same way.
Use `${env.NAME}` for that password instead.

For Gradle, the repository's `credentials` block holds the credentials.
Guget reads these forms:

- `credentials { username = ...; password = ... }`, in the Groovy or Kotlin
  DSL.
- `credentials(PasswordCredentials::class)` or
  `credentials(PasswordCredentials)`. Gradle reads the Gradle properties
  `<name>Username` and `<name>Password`, where `<name>` is the repository's
  `name`.
- `credentials(HttpHeaderCredentials::class) { name = ...; value = ... }`.

Each value can be:

- a string literal;
- a variable or extra property the script defines with a string;
- an environment variable, read with `System.getenv("X")` or
  `providers.environmentVariable("X")`;
- a Gradle property, read with `providers.gradleProperty("x")`,
  `findProperty("x")`, `property("x")`, `project.findProperty("x")`, a
  Kotlin `val x: String by project`, or a bare name in Groovy;
- two of these joined with `?:`, with `as String`, `.get()`, or `.orNull`
  after them.

Gradle properties come from `ORG_GRADLE_PROJECT_<name>` environment
variables first, then `~/.gradle/gradle.properties`, then the build's
`gradle.properties`. That is Gradle's order. `findProperty` and `property`
also read the project's own `gradle.properties`, before the build's.

Guget warns, and asks the repository without credentials, when the
credentials are written another way, when a variable or property is not set,
or when the build uses `AwsCredentials` or another kind of credentials.

An artifact found only in a repository other than Maven Central, Google's
Maven repository, or the Gradle Plugin Portal may be private. Guget never
sends its name to OSV or to Maven Central's search, and never links it to a
public page. See
[vulnerabilities and privacy](../tui.md#vulnerabilities-and-privacy).

## Search for a package

```bash
guget search jackson-databind --project . --ecosystem maven --format json
guget search com.example.corp:billing-client --project . --ecosystem maven
```

Package names are `groupId:artifactId`.

- A query written `group:artifact` is looked up exactly. Guget reads its
  `maven-metadata.xml` from the project's repositories in the order above,
  and returns that package alone, or nothing. The query never goes to a
  search service, so it is safe for private artifacts.
  `group:artifact:version` looks up the same package.
- No query with a colon goes to a search service. One that is not a
  `group:artifact`, such as a coordinate followed by another word, is
  refused.
- Any other query goes to Maven Central's search API at
  `search.maven.org`. It finds artifacts on Maven Central only. Nexus
  (`/service/rest/v1/search`) and Artifactory (`/api/search/gavc`) have
  search APIs, but Guget does not use them yet, so look up a private
  artifact by its exact `group:artifact`.
- A Gradle build that does not declare `mavenCentral()` or Central's URL
  has no search service, and neither does a Maven project whose
  `settings.xml` mirrors Central with a private repository, whatever other
  public repository it declares. Guget refuses free-text queries there and
  asks for the exact `group:artifact`.

In the TUI, press `/` to search and add.

## List versions

`v` in the TUI and `guget show <group:artifact> --versions` list the
artifact's versions, newest first, in Maven's order. Guget asks the
repositories the build declares in turn until one has the artifact. When that
is Maven Central, Google's repository, or the Gradle Plugin Portal, it also
adds the versions the others of these three list, if the build declares them,
as Gradle does for a dynamic version. KSP, for example, has its first
versions in Google's repository and the later ones in Maven Central. An
artifact found in one of your own repositories is asked for nowhere else. The newest stable version's POM supplies the description,
license, authors, and source repository; a parent POM supplies the ones the
POM inherits. A POM that declares a `<relocation>` marks the package as
relocated, with the new coordinates.

When Guget checks for updates, it also reads the POM of each dependency's
installed version from the repository that listed it. If that POM declares
a `<relocation>`, the dependency is marked deprecated with
`relocated to <group>:<artifact>` and the relocation's message. Maven still
resolves a relocated artifact, with a warning.

In a Gradle project, a plugin ID such as `org.jetbrains.kotlin.jvm` is looked
up through its marker artifact, `org.jetbrains.kotlin.jvm.gradle.plugin`.

## Add a package to a Maven project

```bash
guget add com.google.guava:guava --version 33.4.8-jre --project . --file pom.xml --dry-run
guget add org.junit.jupiter:junit-jupiter --version 5.11.4 --kind test --project . --file pom.xml
```

`--kind` is the Maven scope: `compile` (the default), `test`, `provided`, or
`runtime`. Guget appends a `<dependency>` to the POM's `<dependencies>`:

```xml
<dependency>
  <groupId>org.junit.jupiter</groupId>
  <artifactId>junit-jupiter</artifactId>
  <version>5.11.4</version>
  <scope>test</scope>
</dependency>
```

- `<scope>` is left out for `compile`, Maven's default.
- The version is written as a literal, even when the POM keeps other
  versions in properties or a BOM manages the artifact. When the POM or one
  of its parents in the workspace manages the artifact in
  `<dependencyManagement>` at exactly that version, `<version>` is left
  out, so the managed entry keeps owning it.
- The new element follows the indentation of the existing dependencies, and
  the POM's indentation and line endings.
- When the POM has no `<dependencies>`, Guget creates one where Maven's model
  order puts it: after `<properties>` and `<dependencyManagement>`, before
  `<repositories>` and `<build>`. When the POM separates its sections with
  blank lines, the new section gets one too. An empty `<dependencies/>` is
  filled in.
- `<dependencies>` inside `<dependencyManagement>` and profiles is left
  alone.

Maven allows one declaration of each artifact in `<dependencies>`. Guget
refuses to add an artifact already declared there, in any scope. Change the
existing declaration instead.

Since maven-dependency-plugin 3.11.0, Maven can add and remove a dependency
with `mvn dependency:add` and `mvn dependency:remove`. Guget edits the POM
itself, without running Maven. Like `-Dalign=true`, it leaves out a version
the POM already manages at the same value.
Guget's oracle tests check that Maven resolves the result: the added
dependency appears in `mvn dependency:tree` with its scope.

## Add a package to a Gradle project

```bash
guget add com.squareup.okhttp3:okhttp --version 4.12.0 --project . --file app/build.gradle.kts --dry-run
guget add io.mockk:mockk --version 1.13.13 --kind testImplementation --project . --file app/build.gradle.kts
```

`--kind` is the configuration: `implementation` (the default), `api`,
`testImplementation`, `compileOnly`, or `runtimeOnly`. `api` is offered only
when the build script applies `java-library` or the Android library plugin,
which provide it.

When the build has a version catalog at `gradle/libs.versions.toml`, Guget
adds the library to the catalog and declares it through its accessor:

```toml
[versions]
okhttp = "4.12.0"

[libraries]
okhttp = { module = "com.squareup.okhttp3:okhttp", version.ref = "okhttp" }
```

```kotlin
implementation(libs.okhttp)
```

- The entry follows the style most of the catalog's libraries use:
  `module = "g:a"` or `group = "g", name = "a"`, and `version.ref` into
  `[versions]` or an inline `version = "..."`, or a `"g:a:v"` string. A
  `[versions]` entry is written only in the `version.ref` style. An empty
  catalog gets Gradle's own style, `module` with `version.ref`.
- The alias is the artifact ID, lowercased, with dots and underscores as
  dashes. When the catalog already has that alias, Guget prefixes the
  group's last part (`squareup-okhttp`), then the whole group.
- A table whose keys are sorted gets the new key in sorted order. Otherwise
  the key goes after the table's last entry. A missing `[versions]` goes
  before the first table, and a missing `[libraries]` at the end.
- A library the catalog already has at the requested version is reused
  without changing the catalog. At another version, Guget refuses: update the
  catalog entry instead.

Without a catalog, Guget writes the coordinates in the build script:
`implementation("g:a:v")` in the Kotlin DSL, and `implementation 'g:a:v'` in
Groovy, with the parentheses and quotes the script's existing declarations
use.

The declaration goes into the script's top-level `dependencies { }` block,
after the last declaration in the same configuration, or at the end of the
block. The `dependencies` blocks inside `buildscript`, `subprojects`, and
`allprojects` are left alone. A script with no `dependencies` block gets one
at its end. A Gradle root project with only a settings file has no build
script to add to.

Gradle has no command that adds a dependency. The oracle tests check
that `gradle dependencies` resolves the added library in the configuration
it was added to.

## Remove a package

```bash
guget remove com.google.guava:guava --project . --file pom.xml --dry-run
```

In a POM, Guget deletes the `<dependency>` element and its line. When the
version came from a property in the same POM and nothing else in the POM
uses that property, the property goes too. A property in a POM packaged as
`pom` stays, because modules may inherit it. Guget refuses to remove:

- the `<parent>`;
- a `<dependencyManagement>` entry, which sets the version for other
  declarations here and in modules;
- a BOM import, which sets the versions of every dependency it manages;
- build plugins and extensions.

In a Gradle script, Guget deletes the declaration's statement, including a
closure such as `{ exclude(...) }` and a trailing `//` comment. When the
declaration used a catalog accessor and no other build script, bundle, or
catalog entry refers to that library, Guget removes its `[libraries]` entry,
and the `[versions]` entry it referred to when nothing else uses that one.
Variables and `gradle.properties` values are kept. Guget refuses to remove
Gradle plugins, because the script may use what a plugin adds, and a library
declared through a bundle, which declares other libraries too.

## Update a package

`u`, `v`, and `guget update` rewrite the literal that defines the version and
change nothing else: a POM's `<version>` or `<properties>` entry, a catalog
version, a `gradle.properties` value, a build-script variable, or the version
inside `"g:a:v"`. Maven and Gradle dependencies declare one exact version, and
`u` moves it to the newest stable version the project's Java release can use
(see below).

Versions follow Maven's `ComparableVersion` order, as Maven 3.9 compares
them: `1.0-alpha-1` < `1.0-beta` < `1.0-M1` < `1.0-RC1` < `1.0-SNAPSHOT` <
`1.0` = `1.0.0.Final` < `1.0-sp1` < `1.0.1`. Guget treats `alpha`, `beta`,
milestones, release candidates, `SNAPSHOT`, `preview`, `pre`, `ea`, `eap`,
`dev`, `incubating`, and `nightly` as prereleases. A stable version is offered only stable versions. A
prerelease is offered the newest prerelease only while no stable version is
newer than it.

A version with a variant qualifier stays on its variant: Guava's
`32.1.3-android` updates to the newest `-android` version, not `-jre`, and
mssql-jdbc's `12.6.1.jre8` to the newest `.jre8` version. This holds for
`u`, All Projects, and `guget update`. When a newer version of
another variant exists, the detail panel names it, and `v` still picks it. A version whose variant no published
version shares updates like any other.

The oracle tests check this target against
`versions-maven-plugin:display-dependency-updates` told to ignore prerelease
qualifiers, and against the version Gradle resolves for `+` with the same
rule.

### Name a lower Gradle version

Gradle installs the highest version anything asks for, unless an enforced
platform or a BOM sets it. When you name a version
with `v`, `--version`, or `add --version`, Guget resolves each classpath the
declaration is on and compares. A `compileOnly` library is judged on the compile
classpath, a `testImplementation` one on the two test classpaths, and an
`annotationProcessor` one on the processor path.

| Gradle would install another version | Guget |
| --- | --- |
| than a declaration names | writes it and warns which version Gradle installs |
| than a constraint names, wherever it applies | writes nothing and exits 4 |

These can ask for more:

- another module, through its POM or Gradle Module Metadata. A POM's `runtime`
  dependencies do not count on a compile classpath.
- a `platform(...)` or `enforcedPlatform(...)`, on the classpaths its own
  configuration is on. That includes a `java-platform` project of the build.
- a project of the build. Its `api` dependencies, platforms, and constraints
  count on your compile classpath, its `implementation` ones only at runtime.
- another declaration of the same module.

An `enforcedPlatform(...)` sets the version of what it lists, whether you name a
lower or a higher one: `commons-codec:commons-codec 1.16.0:
org.springframework.boot:spring-boot-dependencies 2.7.18 sets
commons-codec:commons-codec 1.15 (build.gradle); Gradle installs 1.15`.

With the `io.spring.dependency-management` plugin, a version the project
declares wins, so Guget does not warn. A constraint loses to the plugin's BOMs
and `dependency` entries, whether it is lower or higher. `update` moves a
constraint and a `dependency` entry of the same module together.

A declaration in a root script counts for the projects its block names:
`subprojects`, `allprojects`, `project(":x")`, and `configure(...)` with these, a
list of them, or `subprojects - project(":x")`. Projects without a build script
count too.

Guget does not run the script. It writes the version and warns `could not
check` when the script picks the projects with code, such as
`subprojects.findAll { ... }`, when a platform is an expression, when the
declaration is in a configuration Guget does not know, such as `kapt`, or when
the project's script, or a root script's block for it, has a
`resolutionStrategy` or applies another script with `apply from`.

These can change the version too, and Guget gives no warning about them:
`buildSrc`, convention plugins, and what other plugins add. The `classpath`
dependencies in `buildscript` and the versions in `plugins` are not checked.

### The Java release

`u` passes over a library version that needs a newer Java than the project
builds for, as Gradle does when it resolves the project. The detail panel gives
the reason: "3.0.0 needs Java 17, but this project builds for Java 11." `v`
marks such versions and can still pick one. The JSON output reports the release
as `"platform": "java 11"`.

Guget reads the release from the build files as written, and runs neither
Maven nor Gradle to learn it:

- **Maven**: the `maven-compiler-plugin`'s `<release>` in `<plugins>` or
  `<pluginManagement>`, else `maven.compiler.release`; then `<target>` or
  `maven.compiler.target`; then `<source>` or `maven.compiler.source`. The
  plugin's setting wins over the property, as in Maven. Properties are
  read through the POM and its parents in the workspace, then through
  the parents that come from a repository, such as
  `spring-boot-starter-parent`, which sets `maven.compiler.release` from
  `java.version`. Guget fetches those parents only while it looks up
  versions, from the repository that lists the first of them, with its
  credentials, and asks no other repository for its own parents. Until
  then, `platform` is `null` for such a project; once the versions are
  in, the JSON and the TUI show the release, `"platform": "java 17"`.
- **Gradle**: `options.release` of a `JavaCompile` task, then
  `targetCompatibility`, then `sourceCompatibility` (in `java { }` or
  Android's `compileOptions { }`), then a toolchain's `languageVersion` or
  Kotlin's `jvmToolchain(N)`, then Kotlin's `jvmTarget`. Guget reads the
  project's own script and the root script's `allprojects { }` and
  `subprojects { }` blocks, and only literal values: `17`, `'17'`, `1.8`,
  `JavaVersion.VERSION_17`, `JavaLanguageVersion.of(17)`,
  `JvmTarget.JVM_17`. A variable, a catalog value, `gradle.properties`,
  or a convention plugin (`buildSrc`, an included build) leaves the
  release unknown, even when a lower setting has a literal.

`1.8` is Java 8. When the release is unknown, nothing is checked and
`platform` is `null`.

A version's own Java need comes from the Gradle Module Metadata it
publishes: the `.module` file beside its POM, fetched from the repository
that answered for the package, with the same credentials. Guget takes the
lowest `org.gradle.jvm.version` among the variants a Java consumer would
use: library variants for the API or the runtime, and the `jvm` variants of
a Kotlin Multiplatform library, not the Android ones. Guget reads the files
for the versions `u` would take, newest first, and halves the range on each
read until it finds the newest version that fits. A dozen versions that
all need Java 17 cost a few reads, not twelve. The versions it skipped
between two that need a newer Java are marked unchecked, and `u` passes
over them too.

A version with no `.module` (libraries built with Maven publish none), or
whose `.module` names no Java version, is judged by its jar. Every class
file records the Java it was compiled for (class file version 52 is Java
8, 61 is Java 17), and Guget reads that from three classes without
downloading the jar. It asks the same repository, with the same
credentials, for byte ranges: the last 64 KB of the jar, which hold its
table of contents, more of that table only when its end names too few
classes, and the first kilobyte or so of each class. It takes the highest
Java of the three, and skips the classes under `META-INF/versions/`, which
a multi-release jar loads only on a newer Java, and `module-info.class`.
A jar usually costs one to four requests and about 70 KB, and only for the
versions the search reads.

A version is not checked when neither tells: a POM-only artifact, an
Android AAR, a missing jar, or a repository that ignores range requests.
Guget never downloads a whole jar for this. `u` offers a version that is
not checked, as npm's `u` offers a version with no `engines.node`, and the
JSON's `updateTargetCompatibility` is `null` for it. Plugins, BOMs, and
parent POMs are not checked: they run on the build's JDK or carry no code.

## Lockfiles and the commands Guget runs

Maven has no lockfile. Guget runs nothing after a Maven change.

A Gradle project with dependency locking has a `gradle.lockfile`, and a
`buildscript-gradle.lockfile` when it locks its build script's classpath. The
root project may also have a `settings-gradle.lockfile`.

An update, add, or remove, and the constraint `guget update` adds for a
vulnerable transitive module, write `gradle.lockfile` too, as
`./gradlew dependencies --update-locks` with the changed modules would
write it. Guget resolves each locked configuration as Gradle 7.6 to 9 do,
from POMs and Gradle Module Metadata, and runs no Gradle. An update inside
a dynamic version or range changes only the lockfile. When a dependency was
added or raised by hand and the lockfile still holds the old versions, the
edit brings those up to date too. Guget never creates a lockfile.

Guget covers a project that applies `java` or `java-library`, with plain
coordinates in Groovy or the Kotlin DSL, version catalogs, `platform()`
BOMs, and `constraints { }`. It leaves the lockfile to the restore when:

- the build has no wrapper naming Gradle 7.6 to 9;
- it applies a plugin other than `java`, `java-library`, `application`,
  `maven-publish`, `signing`, `idea`, `eclipse`, `base`, `checkstyle`,
  `pmd`, and `jacoco`, or the build has `buildSrc`, included builds,
  script plugins, or `project(...)` dependencies;
- it locks a configuration other than the Java classpaths and annotation
  processors, such as `checkstyle` under `lockAllConfigurations()`;
- the build sets resolution rules, exclusions, strict or rich versions,
  or a Java version for single tasks;
- a module's metadata needs capabilities, rules, or relocations;
- the lockfile differs from Guget's resolution of the build in another way,
  such as a locked module that no declaration brings in.

The status line then says why, as in `gradle.lockfile is left to restore:
buildSrc adds build logic`. `buildscript-gradle.lockfile` and
`settings-gradle.lockfile` are always left to the restore when the edit
changes what they lock.

Then `r` in the TUI, `guget restore`, and `--restore` run, in the build's
directory:

```bash
./gradlew :app:dependencies --update-locks com.example:lib
```

The coordinates are the dependencies Guget changed or removed, and every
declaration that shares their catalog version or property. `--update-locks`
leaves every other locked version alone, so a dynamic version such as `1.+`
is not re-resolved, and lets a removed module and what only it needed drop
out of the lockfile. Guget runs `--write-locks`, which re-resolves every
lock, only when nothing is listed, or when a plugin changed in a build that
locks its build script's classpath, where the plugin's implementation is
locked under coordinates the plugin ID does not name. A plugin change in a
build without a `buildscript-gradle.lockfile` needs no lockfile update.

When the build has `gradle/verification-metadata.xml`, the same command also
updates it, with the checksum kinds the file already uses, and `pgp` when it
verifies signatures:

```bash
./gradlew :app:dependencies --update-locks com.example:lib --write-verification-metadata pgp,sha256
```

A build that verifies dependencies but has no lockfile runs
`./gradlew help --write-verification-metadata` with the checksum kinds the
file already uses (`sha256` when it has none), plus `pgp` when it verifies
signatures. Gradle marks the
entries it adds with `origin="Generated by Gradle"`. Review them before you
commit them, because Gradle records whatever checksums it downloaded.

Guget uses `gradlew` from the build's directory, `sh gradlew` when the
wrapper is not executable, `gradlew.bat` on Windows, or `gradle` from
`PATH`.

## Dependency trees

`t` in the TUI shows what a version declares in its POM's `<dependencies>`:
each dependency with its scope, and `optional` for an optional one. A
version written as a property is shown resolved through the POM and its
parents. A missing version is looked up in their `<dependencyManagement>`
and in the BOMs they import. Guget follows at most 24 POMs for one version.

`T` and `--include-transitive` show the resolved graph:

- Maven: Guget resolves the graph itself from the POMs, as Maven 3.9 does
  for `mvn dependency:tree`, without running Maven. It reads each POM with
  its parents, properties, `<dependencyManagement>`, imported BOMs, and
  profiles; follows scopes, optional dependencies, exclusions, version
  ranges, and relocations; and settles each conflict for the nearest
  version, then the first declared. The project's own
  `<dependencyManagement>` sets the versions of transitive dependencies.
  POMs come over HTTP from the repositories the project uses, with your
  `settings.xml` mirrors and credentials. Modules of the same build come
  from their `pom.xml` files and are marked as local. A dependency whose POM
  no repository has is shown without children, as Maven shows it with a
  warning. Profiles count as active when `settings.xml`
  `<activeProfiles>` or `-P` in `MAVEN_ARGS` names them, by default, or by
  their `<activation>`: the JDK in `JAVA_HOME` or on `PATH` (read from its
  `release` file, not run), the operating system, an environment variable
  or Java system property Guget can see, or a file next to the project's
  own POM.
- Gradle with a `gradle.lockfile`: Guget reads every locked module from the
  lockfile, without running Gradle. The lockfile does not record what
  requires what, so Guget takes those lines from the estimate described
  below. When the lockfile does not fit the build script, Guget estimates the
  difference and marks the tree approximate.
- Gradle without a lockfile: Guget estimates the runtime classpath's tree
  itself, without running Gradle or the build's scripts, and marks it
  approximate: `T`'s title ends in `approximate`, and in JSON a `why` row has `approximate: true`, as does a
  transitive `list` row. Guget starts from what the project's build script
  declares for the runtime classpath (`implementation`, `api`,
  `runtimeOnly`, and an Android module's `release` ones), catalog entries
  included, from what the root script's `subprojects`, `allprojects`,
  `project(":x")` and `configure(...)` blocks declare for it, and from the
  project dependencies it declares, such as
  `project(":lib")` or `projects.lib`, which show as their path with their
  own declarations below them. It reads each module's Gradle Module Metadata
  (the `.module` file) when the module was published with one, taking the
  variant for the classpath (the Android variant in an Android project), and
  the module's POM otherwise. Each module gets the highest version any part
  of the tree asks for, as Gradle's conflict rule does, and constraints from
  `platform(...)`, from a dependency on a platform, and from module
  metadata raise versions of modules already in the tree. An
  `enforcedPlatform(...)` sets them, also to a lower version. With the Spring
  Boot and dependency-management plugins applied, Spring Boot's BOM, at the
  plugin's version, sets every module's version and exclusions, as the
  plugin does; BOMs that `dependencyManagement { imports { mavenBom } }`
  names do too. A version the project declares wins over both. Kotlin's `jvm` and `android` plugins, when the build script
  applies them with a version, add `kotlin-stdlib` at that version.

## Limits

- Guget does not decrypt Maven 4's encrypted passwords, read repositories
  or credentials from an init script or a plugin, or use AWS or Google
  Cloud credentials.
- Outside dependency trees, Guget does not evaluate profile activation by
  JDK, operating system, property, or file. It never reads
  `.mvn/maven.config`.
- Free-text search covers Maven Central only. Google's Maven repository, the
  Gradle Plugin Portal, and private repositories need the exact
  `group:artifact`.
- Gradle plugins are listed and updated, but not added or removed.
- Guget adds Gradle libraries to `gradle/libs.versions.toml` only, not to
  catalogs the settings script names under other names.
- A catalog library written as its own table (`[libraries.okhttp]`) is not
  removed from the catalog when its last use goes.
- Profiles' dependencies are not listed or edited.
- A Gradle tree without a lockfile is an estimate. Guget does not see what
  plugins and convention plugins in `buildSrc` or an included build add or
  change, `resolutionStrategy` rules, capabilities, component metadata
  rules, or rejected versions. On spring-petclinic the estimate matched
  `gradle dependencies` module for module; on nowinandroid, whose convention
  plugins add many libraries, it found 50 to 100% of each module's
  packages. Turn on dependency locking for the exact versions.
- Maven trees do not see properties set with `-D` on Maven's command line or
  in `.mvn/maven.config`, so a profile activated only by such a property is
  left out.

## Troubleshooting

**A Maven dependency shows `version managed by ...` and is read-only.** Its
version comes from a parent or BOM outside the workspace. Update it there, or
open the workspace that holds the parent.

**Versions fail with `401` or `403` from a company repository.** Guget found
no credentials it could use for that repository. Check that its source row
is marked as authenticated, and look for a warning when Guget loads the
workspace. For Maven, the `<server>` ID must match the repository's ID, or
the ID of the mirror that replaces it. An encrypted password needs
`~/.m2/settings-security.xml`; replace a Maven 4 encrypted password with
`${env.NAME}`. For Gradle, set the environment variable or Gradle property
the `credentials` block reads.

**A company repository times out, but Maven or Gradle reaches it.** The build
tool may reach it through a proxy that Guget does not see. Guget reads the
proxy from `<proxies>` in `settings.xml` and from the `systemProp.*.proxy*`
properties in `gradle.properties`, not from `MAVEN_OPTS`, `GRADLE_OPTS`, or
`-D` options.

**Search finds nothing for an internal artifact.** Free-text search covers
Maven Central only. Type the exact `group:artifact`.

**A Maven `T` differs from `mvn dependency:tree`.** Check the profiles
first. Maven may activate a profile through a `-D` property or
`.mvn/maven.config`, which Guget does not read. Add the profile's ID to
`MAVEN_ARGS` as `-P<id>`, or to `<activeProfiles>` in `settings.xml`.

**A Gradle `T` differs from `gradle dependencies`.** Without a
`gradle.lockfile`, `T` is Guget's estimate from the build script and the
published metadata. Packages that a plugin or a convention plugin adds, and
versions its rules change, are missing or differ. Turn on [dependency
locking](https://docs.gradle.org/current/userguide/dependency_locking.html)
and run `./gradlew dependencies --write-locks`; `T` then shows every
locked version.

**After an add, Gradle fails with `not part of the dependency lock state`.**
The lockfile is older than the build script. Run `guget restore`, or
`./gradlew dependencies --write-locks`.
