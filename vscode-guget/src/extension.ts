import * as path from "path";
import * as vscode from "vscode";
import { enabledEcosystems, gugetEnvOverrides, gugetEnvironment, resolveGugetBinary } from "./gugetBinary";
import { GugetSetup } from "./install";
import {
  Detection, EXCLUDE_GLOB, FALLBACK_MANIFESTS, MANIFEST_GLOB, ManifestContext, detectEcosystems, displayName,
  isExcludedPath, listsManifest, manifestContext, manifestGlob, mergeDetections, nugetEnabled, tuiManifestContext, withFeature,
} from "./detect";
import { containingFolder, findWorkspaceRoot } from "./workspaceRoot";

export async function activate(context: vscode.ExtensionContext) {
  const statusBarItem = vscode.window.createStatusBarItem(vscode.StatusBarAlignment.Left, 0);
  statusBarItem.text = "$(package) guget";
  statusBarItem.tooltip = "Manage packages";
  statusBarItem.command = "guget.manage";
  statusBarItem.hide();
  context.subscriptions.push(statusBarItem);

  let disposed = false;
  let generation = 0;
  let scanning = false;
  let scanPromise: Promise<void>;
  // The last scan published.
  let workspace: WorkspaceScan | undefined;
  const setup = new GugetSetup(context, () => refreshProjects());

  const setManifestContext = (manifests: ManifestContext) => Promise.all([
    vscode.commands.executeCommand("setContext", "guget:manifestNames", manifests.names),
    vscode.commands.executeCommand("setContext", "guget:manifestExtensions", manifests.extensions),
  ]);
  // With a guget present, menus show for every manifest it may know until
  // detect narrows them to the ecosystems its TUI opens.
  const onBinary = () => {
    if (!workspace) {
      void setManifestContext(tuiManifestContext(undefined, enabledEcosystems()));
    }
  };

  // Only publish a scan if no newer filesystem or workspace event invalidated it.
  // A burst of events requests one follow-up scan instead of concurrent scans.
  async function scanProjects() {
    try {
      while (!disposed) {
        const scanGeneration = generation;
        let found: WorkspaceScan;
        try {
          found = await scanWorkspace(onBinary);
        } catch (error) {
          if (scanGeneration !== generation) {
            continue;
          }
          console.warn("guget: could not scan workspace projects", error);
          return;
        }
        if (disposed) {
          return;
        }
        if (scanGeneration !== generation) {
          continue;
        }
        await vscode.commands.executeCommand("setContext", "guget:hasDotnetProjects", found.all.includes("nuget"));
        // Menus for other manifests key off these lists, so a guget release
        // that adds an ecosystem's TUI enables them without an extension update.
        await vscode.commands.executeCommand("setContext", "guget:ecosystems", found.all);
        await vscode.commands.executeCommand("setContext", "guget:tuiEcosystems", found.tui);
        // An empty array is truthy in when clauses; this is the boolean form.
        await vscode.commands.executeCommand("setContext", "guget:hasTui", found.tui.length > 0);
        await setManifestContext(found.manifests);
        // Until this is set, the menus show on .NET projects by extension, so
        // a project file opened without a folder has its button.
        await vscode.commands.executeCommand("setContext", "guget:scanned", true);
        workspace = found;
        if (disposed) {
          return;
        }
        if (scanGeneration !== generation) {
          continue;
        }
        if (found.tui.length > 0) {
          statusBarItem.tooltip = "Manage packages: " + found.tui.map(displayName).join(", ");
          statusBarItem.show();
        } else {
          statusBarItem.hide();
        }
        return;
      }
    } catch (error) {
      console.warn("guget: could not update workspace project context", error);
    } finally {
      scanning = false;
    }
  }

  function refreshProjects(): Promise<void> {
    generation++;
    if (!scanning) {
      scanning = true;
      scanPromise = scanProjects();
    }
    return scanPromise;
  }

  context.subscriptions.push({ dispose() { disposed = true; } });
  const watcher = vscode.workspace.createFileSystemWatcher(MANIFEST_GLOB);
  const onManifest = (uri?: vscode.Uri) => {
    const folder = uri && containingFolder(workspaceFolderPaths(), uri.fsPath);
    return folder && isExcludedPath(path.relative(folder, uri.fsPath)) ? Promise.resolve() : refreshProjects();
  };
  context.subscriptions.push(
    watcher,
    watcher.onDidCreate(onManifest),
    watcher.onDidDelete(onManifest),
    vscode.workspace.onDidChangeWorkspaceFolders(refreshProjects),
    // Detect reports only the ecosystems guget.ecosystems enables.
    vscode.workspace.onDidChangeConfiguration(event => {
      if (event.affectsConfiguration("guget.ecosystems") || event.affectsConfiguration("guget.binaryPath")) {
        void refreshProjects();
      }
    })
  );

  // guget.manage — command palette / keybinding / status bar
  context.subscriptions.push(
    vscode.commands.registerCommand("guget.manage", async () => {
      const targetFolder = await pickFolder();
      if (!targetFolder) {
        return;
      }
      // Offers to install guget when it is missing, then continues.
      const binary = await setup.requireBinary();
      if (binary) {
        launchGuget(context, binary, targetFolder);
      }
    })
  );

  // guget.manageProject — explorer context menu / editor title button
  context.subscriptions.push(
    vscode.commands.registerCommand("guget.manageProject", async (uri?: vscode.Uri) => {
      if (!uri) {
        return;
      }
      // An install from here rescans, so workspace describes the new binary.
      const binary = await setup.requireBinary();
      if (!binary) {
        return;
      }
      const target = await projectTarget(binary, uri.fsPath, workspace);
      launchGuget(context, binary, target.folder, target.select);
    })
  );

  context.subscriptions.push(
    vscode.commands.registerCommand("guget.installOrUpdate", () => setup.installOrUpdate())
  );

  // Register event handlers before starting discovery so activation cannot miss a save.
  await refreshProjects();
  // The release check runs in the background; it never delays activation.
  void setup.checkForUpdates(workspace?.binary).catch(error => console.warn("guget: update check failed", error));
}

