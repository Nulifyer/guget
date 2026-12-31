const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const vm = require("node:vm");
const { after, test } = require("node:test");

const bundlePath = path.resolve(__dirname, "../dist/extension.js");
const bundle = fs.readFileSync(bundlePath, "utf8");
const binary = process.execPath;
const project = { fsPath: path.join(path.sep, "work", "App.csproj") };

// The tests that need this variable set it.
delete process.env.GUGET_NO_UPDATE_CHECK;

// The extension's global storage is real files: windows agree through them.
const storageRoot = fs.mkdtempSync(path.join(os.tmpdir(), "guget-storage-"));
after(() => fs.rmSync(storageRoot, { recursive: true, force: true }));
// The storage operations started and still running, in every window.
const storageWork = { started: 0, running: 0 };
async function real(operation, ...args) {
  storageWork.started++;
  storageWork.running++;
  try {
    return await fs.promises[operation](...args);
  } finally {
    storageWork.running--;
  }
}
// Waits until no storage operation runs and none follows from the last one.
async function storageSettled() {
  for (let seen = -1; seen !== storageWork.started || storageWork.running > 0;) {
    seen = storageWork.started;
    while (storageWork.running > 0) await new Promise(resolve => setTimeout(resolve, 5));
    for (let i = 0; i < 20; i++) await new Promise(resolve => setImmediate(resolve));
  }
}
const newStorage = () => path.join(fs.mkdtempSync(path.join(storageRoot, "s-")), "nulifyer.guget");

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}

// Mock public VS Code and filesystem APIs around the real built extension.
// This checks command/lifecycle logic, not native terminal or editor rendering.
function session({ configured = binary, folders = [{ uri: { fsPath: path.dirname(project.fsPath) } }], settings = {}, globalState = new Map(), version = "0.1.0", storage = newStorage(), ppid = process.ppid } = {}) {
  const commands = new Map();
  const terminals = [];
  const closedTabs = [];
  const contexts = [];
  const contextValues = {};
  const warnings = [];
  const errors = [];
  const scanWarnings = [];
  const listeners = { create: [], delete: [], folders: [], close: [], config: [], focus: [] };
  const infos = [];
  const configUpdates = [];
  const output = [];
  // guget CLI calls other than detect: { command, args, env }.
  const execCalls = [];
  const spawnCalls = [];
  // Answers a notification: (kind, message, items) => item or undefined.
  let answer = () => undefined;
  // The result of a guget CLI call other than detect; an error by default,
  // so no test reaches the network.
  let cli = () => ({ error: new Error("unsupported in tests") });
  // The result of a spawned process: { code, stdout, stderr }, and a side effect.
  let spawnResult = () => ({ code: 0, stdout: "" });
  let openDialog = async () => undefined;
  const subscriptions = [];
  const progress = [];
  const cancels = [];
  const state = { outputShown: 0 };
  const files = new Map([[binary, { file: true, executable: true }]]);
  let scan = async () => [project];
  let scanCalls = 0;
  const findArgs = [];
  let pathCalls = 0;
  let pathOutput = "";
  // guget detect output; an error by default, as from a guget release that
  // predates the command, so scans fall back to findFiles.
  let detect = { error: new Error("unknown command \"detect\"") };
  let detectCalls = 0;
  const detectEnvs = [];
  let configuration = configured;
  class TabInputTerminal {}
  function on(event) {
    return callback => {
      const listener = { callback, active: true, dispose() { this.active = false; } };
      listeners[event].push(listener);
      return listener;
    };
  }
  function emit(event, value) {
    return Promise.all(listeners[event].filter(l => l.active).map(l => l.callback(value)));
  }
  const status = {
    visible: false,
    show() { this.visible = true; },
    hide() { this.visible = false; },
    dispose() { this.disposed = true; },
  };
  const vscode = {
    TabInputTerminal,
    StatusBarAlignment: { Left: 1 },
    TerminalLocation: { Editor: 1 },
    ProgressLocation: { Window: 10, Notification: 15 },
    ConfigurationTarget: { Global: 1 },
    Uri: { file: fsPath => ({ fsPath }), parse: value => ({ value }) },
    workspace: {
      workspaceFolders: folders,
      textDocuments: [],
      findFiles: (...args) => { scanCalls++; findArgs.push(args); return scan(...args); },
      getConfiguration: () => ({
        get: (key, fallback) => key === "binaryPath" ? configuration : key in settings ? settings[key].value : fallback,
        inspect: key => key in settings ? { key, [settings[key].scope]: settings[key].value } : { key },
        async update(key, value, target) {
          configUpdates.push({ key, value, target });
          if (key === "binaryPath") configuration = value;
          else settings[key] = { scope: "globalValue", value };
        },
      }),
      onDidChangeConfiguration: on("config"),
      createFileSystemWatcher: () => ({ onDidCreate: on("create"), onDidDelete: on("delete"), dispose() {} }),
      onDidChangeWorkspaceFolders: on("folders"),
    },
    commands: {
      registerCommand(name, callback) { commands.set(name, callback); return { dispose() {} }; },
      async executeCommand(...args) {
        if (args[0] !== "setContext") return;
        contextValues[args[1]] = args[2];
        if (args[1] === "guget:hasDotnetProjects") contexts.push(args[2]);
      },
    },
    window: {
      createStatusBarItem: () => status,
      createTerminal(options) {
        const terminal = { name: options.name, options, creationOptions: options, shown: 0, show() { this.shown++; } };
        terminals.push(terminal);
        vscode.window.terminals.push(terminal);
        return terminal;
      },
      onDidCloseTerminal: on("close"),
      onDidChangeWindowState: on("focus"),
      tabGroups: { all: [{ tabs: [] }], close: tab => { closedTabs.push(tab); } },
      showErrorMessage: async (message, ...items) => { errors.push(message); return answer("error", message, items); },
      showWarningMessage: async (message, ...items) => { warnings.push(message); return answer("warning", message, items); },
      showInformationMessage: async (message, ...items) => { infos.push(message); return answer("info", message, items); },
      showWorkspaceFolderPick: async () => undefined,
      showOpenDialog: options => openDialog(options),
      terminals: [],
      createOutputChannel: () => ({
        append: text => output.push(text), appendLine: text => output.push(text + "\n"), show() { state.outputShown++; }, dispose() {},
      }),
      withProgress: (options, task) => {
        progress.push(options);
        return task({ report() {} }, { onCancellationRequested: callback => { cancels.push(callback); } });
      },
    },
    env: { openExternal() {} },
  };
  const stored = filePath => filePath.startsWith(storageRoot);
  const fakeFs = {
    constants: fs.constants,
    mkdir: (...args) => real("mkdir", ...args),
    writeFile: (...args) => real("writeFile", ...args),
    unlink: (...args) => real("unlink", ...args),
    async stat(filePath) {
      if (stored(filePath)) return real("stat", filePath);
      const item = files.get(filePath);
      if (!item) throw new Error("ENOENT");
      return { isFile: () => item.file };
    },
    async access(filePath) {
      if (!files.get(filePath)?.executable) throw new Error("EACCES");
    },
    async readdir(dir) {
      if (stored(dir)) return real("readdir", dir);
      return [...files.keys()].filter(file => path.dirname(file) === dir).map(file => path.basename(file));
    },
    async readFile(filePath) {
      if (stored(filePath)) return real("readFile", filePath, "utf8");
      const item = files.get(filePath);
      if (item?.content === undefined) throw new Error("ENOENT");
      return item.content;
    },
  };
  const module = { exports: {} };
  function localRequire(name) {
    if (name === "vscode") return vscode;
    if (name === "fs/promises") return fakeFs;
    if (name === "child_process") return {
      execFile(command, args, options, callback) {
        if (typeof options === "function") callback = options;
        if (command === "which" || command === "where") {
          pathCalls++;
          callback(null, pathOutput);
          return;
        }
        if (args[0] === "detect") {
          detectCalls++;
          detectEnvs.push(options?.env);
          const result = typeof detect === "function" ? detect(args) : detect;
          callback(result.error ?? null, result.stdout ?? "");
          return;
        }
        execCalls.push({ command, args, env: options?.env });
        const result = cli(args, command);
        callback(result.error ?? null, result.stdout ?? "");
      },
      spawn(command, args, options) {
        spawnCalls.push({ command, args, env: options?.env, detached: options?.detached });
        const handlers = {};
        const stream = name => ({ on(event, callback) { if (event === "data") handlers[name] = callback; } });
        const child = {
          stdout: stream("stdout"), stderr: stream("stderr"), kill() {},
          on(event, callback) { handlers[event] = callback; },
        };
        setImmediate(async () => {
          const result = await spawnResult(command, args);
          if (result.stdout) handlers.stdout?.(Buffer.from(result.stdout));
          if (result.stderr) handlers.stderr?.(Buffer.from(result.stderr));
          handlers.close?.(result.code);
        });
        return child;
      },
    };
    return require(name);
  }
  vm.runInThisContext("(function(require,module,exports,console,process){" + bundle + "\n})", { filename: bundlePath })(
    localRequire, module, module.exports, { warn: (...args) => scanWarnings.push(args) },
    // Node does not allow replacing process.ppid itself.
    new Proxy(process, { get: (target, key) => key === "ppid" ? ppid : Reflect.get(target, key) }),
  );
  const memento = {
    get: (key, fallback) => globalState.has(key) ? globalState.get(key) : fallback,
    update: async (key, value) => { globalState.set(key, value); },
  };
  return {
    vscode, commands, terminals, closedTabs, contexts, contextValues, warnings, errors, status, files, scanWarnings, findArgs,
    infos, configUpdates, output, execCalls, spawnCalls, detectEnvs, globalState,
    setAnswer: fn => { answer = fn; },
    setCli: fn => { cli = fn; },
    setSpawn: fn => { spawnResult = fn; },
    setOpenDialog: fn => { openDialog = fn; },
    configChanged: keys => emit("config", { affectsConfiguration: key => keys.includes(key) }),
    // Lets background work started by activation, such as the release check, finish.
    // Storage is real files, however slow the disk is. The fixed wait is for
    // the watcher on them, which has no end to wait for.
    idle: async () => {
      await storageSettled();
      await new Promise(resolve => setTimeout(resolve, 120));
      await storageSettled();
    },
    get scanCalls() { return scanCalls; },
    get detectCalls() { return detectCalls; },
    setDetect: value => { detect = value; },
    get detect() { return detect; },
    get pathCalls() { return pathCalls; },
    activate: () => module.exports.activate({
      extensionPath: path.dirname(bundlePath), subscriptions, globalState: memento,
      globalStorageUri: { fsPath: storage }, extension: { packageJSON: { version } },
    }),
    storage, progress, cancels,
    get outputShown() { return state.outputShown; },
    focus: () => emit("focus", { focused: true }),
    dispose: () => subscriptions.forEach(item => item.dispose()),
    setScan: callback => { scan = callback; },
    setConfigured: value => { configuration = value; },
    setPath: value => { pathOutput = value; },
    create: uri => emit("create", uri), delete: uri => emit("delete", uri), foldersChanged: () => emit("folders"),
    close: terminal => {
      vscode.window.terminals = vscode.window.terminals.filter(item => item !== terminal);
      return emit("close", terminal);
    },
  };
}

