const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { spawnSync } = require("node:child_process");

const temporary = fs.mkdtempSync(path.join(os.tmpdir(), "guget-vscode-host-"));
const workspace = path.join(temporary, "workspace");
fs.mkdirSync(workspace);
fs.writeFileSync(path.join(workspace, "App.csproj"), '<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><TargetFramework>net8.0</TargetFramework></PropertyGroup></Project>');
// The smoke test never checks for guget releases over the network.
const userSettings = path.join(temporary, "user-data", "User");
fs.mkdirSync(userSettings, { recursive: true });
fs.writeFileSync(path.join(userSettings, "settings.json"), JSON.stringify({ "guget.checkForUpdates": false }));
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

try {
  const resultPath = path.join(temporary, "result.json");
  const result = spawnSync(vscodeExecutable(), [
    "--new-window", "--wait", "--disable-gpu", "--no-sandbox",
    "--skip-welcome", "--skip-release-notes", "--disable-workspace-trust",
    `--user-data-dir=${path.join(temporary, "user-data")}`,
    `--extensions-dir=${path.join(temporary, "extensions")}`,
    `--extensionDevelopmentPath=${path.resolve(__dirname, "..")}`,
    `--extensionTestsPath=${path.join(__dirname, "host-smoke.cjs")}`,
    workspace,
  ], {
    stdio: "inherit", timeout: 120000,
    env: { ...process.env, GUGET_HOST_RESULT_PATH: resultPath },
  });
  if (result.error) throw result.error;
  if (result.status !== 0) {
    process.exitCode = result.status ?? 1;
  } else {
    const evidence = JSON.parse(fs.readFileSync(resultPath, "utf8"));
    console.log(`Extension-host smoke passed: VS Code ${evidence.vscodeVersion}; terminal lifecycle checked: ${evidence.terminalLifecycleChecked}`);
  }
} finally {
  fs.rmSync(temporary, { recursive: true, force: true });
}