export function deactivate() {}

// ─────────────────────────────────────────────
// Context key management
// ─────────────────────────────────────────────

interface WorkspaceScan {
  // Every ecosystem found, and those the guget TUI can open.
  all: string[];
  tui: string[];
  // The manifests whose menus open guget.
  manifests: ManifestContext;
  // The guget binary used, if one resolved, and its answer. A guget without
  // the detect command gives none.
  binary?: string;
  detection?: Detection;
}

function workspaceFolderPaths(): string[] {
  return (vscode.workspace.workspaceFolders ?? []).map(folder => folder.uri.fsPath);
}

// Asks guget which ecosystems the workspace folders contain. A guget without
// the detect command, or none at all, leaves the original NuGet-only check.
// onBinary is called when a guget resolves, before it answers.
async function scanWorkspace(onBinary: () => void): Promise<WorkspaceScan> {
  const folders = workspaceFolderPaths();
  const binary = folders.length > 0 ? await resolveGugetBinary({ quiet: true }) : undefined;
  const enabled = enabledEcosystems();
  if (binary) {
    onBinary();
    const env = gugetEnvironment();
    const detections = await Promise.all(folders.map(folder => detectEcosystems(binary, folder, env)));
    if (detections.every(detection => detection !== undefined)) {
      const detection = mergeDetections(detections as Detection[]);
      const tui = withFeature(detection, "tui");
      return {
        all: detection.ecosystems.map(e => e.ecosystem),
        tui,
        manifests: tuiManifestContext(detection, enabled),
        binary,
        detection,
      };
    }
  }
  // Without detect, guget opens .NET projects only, unless NuGet is off.
  const nuget = nugetEnabled(undefined, enabled);
  const hasDotnet = nuget && await hasFile(FALLBACK_MANIFESTS.nuget);
  const found = hasDotnet ? ["nuget"] : [];
  return {
    all: found,
    tui: found,
    manifests: manifestContext(nuget ? FALLBACK_MANIFESTS.nuget : []),
    binary,
  };
}

async function hasFile(manifests: string[]): Promise<boolean> {
  if (manifests.length === 0) {
    return false;
  }
  return (await vscode.workspace.findFiles(manifestGlob(manifests), EXCLUDE_GLOB, 1)).length > 0;
}