// A findFiles stand-in that answers the .NET search with scan and finds no
// other manifest.
const dotnetOnly = scan => glob => glob.includes("csproj") ? scan() : Promise.resolve([]);
// One whose workspace holds only the given manifest.
const onlyManifest = name => async glob => glob.includes(name) ? [{ fsPath: path.join(path.sep, "work", name) }] : [];

for (const firstClosed of [0, 1]) {
  for (const removeClosedTabFirst of [true, false]) {
    test(`closing session ${firstClosed + 1} preserves the other session (tab removed first: ${removeClosedTabFirst})`, async () => {
      const s = session();
      await s.activate();
      await s.commands.get("guget.manage")();
      await s.commands.get("guget.manageProject")({ fsPath: path.join(path.sep, "other", "Other.csproj") });
      const tabs = s.terminals.map(({ name }) => ({ input: new s.vscode.TabInputTerminal(), label: name }));
      s.vscode.window.tabGroups.all[0].tabs = removeClosedTabFirst ? [tabs[1 - firstClosed]] : tabs;
      await s.close(s.terminals[firstClosed]);
      assert.equal(s.closedTabs.length, 0);
      await s.close(s.terminals[1 - firstClosed]);
      assert.equal(s.closedTabs.length, 0);
    });
  }
}

test("stale delete scan cannot hide a newly created project, and event bursts coalesce", async () => {
  const s = session();
  await s.activate();
  const pending = deferred();
  let calls = 0;
  s.setScan(dotnetOnly(() => ++calls === 1 ? pending.promise : Promise.resolve([project])));
  const deletion = s.delete();
  const creation = s.create();
  const folderChange = s.foldersChanged();
  pending.resolve([]);
  await Promise.all([deletion, creation, folderChange]);
  assert.equal(calls, 2);
  assert.equal(s.contexts.at(-1), true);
  assert.equal(s.contexts.includes(false), false);
  assert.equal(s.status.visible, true);
});

test("workspace-folder removal triggers discovery and hides project controls", async () => {
  const s = session();
  await s.activate();
  s.vscode.workspace.workspaceFolders = [];
  s.setScan(async () => []);
  await s.foldersChanged();
  assert.equal(s.contexts.at(-1), false);
  assert.equal(s.status.visible, false);
});

test("events during activation invalidate its initial scan", async () => {
  const s = session();
  const initial = deferred();
  let calls = 0;
  s.setScan(dotnetOnly(() => ++calls === 1 ? initial.promise : Promise.resolve([project])));
  const activation = s.activate();
  const creation = s.create();
  initial.resolve([]);
  await Promise.all([activation, creation]);
  assert.equal(calls, 2);
  assert.equal(s.contexts.at(-1), true);
  assert.equal(s.contexts.includes(false), false);
});

test("failed scans retain the last context and later events recover", async () => {
  const s = session();
  await s.activate();
  s.setScan(async () => { throw new Error("workspace temporarily unavailable"); });
  await s.delete();
  assert.equal(s.contexts.at(-1), true);
  assert.equal(s.scanWarnings.length, 1);
  s.setScan(async () => []);
  await s.delete();
  assert.equal(s.contexts.at(-1), false);
});

test("disposing during discovery prevents a late context or status update", async () => {
  const s = session();
  await s.activate();
  const pending = deferred();
  s.setScan(() => pending.promise);
  const deletion = s.delete();
  s.dispose();
  pending.resolve([]);
  await deletion;
  assert.deepEqual(s.contexts, [true]);
});

for (const [name, configured, entry] of [
  ["directory", path.dirname(binary), { file: false, executable: true }],
  ["missing file", path.join(path.sep, "missing", "guget"), undefined],
  ["non-executable file", path.join(path.sep, "not-executable", "guget"), { file: true, executable: false }],
  ["relative file", "relative-guget", { file: true, executable: true }],
]) {
  test(`invalid explicit binaryPath (${name}) prevents launch and fallback`, async () => {
    const s = session({ configured });
    if (entry) s.files.set(configured, entry);
    s.setPath(binary);
    await s.activate();
    await s.commands.get("guget.manage")();
    assert.equal(s.terminals.length, 0);
    assert.equal(s.pathCalls, 0);
    assert.equal(s.warnings.length, 1);
    assert.equal(s.errors.length, 0);
    assert.equal(s.infos.length, 0);
  });
}

test("an explicit executable file wins without a PATH lookup", async () => {
  const s = session();
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals[0].options.shellPath, binary);
  assert.equal(s.pathCalls, 0);
});

test("an empty binaryPath allows a validated PATH executable", async () => {
  const s = session({ configured: "" });
  s.setPath(binary + "\n");
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals[0].options.shellPath, binary);
  // One lookup finds guget for workspace detection at activation, one for launch.
  assert.equal(s.pathCalls, 2);
});

test("standard installation locations keep precedence over PATH", async () => {
  const s = session({ configured: "" });
  const standard = process.platform === "win32"
    ? path.join(process.env.LOCALAPPDATA || "", "Programs", "guget", "guget.exe")
    : "/usr/local/bin/guget";
  if (process.platform === "win32" && !process.env.LOCALAPPDATA) return;
  s.files.set(standard, { file: true, executable: true });
  s.setPath(binary);
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals[0].options.shellPath, standard);
  assert.equal(s.pathCalls, 0);
});

test("PATH results must also be executable files", async () => {
  const s = session({ configured: "" });
  const directory = path.dirname(binary);
  s.files.set(directory, { file: false, executable: true });
  s.setPath(directory);
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 0);
});

test("cancelling the multi-root picker launches no process", async () => {
  const s = session({ folders: [{ uri: { fsPath: "/A" } }, { uri: { fsPath: "/B" } }] });
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 0);
});

