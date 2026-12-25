const assert = require("node:assert/strict");
const fs = require("node:fs/promises");
const os = require("node:os");
const path = require("node:path");
const vscode = require("vscode");

const workspace = process.env.GUGET_HOST_WORKSPACE;
const inWorkspace = file => path.join(workspace, ...file.split("/"));

async function until(check, what) {
  for (let i = 0; i < 100; i++) {
    const value = await check();
    if (value) return value;
    await new Promise(resolve => setTimeout(resolve, 100));
  }
  assert.fail(`timed out waiting for ${what}`);
}

async function activate() {
  const extension = vscode.extensions.getExtension("nulifyer.guget");
  assert.ok(extension, "guget extension is installed in the development host");
  await extension.activate();
  assert.ok(extension.isActive);
}

// The calls of the stand-in guget the runner put in HOME, by their first word.
async function calls(name) {
  const log = await fs.readFile(path.join(process.env.HOME, ".local", "bin", "calls.log"), "utf8").catch(() => "");
  return log.split("\n").filter(line => line.startsWith(name));
}

// Runs a command that opens guget and returns the terminal it creates.
async function opened(command, ...args) {
  const before = new Set(vscode.window.terminals);
  await vscode.commands.executeCommand(command, ...args);
  const terminal = vscode.window.terminals.find(item => !before.has(item));
  assert.ok(terminal, `${command} creates a real editor terminal`);
  return terminal;
}

async function close(terminal) {
  const closed = new Promise(resolve => {
    const subscription = vscode.window.onDidCloseTerminal(item => {
      if (item === terminal) { subscription.dispose(); resolve(); }
    });
  });
  terminal.dispose();
  await closed;
}

async function opensAt(file, folder, select = file) {
  const terminal = await opened("guget.manageProject", vscode.Uri.file(inWorkspace(file)));
  try {
    assert.deepEqual(terminal.creationOptions.shellArgs, ["-p", inWorkspace(folder), "--select", inWorkspace(select)]);
  } finally {
    await close(terminal);
  }
}

// Records the notifications the extension shows. The test shares the
// extension's vscode module.
function recordNotifications(answer = () => undefined) {
  const shown = [];
  for (const name of ["showInformationMessage", "showWarningMessage", "showErrorMessage"]) {
    vscode.window[name] = async (message, ...items) => {
      shown.push({ message, items });
      return answer(message, items);
    };
  }
  return shown;
}

const suites = {
  async lifecycle() {
    await activate();
    const commands = await vscode.commands.getCommands(true);
    for (const command of ["guget.manage", "guget.manageProject", "guget.installOrUpdate"]) {
      assert.ok(commands.includes(command));
    }
    const projects = await vscode.workspace.findFiles("**/*.csproj");
    assert.equal(projects.length, 2);
    // Real terminal creation needs a long-lived process with no guget-specific
    // dependencies. The platform-neutral mocked suite covers Windows ownership.
    if (process.platform === "win32") return ["activation"];
    const temporary = await fs.mkdtemp(path.join(os.tmpdir(), "guget-host-process-"));
    const executable = path.join(temporary, "guget-test");
    const config = vscode.workspace.getConfiguration("guget");
    const original = config.get("binaryPath");
    const terminals = [];
    try {
      await fs.writeFile(executable, "#!/bin/sh\n[ \"$1\" = detect ] && exit 1\nwhile :; do sleep 1; done\n", { mode: 0o755 });
      await config.update("binaryPath", executable, vscode.ConfigurationTarget.Global);
      for (const project of projects) {
        terminals.push(await opened("guget.manageProject", project));
      }
      await vscode.commands.executeCommand("guget.manageProject", projects[0]);
      assert.equal(vscode.window.terminals.length, 2, "an open session is shown, not opened again");
      assert.deepEqual(terminals.map(item => item.name).sort(), ["guget: a", "guget: b"]);
      await close(terminals[1]);
      assert.ok(vscode.window.terminals.includes(terminals[0]), "closing B preserves A");
      await close(terminals[0]);
    } finally {
      terminals.forEach(terminal => terminal.dispose());
      await config.update("binaryPath", original, vscode.ConfigurationTarget.Global);
      await fs.rm(temporary, { recursive: true, force: true });
    }
    return ["activation", "terminal lifecycle", "one session per folder"];
  },

  async targets() {
    await activate();
    await opensAt("src/App/App.csproj", ".");
    await opensAt("build/_build.csproj", "build");
    await opensAt("mvn/a/b/pom.xml", "mvn");
    await opensAt("js/src/web/package.json", "js");
    // The workspace is below a folder named build, which the scan ignores
    // only inside the workspace.
    const scans = async () => (await calls("detect")).length;
    const before = await scans();
    await fs.writeFile(inWorkspace("New.csproj"), "<Project/>");
    await until(async () => await scans() > before, "a rescan for a new project");
    return ["skipped project", "nested Maven module", "npm member below a solution", "rescan below build/"];
  },

  async "lone-file"() {
    assert.equal(vscode.workspace.workspaceFolders, undefined);
    // Running the command activates the extension, as the button does.
    await opensAt("App.csproj", ".");
    return ["project without a folder"];
  },

  async "install-offer"() {
    const shown = recordNotifications();
    await activate();
    assert.equal(shown.length, 0, "a folder without manifests gets no offer");
    await fs.writeFile(inWorkspace("package.json"), "{}");
    await until(() => shown.length > 0, "the install offer");
    assert.deepEqual(shown[0].items, ["Install guget", "Not Now", "Don't Ask Again"]);
    await fs.writeFile(inWorkspace("go.mod"), "module m\n");
    await new Promise(resolve => setTimeout(resolve, 1500));
    assert.equal(shown.length, 1, "the offer shows once");
    // The command leads to the install as well.
    await vscode.commands.executeCommand("guget.manage");
    assert.equal(shown.length, 2);
    assert.ok(shown[1].items.includes("Install guget"));
    assert.equal(vscode.window.terminals.length, 0);
    return ["install offer"];
  },

  async "auto-update"() {
    // The stand-in's self-update waits for the gate, so nothing shows before
    // this records it.
    const shown = recordNotifications();
    const gate = path.join(process.env.HOME, "gate");
    await activate();
    await until(async () => (await calls("self-update")).length > 0, "guget self-update");
    // A launch waits for the update and then opens the new guget.
    const launch = opened("guget.manageProject", vscode.Uri.file(inWorkspace("package.json")));
    await fs.writeFile(gate, "");
    const terminal = await launch;
    assert.deepEqual(terminal.creationOptions.shellArgs, ["-p", workspace, "--select", inWorkspace("package.json")]);
    await close(terminal);
    assert.deepEqual(shown.map(item => item.message), ["Updated guget 1.12.0 to 2.0.0."]);
    assert.deepEqual(await calls("self-update"), ["self-update"]);
    return ["automatic update"];
  },
};

exports.run = async function () {
  const suite = process.env.GUGET_HOST_SUITE;
  assert.ok(suites[suite], "the runner names a suite");
  const report = result => fs.writeFile(process.env.GUGET_HOST_RESULT_PATH, JSON.stringify({ vscodeVersion: vscode.version, ...result }));
  let checked;
  try {
    checked = await suites[suite]();
  } catch (error) {
    // VS Code's own output does not reach the runner.
    await report({ error: String(error?.stack ?? error) });
    throw error;
  }
  await report({ checked });
};