// Where to open guget for manifest, and the project to select. A workspace
// member opens at its workspace root. guget skips folders such as build and
// git-ignored ones below the folder it opens, so a project it would not list
// there opens in its own folder instead.
async function projectTarget(
  binary: string, manifest: string, scan: WorkspaceScan | undefined,
): Promise<{ folder: string; select?: string }> {
  const root = await findWorkspaceRoot(manifest, containingFolder(workspaceFolderPaths(), manifest));
  const here = path.dirname(manifest);
  // A project listed from the workspace folder is listed from any root below.
  let detection = scan?.binary === binary ? scan.detection : undefined;
  if (!detection?.reportsManifests || !listsManifest(detection, manifest)) {
    detection = await detectEcosystems(binary, root, gugetEnvironment());
  }
  if (!detection?.reportsManifests) {
    // An older guget cannot select a project.
    return { folder: here };
  }
  return { folder: listsManifest(detection, manifest) ? root : here, select: manifest };
}

// ─────────────────────────────────────────────
// Launch guget
// ─────────────────────────────────────────────

// select is the manifest of the project to select, for a guget that
// accepts --select.
function launchGuget(context: vscode.ExtensionContext, binaryPath: string, targetFolder: string, select?: string) {
  const config = vscode.workspace.getConfiguration("guget");
  const additionalArgs = config.get<string[]>("additionalArgs", []);

  // Pass a flag only for settings the user set in VS Code, so guget's own
  // settings file and environment apply otherwise.
  const args: string[] = ["-p", targetFolder];
  if (select) {
    args.push("--select", select);
  }
  if (isExplicitlySet(config, "verbosity")) {
    args.push("-v", config.get<string>("verbosity", "warn"));
  }
  if (isExplicitlySet(config, "theme")) {
    args.push("-t", config.get<string>("theme", "auto"));
  }
  if (isExplicitlySet(config, "sortField") || isExplicitlySet(config, "sortDirection")) {
    // guget releases before "requested" accept only the older name "current"
    // for this sort; every release accepts "current".
    const configuredField = config.get<string>("sortField", "status");
    const sortField = configuredField === "requested" ? "current" : configuredField;
    const sortDirection = config.get<string>("sortDirection", "asc");
    args.push("-o", `${sortField}:${sortDirection}`);
  }
  args.push(...additionalArgs);

  const terminal = vscode.window.createTerminal({
    name: "guget",
    shellPath: binaryPath,
    shellArgs: args,
    cwd: targetFolder,
    // guget.ecosystems, as GUGET_ECOSYSTEMS; merged into the inherited environment.
    env: gugetEnvOverrides(),
    location: vscode.TerminalLocation.Editor,
    iconPath: vscode.Uri.file(
      path.join(context.extensionPath, "icon.svg")
    ),
    isTransient: true,
  });

  terminal.show(false);
  // Editor-location terminals may not receive keyboard focus automatically;
  // explicitly focus the active terminal so keystrokes go to guget immediately.
  vscode.commands.executeCommand("workbench.action.terminal.focus");

  // VS Code removes the editor tab when its terminal closes. Tab labels are
  // shared by every guget session and cannot identify a session's terminal.
}

// ─────────────────────────────────────────────
// Helpers
// ─────────────────────────────────────────────

async function pickFolder(): Promise<string | undefined> {
  const folders = vscode.workspace.workspaceFolders;

  if (!folders || folders.length === 0) {
    const picked = await vscode.window.showOpenDialog({
      canSelectFolders: true,
      canSelectFiles: false,
      canSelectMany: false,
      openLabel: "Select project folder",
    });
    return picked?.[0]?.fsPath;
  }

  if (folders.length === 1) {
    return folders[0].uri.fsPath;
  }

  const chosen = await vscode.window.showWorkspaceFolderPick({
    placeHolder: "Select the workspace folder to manage packages in",
  });
  return chosen?.uri.fsPath;
}

// Reports whether the user set key in user, workspace, or folder settings,
// as opposed to inheriting the extension's default.
function isExplicitlySet(config: vscode.WorkspaceConfiguration, key: string): boolean {
  const inspected = config.inspect(key);
  return (
    inspected?.globalValue !== undefined ||
    inspected?.workspaceValue !== undefined ||
    inspected?.workspaceFolderValue !== undefined
  );
}