test("spaced shell-special project paths remain one process argument", async () => {
  const s = session();
  await s.activate();
  const directory = path.join(path.sep, "work", "Project one;$HOME`whoami`");
  await s.commands.get("guget.manageProject")({ fsPath: path.join(directory, "App.csproj") });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", directory]);
});

test("only explicitly set VS Code settings become guget flags", async () => {
  const s = session({ settings: {
    verbosity: { scope: "workspaceFolderValue", value: "debug" },
    theme: { scope: "globalValue", value: "nord" },
    sortDirection: { scope: "workspaceValue", value: "desc" },
    additionalArgs: { scope: "globalValue", value: ["--no-mouse"] },
  } });
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.terminals[0].options.shellArgs, [
    "-p", path.dirname(project.fsPath), "-v", "debug", "-t", "nord", "-o", "status:desc", "--no-mouse",
  ]);
});

test("the requested sort is passed as current so older guget binaries accept it", async () => {
  const s = session({ settings: {
    sortField: { scope: "globalValue", value: "requested" },
  } });
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.terminals[0].options.shellArgs, [
    "-p", path.dirname(project.fsPath), "-o", "current:asc",
  ]);
});

function detectOutput(ecosystems) {
  return { stdout: JSON.stringify({ schemaVersion: 1, command: "detect", status: "ok", ecosystems }) };
}

test("guget detect drives the context keys and status bar", async () => {
  const s = session();
  s.setDetect(detectOutput([
    { ecosystem: "nuget", projects: 2, tools: ["dotnet"], features: ["tui", "list"] },
    { ecosystem: "npm", projects: 1, tools: ["bun"], features: ["list"] },
  ]));
  await s.activate();
  assert.equal(s.detectCalls, 1);
  assert.equal(s.scanCalls, 0, "detect answered, so findFiles is not used");
  assert.deepEqual(s.contextValues["guget:ecosystems"], ["nuget", "npm"]);
  assert.deepEqual(s.contextValues["guget:tuiEcosystems"], ["nuget"]);
  assert.equal(s.contextValues["guget:hasTui"], true);
  assert.equal(s.contextValues["guget:hasDotnetProjects"], true);
  assert.equal(s.status.visible, true);
  assert.equal(s.status.tooltip, "Manage packages: NuGet");
});

test("an ecosystem guget cannot open in the TUI does not show the status bar", async () => {
  const s = session();
  s.setDetect(detectOutput([{ ecosystem: "npm", projects: 3, tools: ["pnpm"], features: ["list"] }]));
  await s.activate();
  assert.deepEqual(s.contextValues["guget:ecosystems"], ["npm"]);
  assert.deepEqual(s.contextValues["guget:tuiEcosystems"], []);
  assert.equal(s.contextValues["guget:hasTui"], false);
  assert.equal(s.contextValues["guget:hasDotnetProjects"], false);
  assert.equal(s.status.visible, false);
});

test("a guget release that adds TUI support lights up the ecosystem", async () => {
  const s = session();
  s.setDetect(detectOutput([{ ecosystem: "npm", projects: 1, tools: ["npm"], features: ["tui", "list"] }]));
  await s.activate();
  assert.deepEqual(s.contextValues["guget:tuiEcosystems"], ["npm"]);
  assert.equal(s.status.visible, true);
  assert.equal(s.status.tooltip, "Manage packages: npm");
});

test("manifest changes under installed or built package directories do not rescan", async () => {
  const s = session();
  s.setDetect(detectOutput([{ ecosystem: "npm", projects: 1, tools: ["npm"], features: ["list"] }]));
  await s.activate();
  for (const [dir, file] of [
    ["node_modules", "package.json"], ["vendor", "go.mod"], ["target", "Cargo.toml"], [".venv", "pyproject.toml"], ["build", "pom.xml"],
  ]) {
    await s.create({ fsPath: path.join(path.sep, "work", dir, "pkg", file) });
  }
  assert.equal(s.detectCalls, 1);
  await s.create({ fsPath: path.join(path.sep, "work", "web", "package.json") });
  assert.equal(s.detectCalls, 2);
});

test("the fallback project search excludes installed and built package directories", async () => {
  const s = session();
  await s.activate();
  assert.ok(s.findArgs.length > 0);
  assert.ok(s.findArgs.every(args => args[1] === "**/{node_modules,vendor,target,.venv,build}/**"));
});

// Detect output from a guget that reports manifests and accepts --select.
function manifestDetectOutput(ecosystems, projects = []) {
  return { stdout: JSON.stringify({
    schemaVersion: 1, command: "detect", status: "ok", ecosystems, projects,
    manifestNames: ["Cargo.toml", "go.mod", "package.json", "pyproject.toml"],
    manifestPatterns: ["*.csproj", "requirements*.txt"],
  }) };
}

test("menus show for every known manifest until detect narrows them", async () => {
  const s = session();
  s.setDetect(manifestDetectOutput([
    { ecosystem: "npm", projects: 1, tools: ["npm"], features: ["tui", "list"], manifests: ["package.json", "pnpm-workspace.yaml"] },
    { ecosystem: "pypi", projects: 1, tools: ["pip"], features: ["tui", "list"], manifests: ["pyproject.toml", "requirements*.txt"] },
    { ecosystem: "cargo", projects: 1, tools: ["cargo"], features: ["list"], manifests: ["Cargo.toml"] },
  ], [
    { ecosystem: "npm", project: "web", projectPath: "web/package.json" },
    { ecosystem: "pypi", project: "api", projectPath: "api/requirements-dev.txt" },
    { ecosystem: "npm", project: "x", projectPath: "web/node_modules/x/package.json" },
  ]));
  let before;
  const answer = s.detect;
  s.setDetect(args => { before ??= { ...s.contextValues }; return answer; });
  await s.activate();
  // The static fallback is in place before detect answers.
  assert.ok(before["guget:manifestNames"].includes("Cargo.toml"));
  assert.ok(before["guget:manifestNames"].includes("go.mod"));
  assert.deepEqual(before["guget:manifestExtensions"], [".csproj", ".fsproj", ".vbproj"]);
  // Detect's manifests of the TUI ecosystems, plus the projects found by
  // name, which covers globs such as requirements*.txt.
  assert.deepEqual(s.contextValues["guget:manifestNames"],
    ["package.json", "pnpm-workspace.yaml", "pyproject.toml", "requirements-dev.txt"]);
  assert.deepEqual(s.contextValues["guget:manifestExtensions"], [".csproj", ".fsproj", ".vbproj"]);
});

test("without detect, menus show for .NET projects only", async () => {
  const s = session();
  await s.activate();
  assert.deepEqual(s.contextValues["guget:manifestNames"], []);
  assert.deepEqual(s.contextValues["guget:manifestExtensions"], [".csproj", ".fsproj", ".vbproj"]);
});

test("a guget release without manifest lists keeps the static manifests of its TUI ecosystems", async () => {
  const s = session();
  s.setDetect(detectOutput([{ ecosystem: "go", projects: 1, tools: ["go"], features: ["tui"] }]));
  await s.activate();
  assert.deepEqual(s.contextValues["guget:manifestNames"], ["go.mod", "go.work"]);
});

const work = path.join(path.sep, "work");
const inWork = file => path.join(work, ...file.split("/"));
// A session in the folder /work holding layout, { path: content }, with a
// guget whose detect lists projects when opened at the given folder.
function workspaceSession(layout, projects, options = {}) {
  const s = session({ folders: [{ uri: { fsPath: work } }], ...options });
  for (const [file, content] of Object.entries(layout)) {
    s.files.set(inWork(file), { file: true, content });
  }
  const list = typeof projects === "function" ? projects : () => projects;
  s.setDetect(args => manifestDetectOutput(
    [{ ecosystem: "npm", projects: 1, tools: ["npm"], features: ["tui"], manifests: ["package.json"] }],
    list(args[2]).map(projectPath => ({ projectPath })),
  ));
  return s;
}

