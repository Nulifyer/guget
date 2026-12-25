const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawnSync } = require("node:child_process");

const repository = path.resolve(__dirname, "..");
const temporary = fs.mkdtempSync(path.join(os.tmpdir(), "guget-vscode-host-"));

const csproj = '<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>';

// On Windows `code` is code.cmd, which spawnSync cannot run without a shell.
// Run the Code.exe it wraps, as @vscode/test-electron does; the extension
// host exits when the tests finish, so --wait is not needed there.
function vscodeExecutable() {
  if (process.env.VSCODE_EXECUTABLE_PATH) return process.env.VSCODE_EXECUTABLE_PATH;
  if (process.platform !== "win32") return "code";
  for (const dir of (process.env.PATH || "").split(path.delimiter)) {
    if (dir && fs.existsSync(path.join(dir, "code.cmd"))) {
      const exe = path.resolve(dir, "..", "Code.exe");
      if (fs.existsSync(exe)) return exe;
    }
  }
  throw new Error("Code.exe not found: put VS Code's bin folder on PATH or set VSCODE_EXECUTABLE_PATH");
}

function writeFiles(root, files) {
  fs.mkdirSync(root, { recursive: true });
  for (const [name, content] of Object.entries(files)) {
    const file = path.join(root, ...name.split("/"));
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, content);
  }
}

// A copy of the extension with a release's version, which the automatic
// update compares with guget's.
function releasedExtension(version) {
  const copy = path.join(temporary, `extension-${version}`);
  const manifest = JSON.parse(fs.readFileSync(path.join(repository, "package.json"), "utf8"));
  writeFiles(copy, { "package.json": JSON.stringify({ ...manifest, version }) });
  for (const item of ["dist", "icon.svg", "icon.png", "test"]) {
    fs.cpSync(path.join(repository, item), path.join(copy, item), { recursive: true });
  }
  return copy;
}

// Puts a stand-in guget where the extension looks for one. --version and
// detect answer from the files beside it, self-update runs the shell text
// given, and anything else runs like the TUI until it is stopped. It logs
// every call.
function standInGuget(home, { version, projects, selfUpdate = "exit 1" }) {
  const dir = path.join(home, ".local", "bin");
  writeFiles(dir, {
    version,
    "detect.json": JSON.stringify({
      schemaVersion: 1, command: "detect", status: "ok",
      ecosystems: [{ ecosystem: "nuget", projects: 1, tools: [], features: ["tui"], manifests: ["*.csproj"] }],
      manifestNames: ["package.json", "pom.xml"], manifestPatterns: ["*.csproj"],
      projects: projects.map(projectPath => ({ projectPath })),
    }),
    guget: `#!/bin/sh
dir='${dir}'
echo "$*" >> "$dir/calls.log"
case "$1" in
  --version) echo "guget $(cat "$dir/version")" ;;
  detect) case "$(cat "$dir/version")" in 1.*) exit 1 ;; esac; cat "$dir/detect.json" ;;
  self-update) [ "$2" = --check ] || { ${selfUpdate}; } ;;
  config) echo true ;;
  *) while :; do sleep 1; done ;;
esac
`,
  });
  fs.chmodSync(path.join(dir, "guget"), 0o755);
}

// Runs one suite of host-smoke.cjs in its own VS Code, with its own profile
// and home folder. open is what VS Code opens, relative to the workspace.
function runSuite(name, { files, folder = ".", open = folder, settings = {}, guget, extension = repository }) {
  const base = path.join(temporary, name);
  const workspace = path.join(base, "workspace");
  writeFiles(workspace, files);
  writeFiles(path.join(base, "user-data", "User"), { "settings.json": JSON.stringify(settings) });
  fs.mkdirSync(path.join(base, "home"), { recursive: true });
  if (guget) standInGuget(path.join(base, "home"), guget);
  const resultPath = path.join(base, "result.json");
  const result = spawnSync(vscodeExecutable(), [
    "--new-window", "--wait", "--disable-gpu", "--no-sandbox",
    "--skip-welcome", "--skip-release-notes", "--disable-workspace-trust",
    `--user-data-dir=${path.join(base, "user-data")}`,
    `--extensions-dir=${path.join(base, "extensions")}`,
    `--extensionDevelopmentPath=${extension}`,
    `--extensionTestsPath=${path.join(extension, "test", "host-smoke.cjs")}`,
    path.join(workspace, open),
  ], {
    stdio: "inherit", timeout: 120000,
    env: {
      ...process.env, HOME: path.join(base, "home"), GUGET_NO_UPDATE_CHECK: "",
      GUGET_HOST_SUITE: name, GUGET_HOST_WORKSPACE: path.join(workspace, folder), GUGET_HOST_RESULT_PATH: resultPath,
    },
  });
  if (result.error) throw result.error;
  const evidence = fs.existsSync(resultPath) ? JSON.parse(fs.readFileSync(resultPath, "utf8")) : {};
  if (result.status !== 0 || !evidence.checked) {
    throw new Error(`Extension-host suite ${name} failed with exit code ${result.status}: ${evidence.error ?? "no result"}`);
  }
  console.log(`Extension-host suite ${name} passed: VS Code ${evidence.vscodeVersion}; checked: ${evidence.checked.join(", ")}`);
}

// The suites never check for guget releases over the network: either the
// check is off or guget is a stand-in.
const offline = { "guget.checkForUpdates": false };

try {
  runSuite("lifecycle", { files: { "a/A.csproj": csproj, "b/B.csproj": csproj }, settings: offline });
  // The stand-in executables are shell scripts, and these suites rely on
  // HOME to place them.
  if (process.platform !== "win32") {
    // The folder is below one named build, which must not stop rescans.
    runSuite("targets", {
      folder: "build/repo",
      files: {
        "build/repo/App.slnx": "<Solution />",
        "build/repo/src/App/App.csproj": csproj,
        "build/repo/build/_build.csproj": csproj,
        "build/repo/mvn/pom.xml": "<project><modules><module>a</module></modules></project>",
        "build/repo/mvn/a/pom.xml": "<project><modules><module>b</module></modules></project>",
        "build/repo/mvn/a/b/pom.xml": "<project/>",
        "build/repo/js/package.json": '{"workspaces":["src/web"]}',
        "build/repo/js/src/Web.slnx": "<Solution />",
        "build/repo/js/src/web/package.json": '{"name":"web"}',
      },
      // build/_build.csproj is not listed, as when it is git-ignored.
      guget: {
        version: "2.0.0",
        projects: ["src/App/App.csproj", "mvn/pom.xml", "mvn/a/pom.xml", "mvn/a/b/pom.xml", "js/package.json", "js/src/web/package.json"],
      },
      settings: offline,
    });
    runSuite("lone-file", { files: { "App.csproj": csproj }, open: "App.csproj", settings: offline, guget: { version: "2.0.0", projects: ["App.csproj"] } });
    runSuite("install-offer", { files: { "readme.txt": "" }, settings: offline });
    runSuite("auto-update", {
      files: { "package.json": "{}" }, extension: releasedExtension("2.0.0"),
      guget: {
        version: "1.12.0",
        projects: ["package.json"],
        selfUpdate: 'while [ ! -e "$HOME/gate" ]; do sleep 0.1; done; echo 2.0.0 > "$dir/version"; echo "Updated guget to 2.0.0."',
      },
    });
  }
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
} finally {
  fs.rmSync(temporary, { recursive: true, force: true });
}
