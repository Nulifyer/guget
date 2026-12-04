import * as path from "path";
import * as vscode from "vscode";
import { enabledEcosystems, gugetEnvOverrides, gugetEnvironment, resolveGugetBinary } from "./gugetBinary";
import { GugetSetup } from "./install";
import {
  Detection, EXCLUDE_GLOB, FALLBACK_MANIFESTS, MANIFEST_GLOB, ManifestContext, detectEcosystems, displayName,
  isExcludedPath, manifestContext, mergeDetections, nugetEnabled, tuiManifestContext, withFeature,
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
  // Whether the guget found by the last scan accepts --select.
  let supportsSelect = false;
  // The guget binary the last scan used, if any.
  let scannedBinary: string | undefined;
  const setup = new GugetSetup(context, () => refreshProjects());

  // Menus show for every manifest guget knows until detect narrows them to
  // the ecosystems this guget's TUI opens.
  const setManifestContext = (manifests: ManifestContext) => Promise.all([
    vscode.commands.executeCommand("setContext", "guget:manifestNames", manifests.names),
    vscode.commands.executeCommand("setContext", "guget:manifestExtensions", manifests.extensions),
  ]);
  void setManifestContext(tuiManifestContext(undefined, enabledEcosystems()));

  // Only publish a scan if no newer filesystem or workspace event invalidated it.
  // A burst of events requests one follow-up scan instead of concurrent scans.
  async function scanProjects() {
    try {
      while (!disposed) {
        const scanGeneration = generation;
        let found: WorkspaceEcosystems;
        try {
          found = await scanWorkspace();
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
        supportsSelect = found.supportsSelect;
        scannedBinary = found.binary;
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
  const onManifest = (uri?: vscode.Uri) => uri && isExcludedPath(uri.fsPath) ? Promise.resolve() : refreshProjects();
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
      // An install from here rescans, so supportsSelect describes the new binary.
      const binary = await setup.requireBinary();
      if (!binary) {
        return;
      }
      if (!supportsSelect) {
        // An older guget cannot select a project; open it in the manifest's folder.
        launchGuget(context, binary, path.dirname(uri.fsPath));
        return;
      }
      // A workspace member opens at its workspace root, selected.
      const folders = (vscode.workspace.workspaceFolders ?? []).map(folder => folder.uri.fsPath);
      const root = await findWorkspaceRoot(uri.fsPath, containingFolder(folders, uri.fsPath));
      launchGuget(context, binary, root, uri.fsPath);
    })
  );

  context.subscriptions.push(
    vscode.commands.registerCommand("guget.installOrUpdate", () => setup.installOrUpdate())
  );

  // Register event handlers before starting discovery so activation cannot miss a save.
  await refreshProjects();
  // The release check runs in the background; it never delays activation.
  void setup.checkForUpdates(scannedBinary).catch(error => console.warn("guget: update check failed", error));
}

export function deactivate() {}

// ─────────────────────────────────────────────
// Context key management
// ─────────────────────────────────────────────

interface WorkspaceEcosystems {
  // Every ecosystem found, and those the guget TUI can open.
  all: string[];
  tui: string[];
  // The manifests whose menus open guget.
  manifests: ManifestContext;
  supportsSelect: boolean;
  // The guget binary used, if one resolved.
  binary?: string;
}

// Asks guget which ecosystems the workspace folders contain. A guget without
// the detect command, or none at all, leaves the original NuGet-only check.
async function scanWorkspace(): Promise<WorkspaceEcosystems> {
  const folders = vscode.workspace.workspaceFolders ?? [];
  const binary = folders.length > 0 ? await resolveGugetBinary({ quiet: true }) : undefined;
  const enabled = enabledEcosystems();
  if (binary) {
    const env = gugetEnvironment();
    const detections = await Promise.all(folders.map(folder => detectEcosystems(binary, folder.uri.fsPath, env)));
    if (detections.every(detection => detection !== undefined)) {
      const merged = mergeDetections(detections as Detection[]);
      return {
        all: merged.ecosystems.map(e => e.ecosystem),
        tui: withFeature(merged, "tui"),
        manifests: tuiManifestContext(merged, enabled),
        supportsSelect: merged.reportsManifests,
        binary,
      };
    }
  }
  // Without detect, guget opens .NET projects only, unless NuGet is off.
  if (!nugetEnabled(undefined, enabled)) {
    return { all: [], tui: [], manifests: manifestContext([]), supportsSelect: false, binary };
  }
  const hasDotnet = await checkForDotnetProjects();
  const manifests = manifestContext(FALLBACK_MANIFESTS.nuget);
  return hasDotnet
    ? { all: ["nuget"], tui: ["nuget"], manifests, supportsSelect: false, binary }
    : { all: [], tui: [], manifests, supportsSelect: false, binary };
}

async function checkForDotnetProjects(): Promise<boolean> {
  const files = await vscode.workspace.findFiles("**/*.{csproj,fsproj,vbproj}", EXCLUDE_GLOB, 1);
  return files.length > 0;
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

  const terminalName = "guget";

  const terminal = vscode.window.createTerminal({
    name: terminalName,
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