for (const [name, layout, manifest, root] of [
  ["an npm workspace member", {
    "web/package.json": JSON.stringify({ name: "root", workspaces: ["packages/*"] }),
    "web/packages/core/package.json": JSON.stringify({ name: "core" }),
  }, "web/packages/core/package.json", "web"],
  ["a pnpm workspace member", {
    "web/pnpm-workspace.yaml": "packages:\n  - apps/*\n",
    "web/apps/site/package.json": "{}",
  }, "web/apps/site/package.json", "web"],
  ["a Cargo member", {
    "rust/Cargo.toml": "[workspace]\nmembers = [\"crates/*\"]\n",
    "rust/crates/cli/Cargo.toml": "[package]\nname = \"cli\"\n",
  }, "rust/crates/cli/Cargo.toml", "rust"],
  ["a Cargo member of a loosely written workspace", {
    "rust/Cargo.toml": "[ workspace ]\nmembers = [\"cli\"]\n",
    "rust/cli/Cargo.toml": "[package]\nname = \"cli\"\n",
  }, "rust/cli/Cargo.toml", "rust"],
  ["a uv member", {
    "py/pyproject.toml": "[project]\nname = \"root\"\n[tool.uv.workspace]\nmembers = [\"libs/*\"]\n",
    "py/libs/a/pyproject.toml": "[project]\nname = \"a\"\n",
  }, "py/libs/a/pyproject.toml", "py"],
  ["a Go module under go.work", { "go/go.work": "go 1.22\n", "go/svc/go.mod": "module svc\n" }, "go/svc/go.mod", "go"],
  ["a Gradle subproject", { "jvm/settings.gradle.kts": "", "jvm/app/build.gradle.kts": "" }, "jvm/app/build.gradle.kts", "jvm"],
  ["a Maven module", {
    "mvn/pom.xml": "<project><modules><module>core</module></modules></project>",
    "mvn/core/pom.xml": "<project/>",
  }, "mvn/core/pom.xml", "mvn"],
  ["a nested Maven module", {
    "mvn/pom.xml": "<project><modules><module>a</module></modules></project>",
    "mvn/a/pom.xml": "<project><modules><module>b</module></modules></project>",
    "mvn/a/b/pom.xml": "<project/>",
  }, "mvn/a/b/pom.xml", "mvn"],
  ["a project under a solution", { "dotnet/App.sln": "", "dotnet/src/Api/Api.csproj": "<Project/>" }, "dotnet/src/Api/Api.csproj", "dotnet"],
  ["an npm member below a solution", {
    "package.json": JSON.stringify({ workspaces: ["src/web"] }),
    "src/App.slnx": "",
    "src/web/package.json": JSON.stringify({ name: "web" }),
  }, "src/web/package.json", ""],
  ["a .NET project inside an npm workspace", {
    "App.sln": "",
    "web/package.json": JSON.stringify({ workspaces: ["*"] }),
    "web/Host/Host.csproj": "<Project/>",
  }, "web/Host/Host.csproj", ""],
  ["a project without a workspace root", {
    "web/package.json": JSON.stringify({ name: "plain" }),
    "web/Cargo.toml": "[package]\n",
  }, "web/package.json", ""],
]) {
  test(`${name} opens at its workspace root and is selected`, async () => {
    const s = workspaceSession(layout, Object.keys(layout));
    await s.activate();
    await s.commands.get("guget.manageProject")({ fsPath: inWork(manifest) });
    const dir = root ? path.join(work, root) : work;
    assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", dir, "--select", inWork(manifest)]);
    assert.equal(s.terminals[0].options.cwd, dir);
    assert.equal(s.detectCalls, 1, "the scan already listed the project");
  });
}

const nuke = { "App.slnx": "", "src/App/App.csproj": "<Project/>", "build/_build.csproj": "<Project/>" };

test("a project guget skips from its workspace root opens in its own folder", async () => {
  // As a git-ignored one does, or NUKE's build/_build.csproj before 2.0.
  const s = workspaceSession(nuke, ["src/App/App.csproj"]);
  await s.activate();
  await s.commands.get("guget.manageProject")({ fsPath: inWork("build/_build.csproj") });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", inWork("build"), "--select", inWork("build/_build.csproj")]);
});

test("a project guget lists in a build folder opens at its solution", async () => {
  const s = workspaceSession(nuke, ["src/App/App.csproj", "build/_build.csproj"]);
  await s.activate();
  await s.commands.get("guget.manageProject")({ fsPath: inWork("build/_build.csproj") });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", work, "--select", inWork("build/_build.csproj")]);
});

test("a workspace root inside a skipped folder is asked about its own projects", async () => {
  const s = workspaceSession({ "packages/App.sln": "", "packages/App/App.csproj": "<Project/>" },
    folder => folder === inWork("packages") ? ["App/App.csproj"] : []);
  await s.activate();
  await s.commands.get("guget.manageProject")({ fsPath: inWork("packages/App/App.csproj") });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", inWork("packages"), "--select", inWork("packages/App/App.csproj")]);
});

test("a workspace file opens at its folder though no project has that name", async () => {
  const s = workspaceSession({ "go/go.work": "go 1.22\n" }, ["go/svc/go.mod"]);
  await s.activate();
  await s.commands.get("guget.manageProject")({ fsPath: inWork("go/go.work") });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", inWork("go"), "--select", inWork("go/go.work")]);
});

test("a manifest outside every workspace folder opens at its nearest workspace root", async () => {
  const elsewhere = path.join(path.sep, "elsewhere", "repo");
  const s = workspaceSession({}, folder => folder === elsewhere ? ["mod/go.mod"] : []);
  s.files.set(path.join(elsewhere, "go.work"), { file: true, content: "go 1.22\n" });
  await s.activate();
  const file = path.join(elsewhere, "mod", "go.mod");
  await s.commands.get("guget.manageProject")({ fsPath: file });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", elsewhere, "--select", file]);
});

test("a project file opened without a folder opens guget and selects it", async () => {
  const s = workspaceSession({}, ["App.csproj"], { folders: undefined });
  s.vscode.workspace.workspaceFolders = undefined;
  await s.activate();
  const file = path.join(path.sep, "lone", "App.csproj");
  await s.commands.get("guget.manageProject")({ fsPath: file });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", path.dirname(file), "--select", file]);
  assert.ok(s.contextValues["guget:manifestExtensions"].includes(".csproj"), "the button stays after activation");
});

test("a guget without --select opens a member in its own folder", async () => {
  const s = session({ folders: [{ uri: { fsPath: work } }] });
  s.files.set(inWork("web/package.json"), { file: true, content: JSON.stringify({ workspaces: ["packages/*"] }) });
  s.setDetect(detectOutput([{ ecosystem: "npm", projects: 2, tools: ["npm"], features: ["tui"] }]));
  await s.activate();
  const file = inWork("web/packages/core/package.json");
  await s.commands.get("guget.manageProject")({ fsPath: file });
  assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", path.dirname(file)]);
});

test("a workspace below a folder named build or vendor still rescans", async () => {
  for (const parent of ["build", "vendor", "node_modules"]) {
    const folder = path.join(path.sep, "src", parent, "repo");
    const s = session({ folders: [{ uri: { fsPath: folder } }] });
    s.setDetect(manifestDetectOutput([]));
    await s.activate();
    await s.create({ fsPath: path.join(folder, "App.csproj") });
    assert.equal(s.detectCalls, 2, parent);
    await s.create({ fsPath: path.join(folder, "node_modules", "ms", "package.json") });
    assert.equal(s.detectCalls, 2, `${parent}: installed packages`);
  }
});

test("the karchy theme is left out for a guget that does not know it", async () => {
  for (const [version, args] of [["1.12.0", []], ["2.0.0-rc.14", ["-t", "karchy"]], ["2.0.0", ["-t", "karchy"]]]) {
    const s = session({ settings: { theme: { scope: "globalValue", value: "karchy" } } });
    s.setCli(() => ({ stdout: `guget ${version}\n` }));
    await s.activate();
    await s.commands.get("guget.manage")();
    assert.deepEqual(s.terminals[0].options.shellArgs, ["-p", path.dirname(project.fsPath), ...args], version);
  }
});

// ─── Sessions ───

const twoApps = { "App.slnx": "", "src/Api/Api.csproj": "<Project/>", "src/Web/Web.csproj": "<Project/>", "src/ui/package.json": "{}" };
const twoAppProjects = ["src/Api/Api.csproj", "src/Web/Web.csproj", "src/ui/package.json"];

test("opening guget again shows the folder's open session", async () => {
  const s = workspaceSession(twoApps, twoAppProjects);
  await s.activate();
  for (let i = 0; i < 3; i++) await s.commands.get("guget.manage")();
  assert.deepEqual(s.terminals.map(t => [t.name, t.shown]), [[`guget: ${path.basename(work)}`, 3]]);
  await s.close(s.terminals[0]);
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 2, "a closed session is not shown again");
});

test("a session that ended is not shown again", async () => {
  const s = workspaceSession(twoApps, twoAppProjects);
  await s.activate();
  await s.commands.get("guget.manage")();
  s.terminals[0].exitStatus = { code: 1 };
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 2);
});

