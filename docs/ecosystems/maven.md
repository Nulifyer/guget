# Manage Maven and Gradle dependencies

Guget manages the dependencies of JVM projects: Maven projects (`pom.xml`)
and Gradle builds written in Groovy or the Kotlin DSL, with version catalogs,
`gradle.properties`, and dependency lockfiles. That covers Java, Kotlin, and
Android projects.

Guget reads POMs and build scripts as files. It does not run Maven or Gradle
to list or update packages. It runs them only to show a dependency tree and
to update a Gradle lockfile.

## Files Guget reads

| File | What Guget reads |
| --- | --- |
| `pom.xml` | `<parent>`, `<dependencies>`, `<dependencyManagement>`, `<build><plugins>`, `<pluginManagement>`, `<extensions>`, `<properties>`, `<repositories>`, `<pluginRepositories>`, and `<modules>`, including the modules of profiles. |
| Parent POMs | The POM at `<relativePath>` (`../pom.xml` by default), or another POM of the workspace with the parent's coordinates, for properties, managed versions, and repositories. |
| `settings.gradle`, `settings.gradle.kts` | `include`, `projectDir`, `rootProject.name`, `includeBuild`, catalogs named in `versionCatalogs`, `pluginManagement` and `dependencyResolutionManagement` repositories, and plugins. |
| `build.gradle`, `build.gradle.kts` | `dependencies`, `constraints`, `plugins`, `repositories` with their content filters, and string variables and extra properties that hold versions. |
| `gradle/libs.versions.toml` and other catalogs | `[versions]`, `[libraries]`, `[plugins]`, and `[bundles]`. |
| `gradle.properties` | Properties a build script reads a version or a credential from, in the project's folder and the build's root. |
| `~/.gradle/gradle.properties` | Properties a build script reads a credential from. `GRADLE_USER_HOME` moves it. |
| `gradle.lockfile` | The installed version of each locked module. |
| `~/.m2/settings.xml` | `<mirrors>`, which replace the repositories they mirror, and `<servers>`, which hold their credentials. A `-s` or `--settings` in `MAVEN_ARGS` names another file. |
| `conf/settings.xml` of the Maven installation | The same, for every user. The user's file wins for a mirror or server with the same ID. Guget finds the installation through `MAVEN_HOME` or the `mvn` on `PATH`, unless `MAVEN_ARGS` names a file with `-gs` or `--global-settings`. |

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
literal: a range such as `[1.0,2.0)`, a dynamic version such as `1.+` or
`latest.release`, a rich version constraint, a property not defined in the
workspace, or a version managed by a parent or a BOM outside the workspace.

## Sources and privacy

The repositories a project uses are its sources.
`guget sources --ecosystem maven` and the TUI's `s` panel list them, public
repositories first.

- Maven asks the repositories the POM and its parents declare, in that
  order, then Maven Central, which every POM inherits. A repository with the
  ID `central` replaces Maven Central. A `<mirror>` in `~/.m2/settings.xml`
  replaces each repository it mirrors, as Maven does: a mirror naming the
  repository's ID wins over `*`, `external:*`, and `external:http:*`, and
  `!id` excludes a repository.
  `<pluginRepositories>` serve plugins and extensions.
- Gradle asks exactly the repositories the build declares: the project's
  own, the root script's, then `dependencyResolutionManagement` in the
  settings. Content filters such as `includeGroup` and `excludeModule` are
  honored. Plugins come from the `pluginManagement` repositories, or the
  Gradle Plugin Portal when none are declared. `mavenLocal()` is never asked.

Each source row shows the scope `libraries`, `plugins`, or `all`, with any
content filter.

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
replaced as Maven replaces them.

Guget does not decrypt a password encrypted with `settings-security.xml`,
written as `{...}`. It warns that it cannot use that server, names the
server, and asks the repository without credentials. Use `${env.NAME}` for
the password instead.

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
- Any other query goes to Maven Central's search API at
  `search.maven.org`. It finds artifacts on Maven Central only. Private
  repositories such as Nexus and Artifactory have no search API Guget can
  rely on, so look up a private artifact by its exact `group:artifact`.
- A Gradle build that does not declare `mavenCentral()` has no search
  service. Guget refuses free-text queries there and asks for the exact
  `group:artifact`.

In the TUI, press `/` to search and add.

## List versions

`v` in the TUI and `guget show <group:artifact> --versions` list every
version the first repository that has the artifact publishes, newest first,
in Maven's order. The newest stable version's POM supplies the description,
license, authors, and source repository; a parent POM supplies the ones the
POM inherits. A POM that declares a `<relocation>` marks the package as
relocated, with the new coordinates.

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
  versions in properties or a BOM manages the artifact.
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

Maven has no command that adds a dependency, so there is no tool output to
copy. Guget's oracle tests check that Maven resolves the result: the added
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

Gradle has no command that adds a dependency either. The oracle tests check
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