test("each project has its own session, and the folder prefers the one on all projects", async () => {
  const s = workspaceSession(twoApps, twoAppProjects);
  await s.activate();
  const manage = file => s.commands.get("guget.manageProject")({ fsPath: inWork(file) });
  await s.commands.get("guget.manage")();
  await manage("src/Api/Api.csproj");
  await manage("src/ui/package.json");
  await manage("src/Api/Api.csproj");
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.terminals.map(t => [t.name, t.shown]), [[`guget: ${path.basename(work)}`, 2], ["guget: Api", 2], ["guget: ui", 1]]);
  await s.close(s.terminals[0]);
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 3, "without it, a project's session of the folder shows");
  assert.equal(s.terminals[2].shown, 2);
});

test("the only project and a workspace file share the folder's session", async () => {
  const only = workspaceSession({ "package.json": "{}" }, ["package.json"]);
  await only.activate();
  await only.commands.get("guget.manage")();
  await only.commands.get("guget.manageProject")({ fsPath: inWork("package.json") });
  assert.deepEqual(only.terminals.map(t => t.shown), [2]);

  const go = workspaceSession({ "go.work": "go 1.22\n" }, ["a/go.mod", "b/go.mod"]);
  await go.activate();
  await go.commands.get("guget.manageProject")({ fsPath: inWork("go.work") });
  await go.commands.get("guget.manage")();
  assert.deepEqual(go.terminals.map(t => [t.name, t.shown]), [[`guget: ${path.basename(work)}`, 2]]);
});

test("a project named as its folder does not take the folder's session", async () => {
  const base = path.basename(work);
  const project = `src/${base}/${base}.csproj`;
  const s = workspaceSession({ "App.slnx": "", [project]: "<Project/>", "src/Web/Web.csproj": "<Project/>" }, [project, "src/Web/Web.csproj"]);
  await s.activate();
  await s.commands.get("guget.manage")();
  await s.commands.get("guget.manageProject")({ fsPath: inWork(project) });
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.terminals.map(t => [t.name, t.shown]), [[`guget: ${base}`, 2], [`guget: ${base}`, 1]]);
});

// An open editor of the file, which saves unless told otherwise.
const editor = (file, { dirty = true, saves = true, scheme = "file" } = {}) => ({
  uri: { scheme, fsPath: file }, isDirty: dirty, saved: 0,
  async save() { this.saved++; return saves; },
});

test("unsaved manifests are offered for saving before guget opens", async () => {
  for (const [choice, saved, opened] of [["Save and Open", 1, 1], ["Open Without Saving", 0, 1], [undefined, 0, 0]]) {
    const s = workspaceSession(twoApps, twoAppProjects);
    await s.activate();
    const documents = [editor(inWork("src/ui/package.json")), editor(inWork("Directory.Packages.props"))];
    s.vscode.workspace.textDocuments = documents;
    let asked;
    s.setAnswer((_kind, message, items) => { asked = { message, items }; return choice; });
    await s.commands.get("guget.manage")();
    assert.equal(asked.message, "2 project files have unsaved changes.");
    assert.equal(asked.items[0].modal, true);
    assert.match(asked.items[0].detail, /Directory\.Packages\.props/);
    assert.deepEqual(documents.map(d => d.saved), [saved, saved], String(choice));
    assert.equal(s.terminals.length, opened, String(choice));
  }
});

test("an unsaved shared NuGet file above the folder is offered too", async () => {
  const s = workspaceSession(twoApps, twoAppProjects);
  await s.activate();
  const parent = path.dirname(work);
  const shared = editor(path.join(parent, "Directory.Packages.props"));
  const others = [editor(path.join(parent, "package.json")), editor(path.join(parent, "other", "Directory.Build.props"))];
  s.vscode.workspace.textDocuments = [shared, ...others];
  let asked;
  s.setAnswer((_kind, message) => { asked = message; return "Save and Open"; });
  await s.commands.get("guget.manage")();
  assert.match(asked, /Directory\.Packages\.props has unsaved changes\.$/);
  assert.deepEqual([shared, ...others].map(d => d.saved), [1, 0, 0]);
  assert.equal(s.terminals.length, 1);
});

test("a manifest that cannot be saved keeps guget closed", async () => {
  const s = workspaceSession(twoApps, twoAppProjects);
  await s.activate();
  s.vscode.workspace.textDocuments = [editor(inWork("package.json"), { saves: false })];
  s.setAnswer(kind => kind === "warning" ? "Save and Open" : undefined);
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 0);
  assert.deepEqual(s.errors, ["guget did not open: could not save package.json."]);
});

test("other unsaved files do not hold up guget", async () => {
  const s = workspaceSession(twoApps, twoAppProjects, { settings: { ecosystems: { scope: "globalValue", value: ["nuget"] } } });
  await s.activate();
  s.vscode.workspace.textDocuments = [
    editor(inWork("src/Program.cs")), editor(inWork("App.csproj"), { dirty: false }),
    editor(inWork("App.csproj"), { scheme: "git" }), editor(path.join(path.sep, "elsewhere", "App.csproj")),
    // guget.ecosystems leaves npm out.
    editor(inWork("package.json")),
  ];
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.warnings, []);
  assert.equal(s.terminals.length, 1);
});

// ─── Installing and updating guget ───

const installer = process.platform === "win32" ? "powershell.exe" : "bash";

test("a missing guget offers to install it, then continues the launch", async () => {
  const s = session({ configured: "" });
  await s.activate();
  await s.idle();
  const offered = [];
  s.setAnswer((kind, message, items) => { offered.push(items); return items.includes("Install guget") ? "Install guget" : undefined; });
  // The installer puts guget on PATH.
  s.setSpawn(command => { if (command === installer) s.setPath(binary); return { code: 0, stdout: "Installed\n" }; });
  s.setCli(args => args[0] === "--version" ? { stdout: "guget 9.9.9\n" } : { error: new Error("no") });
  const detectsBefore = s.detectCalls;
  await s.commands.get("guget.manage")();
  assert.deepEqual(offered[0], ["Install guget", "Set Path…", "Installation Guide"]);
  assert.equal(s.spawnCalls.length, 1);
  assert.equal(s.spawnCalls[0].command, installer);
  assert.match(s.spawnCalls[0].args.join(" "), process.platform === "win32" ? /install\.ps1 \| iex/ : /install\.sh/);
  assert.doesNotMatch(s.spawnCalls[0].args.join(" "), /sudo/);
  assert.match(s.output[0], /^\$ .*install\.(sh|ps1)/, "the command is shown before it runs");
  assert.ok(s.infos.includes("Installed guget 9.9.9."));
  assert.equal(s.terminals.length, 1);
  assert.equal(s.terminals[0].options.shellPath, binary);
  assert.ok(s.detectCalls > detectsBefore, "an install rescans the workspace");
});

test("declining the install prompt starts nothing", async () => {
  const s = session({ configured: "" });
  await s.activate();
  await s.commands.get("guget.manage")();
  assert.equal(s.errors.length, 1);
  assert.equal(s.spawnCalls.length, 0);
  assert.equal(s.terminals.length, 0);
});

test("a failed install reports the failure and launches nothing", async () => {
  const s = session({ configured: "" });
  await s.activate();
  s.setAnswer((_kind, _message, items) => items.includes("Install guget") ? "Install guget" : undefined);
  s.setSpawn(() => ({ code: 1, stderr: "Checksum mismatch\n" }));
  await s.commands.get("guget.manage")();
  assert.equal(s.spawnCalls.length, 1);
  assert.ok(s.errors.includes("guget installation failed."));
  assert.ok(s.output.includes("Checksum mismatch\n"));
  assert.equal(s.terminals.length, 0);
});

test("Set Path stores the chosen binary and continues the launch", async () => {
  const s = session({ configured: "" });
  await s.activate();
  s.setAnswer((_kind, _message, items) => items.includes("Set Path…") ? "Set Path…" : undefined);
  s.setOpenDialog(async () => [{ fsPath: binary }]);
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.configUpdates, [{ key: "binaryPath", value: binary, target: s.vscode.ConfigurationTarget.Global }]);
  assert.equal(s.terminals[0].options.shellPath, binary);
});

test("an invalid configured binaryPath does not offer an install", async () => {
  const s = session({ configured: path.join(path.sep, "missing", "guget") });
  await s.activate();
  const offered = [];
  s.setAnswer((_kind, _message, items) => { offered.push(...items); });
  await s.commands.get("guget.manage")();
  assert.equal(offered.includes("Install guget"), false);
  assert.equal(s.spawnCalls.length, 0);
});

test("Install/Update runs guget self-update and reports the version", async () => {
  const s = session({ settings: { ecosystems: { scope: "globalValue", value: ["nuget"] } } });
  await s.activate();
  s.setSpawn(() => ({ code: 0, stdout: "Updated guget to 9.9.9.\n" }));
  s.setCli(args => args[0] === "--version" ? { stdout: "guget 9.9.9\n" } : { error: new Error("no") });
  await s.commands.get("guget.installOrUpdate")();
  assert.equal(s.spawnCalls.length, 1);
  assert.equal(s.spawnCalls[0].command, binary);
  assert.deepEqual(s.spawnCalls[0].args, ["self-update"]);
  assert.equal(s.spawnCalls[0].env.GUGET_ECOSYSTEMS, "nuget");
  assert.ok(s.infos.includes("Updated guget to 9.9.9. Running guget 9.9.9."));
});

test("Install/Update reports a refused self-update", async () => {
  const s = session();
  await s.activate();
  s.setSpawn(() => ({ code: 4, stderr: "self-update requires a release build; install a release\n" }));
  await s.commands.get("guget.installOrUpdate")();
  assert.ok(s.errors.includes("guget could not update: self-update requires a release build; install a release"));
});

test("Install/Update installs guget when none is found", async () => {
  const s = session({ configured: "" });
  await s.activate();
  s.setSpawn(command => { if (command === installer) s.setPath(binary); return { code: 0 }; });
  await s.commands.get("guget.installOrUpdate")();
  assert.equal(s.spawnCalls.length, 1);
  assert.equal(s.spawnCalls[0].command, installer);
  assert.equal(s.terminals.length, 0, "installing does not open the TUI");
});

const DAY = 24 * 60 * 60 * 1000;

test("the daily release check offers a newer guget once a day", async () => {
  const globalState = new Map();
  const s = session({ globalState });
  s.setCli(args => args[0] === "self-update" ? { stdout: "guget 9.9.9 available; run guget self-update to install.\n" }
    : args[0] === "config" ? { stdout: "true\n" } : { error: new Error("no") });
  await s.activate();
  await s.idle();
  assert.deepEqual(s.execCalls.map(call => call.args), [["config", "get", "update-check"], ["self-update", "--check"]]);
  assert.ok(s.infos.includes("guget 9.9.9 is available."));
  assert.ok(globalState.get("guget.lastUpdateCheck") > Date.now() - DAY);

  const again = session({ globalState });
  await again.activate();
  await again.idle();
  assert.equal(again.execCalls.length, 0, "checked less than a day ago");
});

test("a current guget shows no release notice", async () => {
  const s = session();
  s.setCli(args => args[0] === "self-update" ? { stdout: "Guget is already current; no newer stable release is available.\n" } : { stdout: "true\n" });
  await s.activate();
  await s.idle();
  assert.equal(s.infos.length, 0);
});

test("the release check respects guget.checkForUpdates and guget's update-check setting", async () => {
  const off = session({ settings: { checkForUpdates: { scope: "globalValue", value: false } } });
  await off.activate();
  await off.idle();
  assert.equal(off.execCalls.length, 0);

  const gugetOff = session();
  gugetOff.setCli(args => args[0] === "config" ? { stdout: "false\n" } : { stdout: "guget 9.9.9 available\n" });
  await gugetOff.activate();
  await gugetOff.idle();
  assert.deepEqual(gugetOff.execCalls.map(call => call.args), [["config", "get", "update-check"]]);
  assert.equal(gugetOff.globalState.has("guget.lastUpdateCheck"), false);
});

test("Don't Check Again turns off the release check", async () => {
  const s = session();
  s.setCli(args => args[0] === "self-update" ? { stdout: "guget 9.9.9 available; run guget self-update to install.\n" } : { stdout: "true\n" });
  s.setAnswer((_kind, _message, items) => items.includes("Don't Check Again") ? "Don't Check Again" : undefined);
  await s.activate();
  await s.idle();
  assert.deepEqual(s.configUpdates, [{ key: "checkForUpdates", value: false, target: s.vscode.ConfigurationTarget.Global }]);
});

// ─── Offering to install guget ───

const OFFER = ["Install guget", "Not Now", "Don't Ask Again"];
function offerSession(name, options = {}) {
  const s = session({ configured: "", ...options });
  s.setScan(onlyManifest(name));
  const offers = [];
  let choice = options.choice;
  s.setAnswer((kind, _message, items) => {
    if (kind === "info" && items.includes("Not Now")) { offers.push(items); return choice; }
  });
  return Object.assign(s, { offers });
}

for (const name of ["package.json", "go.mod", "Cargo.toml", "pyproject.toml", "pom.xml", "libman.json", "csproj"]) {
  test(`without guget, a workspace with ${name} gets one install offer and the command`, async () => {
    const s = offerSession(name);
    await s.activate();
    await s.create();
    await s.idle();
    assert.deepEqual(s.offers, [OFFER]);
    assert.equal(s.contextValues["guget:hasManifests"], true, "Manage Packages is in the palette");
    assert.deepEqual(s.contextValues["guget:manifestNames"], [], "only .NET files have buttons");
    assert.deepEqual(s.contextValues["guget:manifestExtensions"], [".csproj", ".fsproj", ".vbproj"]);
    assert.equal(s.spawnCalls.length, 0, "nothing installs without the click");
  });
}

test("a workspace without manifests gets no install offer", async () => {
  const s = offerSession("no such manifest");
  await s.activate();
  await s.idle();
  assert.equal(s.offers.length, 0);
  assert.equal(s.contextValues["guget:hasManifests"], false);
});

test("accepting the install offer installs guget and shows everything without a reload", async () => {
  const s = offerSession("package.json", { choice: "Install guget" });
  s.setSpawn(command => { if (command === installer) s.setPath(binary); return { code: 0 }; });
  s.setDetect(manifestDetectOutput([{ ecosystem: "npm", projects: 1, tools: ["npm"], features: ["tui"], manifests: ["package.json"] }]));
  await s.activate();
  await s.idle();
  assert.equal(s.spawnCalls.length, 1);
  assert.equal(s.spawnCalls[0].command, installer);
  assert.deepEqual(s.contextValues["guget:manifestNames"], ["package.json"]);
  assert.equal(s.status.visible, true);
  assert.equal(s.terminals.length, 0);
});

test("the install offer keeps to the user's answer", async () => {
  // ids stands for the main processes of VS Code sessions.
  const ids = { one: 101, two: 102, three: 103 };
  const stores = new Map();
  const offersIn = async (globalState, id, options = {}) => {
    if (!stores.has(globalState)) stores.set(globalState, newStorage());
    const s = offerSession("package.json", { globalState, storage: stores.get(globalState), ppid: ids[id], ...options });
    await s.activate();
    await s.idle();
    return s.offers.length;
  };
  const ignored = new Map();
  assert.equal(await offersIn(ignored, "one"), 1);
  assert.equal(await offersIn(ignored, "one"), 0, "another window of the same session");
  assert.equal(await offersIn(ignored, "two"), 1);
  const together = new Map();
  const counts = await Promise.all([offersIn(together, "one"), offersIn(together, "one")]);
  assert.equal(counts[0] + counts[1], 1, "windows restored at the same time");

  const later = new Map();
  assert.equal(await offersIn(later, "one", { choice: "Not Now" }), 1);
  assert.equal(await offersIn(later, "two"), 0, "quiet for a week");
  later.set("guget.installOfferDeclined", Date.now() - 7 * DAY - 1000);
  assert.equal(await offersIn(later, "three"), 1);

  const never = new Map();
  assert.equal(await offersIn(never, "one", { choice: "Don't Ask Again" }), 1);
  assert.equal(await offersIn(never, "two"), 0);

  assert.equal(await offersIn(new Map(), "one", { configured: path.join(path.sep, "missing", "guget") }), 0, "guget.binaryPath is set");
  assert.equal(await offersIn(new Map(), "one", { settings: { ecosystems: { scope: "globalValue", value: ["go"] } } }), 0,
    "npm is turned off");
});

test("a guget 1.x in a workspace without .NET projects is updated before it opens", async () => {
  const s = session();
  s.setScan(onlyManifest("package.json"));
  s.setCli(args => args[0] === "--version" ? { stdout: "guget 1.12.0\n" } : { error: new Error("no") });
  await s.activate();
  assert.equal(s.contextValues["guget:hasManifests"], true);
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals.length, 0);
  s.setAnswer((_kind, _message, items) => items.includes("Update guget") ? "Update guget" : undefined);
  s.setSpawn(() => {
    s.setDetect(manifestDetectOutput([{ ecosystem: "npm", projects: 1, tools: ["npm"], features: ["tui"], manifests: ["package.json"] }]));
    return { code: 0, stdout: "Updated guget to 2.0.0.\n" };
  });
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.spawnCalls[0].args, ["self-update"]);
  assert.equal(s.terminals.length, 1);
});