`u`, `a`, and `guget update` rewrite the literal that defines the version
and change nothing else: a POM's `<version>` or `<properties>` entry, a
catalog version, a `gradle.properties` value, a build-script variable, or the
version inside `"g:a:v"`. Maven and Gradle dependencies declare one exact
version, so `u` and `a` both move to the latest stable version.

Versions follow Maven's `ComparableVersion` order, as Maven 3.9 compares
them: `1.0-alpha-1` < `1.0-beta` < `1.0-M1` < `1.0-RC1` < `1.0-SNAPSHOT` <
`1.0` = `1.0.0.Final` < `1.0-sp1` < `1.0.1`. Guget treats `alpha`, `beta`,
milestones, release candidates, `SNAPSHOT`, `preview`, `ea`, and `dev` as
prereleases. A stable version is offered only stable versions. A
prerelease is offered the newest prerelease only while no stable version is
newer than it.

A version with a variant qualifier stays on its variant: Guava's
`32.1.3-android` updates to the newest `-android` version, not `-jre`.

The oracle tests check this target against
`versions-maven-plugin:display-dependency-updates` told to ignore prerelease
qualifiers, and against the version Gradle resolves for `+` with the same
rule.

## Lockfiles and the commands Guget runs

Maven has no lockfile. Guget runs nothing after a Maven change.

A Gradle project with dependency locking has a `gradle.lockfile`. After an
update, add, or remove, `guget restore` and `--restore` run, in the build's
directory:

```bash
./gradlew :app:dependencies --update-locks com.example:lib
```

The coordinates are the dependencies Guget changed, and every declaration
that shares their catalog version or property. When nothing is listed, such
as after a removal, Guget runs `--write-locks`, which re-resolves the whole
lockfile. Guget uses `gradlew` from the build's directory, `sh gradlew` when
the wrapper is not executable, `gradlew.bat` on Windows, or `gradle` from
`PATH`.

## Dependency trees

`t` in the TUI shows what a version declares in its POM's `<dependencies>`:
each dependency with its scope, and `optional` for an optional one. A
version written as a property is shown resolved through the POM and its
parents. A missing version is looked up in their `<dependencyManagement>`
and in the BOMs they import. Guget follows at most 24 POMs for one version.

`T` and `--include-transitive` show the resolved graph:

- Maven: Guget runs
  `mvn -B -q dependency:tree -DoutputType=tgf -DoutputFile=<temp file>` and
  reads the result. A module of a multi-module build runs from the outermost
  aggregator with `-pl <module> -am`, so the build's other modules resolve
  from the reactor. Guget uses `mvnw` when the build has one. The command
  reads POMs only, but needs `maven-dependency-plugin` from your
  repositories or your local repository.
- Gradle with a `gradle.lockfile`: Guget reads every locked module from the
  lockfile, without running Gradle. The lockfile does not record what
  requires what, so the modules have no children.
- Gradle without a lockfile: Guget runs
  `gradle -q --console=plain :app:dependencies --configuration runtimeClasspath`
  (`releaseRuntimeClasspath` for an Android module) and reads the tree.
  Constraints and unresolved entries are left out. A project dependency
  shows as its path, such as `:lib`.

## Limits

- Guget does not decrypt passwords encrypted with `settings-security.xml`,
  read credentials from an init script or a plugin, or use AWS or Google
  Cloud credentials.
- Free-text search covers Maven Central only. Google's Maven repository, the
  Gradle Plugin Portal, and private repositories need the exact
  `group:artifact`.
- Gradle plugins are listed and updated, but not added or removed.
- Guget adds Gradle libraries to `gradle/libs.versions.toml` only, not to
  catalogs the settings script names under other names.
- A catalog library written as its own table (`[libraries.okhttp]`) is not
  removed from the catalog when its last use goes.
- Profiles' dependencies are not listed or edited.
- Dependency trees need Maven or Gradle installed, and for Maven,
  `maven-dependency-plugin`.

## Troubleshooting

**A Maven dependency shows `version managed by ...` and is read-only.** Its
version comes from a parent or BOM outside the workspace. Update it there, or
open the workspace that holds the parent.

**Versions fail with `401` or `403` from a company repository.** Guget found
no credentials it could use for that repository. Check that its source row
is marked as authenticated, and look for a warning when Guget loads the
workspace. For Maven, the `<server>` ID must match the repository's ID, or
the ID of the mirror that replaces it. Replace an encrypted password with
`${env.NAME}`. For Gradle, set the environment variable or Gradle property
the `credentials` block reads.

**Search finds nothing for an internal artifact.** Free-text search covers
Maven Central only. Type the exact `group:artifact`.

**`T` fails with `maven-dependency-plugin could not be resolved`.** Maven
needs the plugin to print the tree. Run `mvn dependency:tree` once with
access to Maven Central or your mirror, so the plugin reaches your local
repository.

**`T` fails with `configuration 'runtimeClasspath' not found`.** The project
applies no Java plugin, such as a Gradle root project that only configures
its subprojects. Open a subproject instead.

**After an add, Gradle fails with `not part of the dependency lock state`.**
The lockfile is older than the build script. Run `guget restore`, or
`./gradlew dependencies --write-locks`.