test("cancelling an install stops it quietly", async () => {
  const s = session({ configured: "" });
  await s.activate();
  const errors = s.errors.length;
  s.setSpawn(async () => { s.cancels.at(-1)(); return { code: null }; });
  await s.commands.get("guget.installOrUpdate")();
  assert.equal(s.errors.length, errors);
  assert.equal(s.spawnCalls[0].detached, process.platform !== "win32", "the installer's children stop with it");
  await s.commands.get("guget.installOrUpdate")();
  assert.equal(s.spawnCalls.length, 2, "another install can start");
});

// ─── Updating guget with the extension ───

// A guget at version from on PATH, whose self-update moves it to version to.
function outdatedSession({ from = "1.12.0", to = "2.0.0", updateCheck = "true", selfUpdate, ...options } = {}) {
  const s = session({ configured: "", version: "2.0.0", ...options });
  s.setPath(binary);
  const guget = { version: from };
  s.setCli(args => {
    if (args[0] === "--version") return guget.version ? { stdout: `guget ${guget.version}\n` } : { error: new Error("cannot run") };
    if (args[0] === "config") return updateCheck ? { stdout: `${updateCheck}\n` } : { error: new Error("no config command") };
    return { stdout: "Guget is already current; no newer stable release is available.\n" };
  });
  s.setSpawn(selfUpdate ?? (() => {
    guget.version = to;
    s.setDetect(manifestDetectOutput([{ ecosystem: "npm", projects: 1, tools: ["npm"], features: ["tui"], manifests: ["package.json"] }]));
    return { code: 0, stdout: `Updated guget to ${to}.\n` };
  }));
  return Object.assign(s, { guget });
}

async function activated(s) {
  await s.activate();
  await s.idle();
  return s;
}

test("an extension newer than guget updates it once, quietly, and rescans", async () => {
  const shared = { storage: newStorage(), globalState: new Map() };
  const s = await activated(outdatedSession(shared));
  assert.deepEqual(s.spawnCalls.map(call => [call.command, call.args]), [[binary, ["self-update"]]]);
  assert.deepEqual(s.infos, ["Updated guget 1.12.0 to 2.0.0."]);
  assert.equal(s.outputShown, 0, "the channel stays closed");
  assert.ok(s.output.join("").includes("Updated guget to 2.0.0."));
  assert.deepEqual(s.progress.map(options => options.location), [s.vscode.ProgressLocation.Window]);
  assert.deepEqual(s.contextValues["guget:manifestNames"], ["package.json"]);
  assert.equal(s.execCalls.some(call => call.args.includes("--check")), false, "no daily check right after it");

  // A guget put back by hand stays, and the daily check works again.
  const again = await activated(outdatedSession(shared));
  assert.equal(again.spawnCalls.length, 0);
  assert.equal(again.execCalls.some(call => call.args.includes("--check")), true);
  // The next extension version updates it again.
  const next = await activated(outdatedSession({ ...shared, version: "2.0.1", to: "2.0.1" }));
  assert.equal(next.spawnCalls.length, 1);
});

for (const [from, version, updates] of [
  ["2.0.0-rc.14", "2.0.0", true], ["1.9.0", "1.12.0", true], ["2.0.0-rc.9", "2.0.0-rc.14", true], ["2.0.0-beta", "2.0.0-rc.1", true],
  ["2.0.0", "2.0.0", false], ["2.0.1", "2.0.0", false], ["2.1.0-rc.1", "2.0.0", false], ["2.0.0-rc.14", "2.0.0-rc.9", false],
  ["10.0.0", "9.0.0", false], ["0.0.9", "0.1.0", false], ["dev", "0.1.0", false],
]) {
  test(`guget ${from} with extension ${version} ${updates ? "updates" : "stays"}`, async () => {
    const s = await activated(outdatedSession({ from, version, to: version }));
    assert.equal(s.spawnCalls.length, updates ? 1 : 0);
    if (!updates) assert.deepEqual([s.infos, s.warnings, s.errors], [[], [], []]);
  });
}

test("every way to turn update checks off turns the automatic update off", async () => {
  const setting = await activated(outdatedSession({ settings: { checkForUpdates: { scope: "globalValue", value: false } } }));
  assert.equal(setting.spawnCalls.length, 0);
  const own = await activated(outdatedSession({ updateCheck: "false" }));
  assert.equal(own.spawnCalls.length, 0);
  process.env.GUGET_NO_UPDATE_CHECK = "1";
  try {
    // A guget before 1.12 has no config command to report the variable.
    const variable = await activated(outdatedSession({ from: "1.10.0", updateCheck: undefined }));
    assert.equal(variable.spawnCalls.length, 0);
  } finally {
    delete process.env.GUGET_NO_UPDATE_CHECK;
  }
  for (const s of [setting, own]) assert.deepEqual(s.warnings, []);
});

test("a failed automatic update gives one message for that extension version", async () => {
  for (const [options, reason] of [
    [{ selfUpdate: () => ({ code: 3, stderr: "check latest release: no such host\n" }) }, /no such host/],
    [{ selfUpdate: () => ({ code: 5, stderr: "Self-update failed: permission denied\n" }) }, /permission denied/],
    [{ selfUpdate: () => ({ code: 0, stdout: "Guget is already current.\n" }) }, /already current/],
    [{ from: "dev" }, /release version/],
    [{ from: null }, /release version/],
  ]) {
    const shared = { storage: newStorage(), globalState: new Map() };
    const s = await activated(outdatedSession({ ...shared, ...options }));
    if ("from" in options) assert.equal(s.spawnCalls.length, 0);
    assert.deepEqual([s.warnings.length, s.errors.length, s.infos.length, s.outputShown], [1, 0, 0, 0]);
    assert.match(s.warnings[0], /2\.0\.0/);
    assert.match(s.warnings[0], reason);
    const again = await activated(outdatedSession({ ...shared, ...options }));
    assert.deepEqual([again.warnings.length, again.spawnCalls.length], [0, 0]);
    assert.equal(again.execCalls.some(call => call.args.includes("--check")), true, "the daily check still runs");
  }
});

test("a binary chosen with guget.binaryPath is updated only on request", async () => {
  const shared = { storage: newStorage(), configured: binary };
  const s = await activated(outdatedSession(shared));
  assert.equal(s.spawnCalls.length, 0);
  assert.equal(s.infos.length, 1);
  assert.match(s.infos[0], /1\.12\.0.*2\.0\.0/);
  assert.equal((await activated(outdatedSession(shared))).infos.length, 0, "offered once per extension version");

  const accepted = outdatedSession({ configured: binary });
  accepted.setAnswer((_kind, _message, items) => items.includes("Update") ? "Update" : undefined);
  await activated(accepted);
  assert.deepEqual(accepted.spawnCalls[0].args, ["self-update"]);
  // A development build the user chose is the user's business.
  assert.deepEqual((await activated(outdatedSession({ configured: binary, from: "dev" }))).warnings, []);
});

test("windows starting together update guget once, and both rescan", async () => {
  const shared = { storage: newStorage() };
  const gate = deferred();
  const started = [];
  const windows = [0, 1].map(() => {
    const s = outdatedSession(shared);
    s.setSpawn(async () => {
      started.push(s);
      await gate.promise;
      for (const item of windows) item.guget.version = "2.0.0";
      return { code: 0, stdout: "Updated guget to 2.0.0.\n" };
    });
    return s;
  });
  await Promise.all(windows.map(activated));
  assert.equal(started.length, 1);
  const other = windows.find(s => s !== started[0]);
  const scans = other.detectCalls;
  gate.resolve();
  for (let i = 0; i < 50 && other.detectCalls === scans; i++) await other.idle();
  assert.equal(started.length, 1);
  assert.ok(other.detectCalls > scans, "the window that waited rescans");
  assert.deepEqual(other.infos, []);
});

test("an open guget session holds the automatic update until it closes", async () => {
  const s = outdatedSession();
  // The user renamed the tab.
  const open = { name: "packages", creationOptions: { name: "guget: work" } };
  s.vscode.window.terminals.push(open);
  await activated(s);
  assert.equal(s.spawnCalls.length, 0);
  assert.deepEqual(s.warnings, [], "it does not ask to close the session");
  await s.close(open);
  await s.idle();
  assert.equal(s.spawnCalls.length, 1);
});

test("a guget session in another window holds the automatic update", async () => {
  const shared = { storage: newStorage() };
  // That window runs a current guget, so it has no update of its own.
  const other = await activated(outdatedSession({ ...shared, from: "2.0.0" }));
  await other.commands.get("guget.manage")();
  const s = await activated(outdatedSession(shared));
  assert.equal(s.spawnCalls.length, 0);
  await s.focus();
  assert.equal(s.spawnCalls.length, 0);
  // Closing it there is enough; this window need not be focused.
  await other.close(other.terminals[0]);
  for (let i = 0; i < 20 && s.spawnCalls.length === 0; i++) await s.idle();
  assert.equal(s.spawnCalls.length, 1);
});

test("a session marker of a window that is gone holds nothing", async () => {
  const storage = newStorage();
  fs.mkdirSync(storage, { recursive: true });
  fs.writeFileSync(path.join(storage, "session-999999999-old"), "");
  const s = await activated(outdatedSession({ storage }));
  for (let i = 0; i < 20 && s.spawnCalls.length === 0; i++) await s.idle();
  assert.equal(s.spawnCalls.length, 1);
  assert.equal(fs.existsSync(path.join(storage, "session-999999999-old")), false);
});

test("guget opens after an automatic update that is running, or at once on Cancel", async () => {
  for (const cancel of [false, true]) {
    const s = outdatedSession();
    const gate = deferred();
    s.setSpawn(async () => { await gate.promise; s.guget.version = "2.0.0"; return { code: 0 }; });
    await activated(s);
    const launch = s.commands.get("guget.manage")();
    await s.idle();
    assert.equal(s.terminals.length, 0);
    if (cancel) s.cancels.at(-1)(); else gate.resolve();
    await launch;
    assert.equal(s.terminals.length, 1);
    gate.resolve();
    await s.idle();
  }
});

// ─── guget.ecosystems ───

test("guget.ecosystems reaches detect and the TUI as GUGET_ECOSYSTEMS", async () => {
  const s = session({ settings: { ecosystems: { scope: "workspaceValue", value: ["nuget", "npm", "npm", " "] } } });
  s.setDetect(detectOutput([{ ecosystem: "nuget", projects: 1, tools: ["dotnet"], features: ["tui"] }]));
  await s.activate();
  assert.equal(s.detectEnvs[0].GUGET_ECOSYSTEMS, "nuget,npm");
  // Windows spells it Path in a copied environment.
  const pathKey = Object.keys(s.detectEnvs[0]).find(key => key.toUpperCase() === "PATH");
  assert.equal(s.detectEnvs[0][pathKey], process.env.PATH, "the rest of the environment is inherited");
  await s.commands.get("guget.manage")();
  assert.deepEqual(s.terminals[0].options.env, { GUGET_ECOSYSTEMS: "nuget,npm" });
});

test("an empty guget.ecosystems leaves guget's own setting in charge", async () => {
  const s = session();
  s.setDetect(detectOutput([{ ecosystem: "nuget", projects: 1, tools: ["dotnet"], features: ["tui"] }]));
  await s.activate();
  assert.equal(s.detectEnvs[0], undefined);
  await s.commands.get("guget.manage")();
  assert.equal(s.terminals[0].options.env, undefined);
});

test("changing guget.ecosystems reruns detection", async () => {
  const s = session();
  s.setDetect(detectOutput([{ ecosystem: "nuget", projects: 1, tools: ["dotnet"], features: ["tui"] }]));
  await s.activate();
  assert.equal(s.detectCalls, 1);
  await s.configChanged(["guget.theme"]);
  assert.equal(s.detectCalls, 1);
  s.vscode.workspace.getConfiguration().update("ecosystems", ["npm"]);
  s.setDetect(manifestDetectOutput([]));
  await s.configChanged(["guget.ecosystems"]);
  await s.idle();
  assert.equal(s.detectCalls, 2);
  assert.equal(s.detectEnvs[1].GUGET_ECOSYSTEMS, "npm");
  assert.equal(s.contextValues["guget:hasTui"], false);
  assert.equal(s.status.visible, false);
});

test("a workspace whose ecosystems are all turned off shows nothing", async () => {
  // A guget with only npm on reports no NuGet projects and no NuGet manifests.
  const s = session({ settings: { ecosystems: { scope: "globalValue", value: ["npm"] } } });
  s.setDetect({ stdout: JSON.stringify({
    schemaVersion: 1, command: "detect", status: "ok", ecosystems: [], projects: [],
    manifestNames: ["package.json", "pnpm-workspace.yaml"], manifestPatterns: [],
  }) });
  await s.activate();
  assert.equal(s.contextValues["guget:hasTui"], false);
  assert.equal(s.contextValues["guget:hasDotnetProjects"], false);
  assert.deepEqual(s.contextValues["guget:manifestNames"], []);
  assert.deepEqual(s.contextValues["guget:manifestExtensions"], []);
  assert.equal(s.status.visible, false);
});

test("a guget that turns NuGet off hides .NET menus even without the VS Code setting", async () => {
  const s = session();
  s.setDetect({ stdout: JSON.stringify({
    schemaVersion: 1, command: "detect", status: "ok", ecosystems: [], projects: [],
    manifestNames: ["go.mod"], manifestPatterns: [],
  }) });
  await s.activate();
  assert.deepEqual(s.contextValues["guget:manifestExtensions"], []);
});

test("without detect, guget.ecosystems without nuget skips the .NET fallback", async () => {
  const s = session({ settings: { ecosystems: { scope: "globalValue", value: ["go"] } } });
  s.setScan(dotnetOnly(async () => [project]));
  await s.activate();
  assert.equal(s.findArgs.some(([glob]) => glob.includes("csproj")), false);
  assert.equal(s.contextValues["guget:hasDotnetProjects"], false);
  assert.deepEqual(s.contextValues["guget:manifestExtensions"], []);
  assert.equal(s.status.visible, false);
});

// ─── Contributions ───

const manifest = JSON.parse(fs.readFileSync(path.resolve(__dirname, "../package.json"), "utf8"));

test("commands that work for every ecosystem have neutral titles", () => {
  const titles = Object.fromEntries(manifest.contributes.commands.map(c => [c.command, c.title]));
  assert.equal(titles["guget.manage"], "Guget: Manage Packages");
  assert.equal(titles["guget.manageProject"], "Guget: Manage Packages");
  assert.equal(titles["guget.installOrUpdate"], "Guget: Install/Update guget");
  assert.doesNotMatch(manifest.description, /^Manage NuGet packages across \.NET/);
});

test("every contributed command is registered and every when-clause key is set", async () => {
  const s = session();
  await s.activate();
  for (const command of manifest.contributes.commands) {
    assert.ok(s.commands.has(command.command), command.command);
  }
  const whens = Object.values(manifest.contributes.menus).flat().map(item => item.when).filter(Boolean);
  for (const key of new Set(whens.join(" ").match(/guget:\w+/g))) {
    assert.ok(key in s.contextValues, `${key} is set at activation`);
  }
  // The install command stays in the palette so it works before guget exists.
  assert.equal(manifest.contributes.menus.commandPalette.some(item => item.command === "guget.installOrUpdate"), false);
});

test("a workspace cannot choose the program the extension runs", () => {
  assert.equal(manifest.contributes.configuration.properties["guget.binaryPath"].scope, "machine");
  assert.equal(manifest.capabilities.untrustedWorkspaces.supported, false);
  assert.equal(manifest.capabilities.virtualWorkspaces.supported, false);
});

test("project buttons show before activation on .NET files, and never in node_modules", () => {
  for (const menu of ["explorer/context", "editor/title"]) {
    const [{ when }] = manifest.contributes.menus[menu];
    assert.match(when, /!guget:scanned && resourceExtname =~ \/\^\\\.\(csproj\|fsproj\|vbproj\)\$\//);
    assert.match(when, /!\(resourcePath =~ .*node_modules/);
  }
});

test("every Python requirements name guget reads activates the extension", () => {
  for (const glob of ["requirements*.txt", "*requirements.txt", "requirements*.in", "*requirements.in"]) {
    assert.ok(manifest.activationEvents.includes(`workspaceContains:**/${glob}`), glob);
  }
});

test("guget.ecosystems lists exactly the ecosystem ids guget knows", () => {
  const setting = manifest.contributes.configuration.properties["guget.ecosystems"];
  assert.deepEqual(setting.default, []);
  assert.deepEqual(setting.items.enum, ["nuget", "npm", "libman", "go", "cargo", "pypi", "maven"]);
  assert.equal(manifest.contributes.configuration.properties["guget.checkForUpdates"].default, true);
});
