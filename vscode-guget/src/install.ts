import * as vscode from "vscode";
import { ChildProcess, spawn } from "child_process";
import { configuredBinaryPath, execText, gugetEnvironment, resolveGugetBinary } from "./gugetBinary";
import { createOnce, removeOlder } from "./storage";
import { reportedVersion } from "./version";

const INSTALL_GUIDE = "https://github.com/nulifyer/guget/blob/main/docs/installation.md";
const SCRIPT_BASE = "https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/";

// Time between automatic release checks, and where the last one is kept.
const UPDATE_CHECK_INTERVAL_MS = 24 * 60 * 60 * 1000;
const LAST_CHECK_KEY = "guget.lastUpdateCheck";

// When the user last answered "Not Now" to the install offer, and whether
// they turned it off.
const OFFER_DECLINED_KEY = "guget.installOfferDeclined";
const OFFER_OFF_KEY = "guget.installOfferOff";
const OFFER_QUIET_MS = 7 * 24 * 60 * 60 * 1000;
// The file that marks the offer as shown in a VS Code session.
const OFFER_FILE_PREFIX = "offer-";

// The terminals of this window's running guget sessions.
export const TERMINAL_NAME = "guget";
export function openSessions(): vscode.Terminal[] {
  return (vscode.window.terminals ?? []).filter(terminal => terminal.name === TERMINAL_NAME && !terminal.exitStatus);
}

export interface InstallerCommand {
  command: string;
  args: string[];
  // The command line shown to the user before it runs.
  display: string;
}

// The official installer for the platform, as documented in
// docs/installation.md. It installs to /usr/local/bin when writable, else
// ~/.local/bin, or %LOCALAPPDATA%\Programs\guget on Windows; it never uses
// sudo.
export function installerCommand(platform: NodeJS.Platform = process.platform): InstallerCommand {
  if (platform === "win32") {
    const script = `irm ${SCRIPT_BASE}install.ps1 | iex`;
    return {
      command: "powershell.exe",
      args: ["-NoProfile", "-NonInteractive", "-Command", script],
      display: `powershell.exe -NoProfile -NonInteractive -Command "${script}"`,
    };
  }
  const url = `${SCRIPT_BASE}install.sh`;
  const script = [
    "set -o pipefail",
    `url=${url}`,
    'if command -v curl >/dev/null 2>&1; then curl -fsSL "$url" | bash',
    'elif command -v wget >/dev/null 2>&1; then wget -qO- "$url" | bash',
    'else echo "Installing guget needs curl or wget." >&2; exit 1; fi',
  ].join("\n");
  return { command: "bash", args: ["-c", script], display: `curl -fsSL ${url} | bash  (wget -qO- when curl is missing)` };
}

// Parses `guget self-update --check` output: the newer version, or
// undefined when guget is current.
export function parseUpdateCheck(stdout: string): string | undefined {
  return /^guget (\S+) available/m.exec(stdout)?.[1];
}

interface RunResult {
  code: number | null;
  cancelled: boolean;
  stdout: string;
  stderr: string;
}

// Installs, updates, and checks guget. Output of commands it runs goes to the
// "guget" output channel, which is shown while commands the user started run.
export class GugetSetup {
  private output: vscode.OutputChannel | undefined;
  private running: Promise<unknown> | undefined;
  // The automatic update, while it runs.
  private automatic: Promise<unknown> | undefined;
  private offeredInstall = false;

  constructor(
    private readonly context: vscode.ExtensionContext,
    // Called after the binary changes, so workspace detection reruns.
    private readonly onChanged: () => Promise<void>,
  ) {}

  private channel(): vscode.OutputChannel {
    if (!this.output) {
      this.output = vscode.window.createOutputChannel("guget");
      this.context.subscriptions.push(this.output);
    }
    return this.output;
  }

  // Whether an install or update is running.
  get busy(): boolean {
    return this.running !== undefined;
  }

  // Resolves the guget binary for an action the user started. When none is
  // found, offers to install it or choose its path, then returns the binary
  // so the action continues.
  async requireBinary(): Promise<string | undefined> {
    await this.waitForAutomaticUpdate();
    const binary = await resolveGugetBinary();
    if (binary) {
      return binary;
    }
    if (configuredBinaryPath()) {
      // Installing would not change which binary the setting names.
      await this.reportInvalidPath();
      return undefined;
    }
    this.offeredInstall = true;
    const action = await vscode.window.showErrorMessage(
      "guget is not installed. Install it to manage packages from VS Code.",
      "Install guget",
      "Set Path…",
      "Installation Guide"
    );
    if (action === "Install guget") {
      return this.install();
    }
    if (action === "Set Path…") {
      return this.choosePath();
    }
    if (action === "Installation Guide") {
      void vscode.env.openExternal(vscode.Uri.parse(INSTALL_GUIDE));
    }
    return undefined;
  }

  // Offers once per VS Code session to install guget for a workspace it could
  // manage. "Not Now" keeps the offer away for a week. The commands still
  // offer it when the user asks for guget.
  async offerInstall(now = Date.now()): Promise<void> {
    const state = this.context.globalState;
    if (this.offeredInstall || this.running || configuredBinaryPath()) {
      return;
    }
    this.offeredInstall = true;
    const declined = state.get<number>(OFFER_DECLINED_KEY, 0);
    if (state.get<boolean>(OFFER_OFF_KEY, false) || (now >= declined && now - declined < OFFER_QUIET_MS)) {
      return;
    }
    // The windows of one VS Code session have the same parent process;
    // vscode.env.sessionId differs between them. A later session can get the
    // same process id, so old files go.
    const storage = this.context.globalStorageUri.fsPath;
    await removeOlder(storage, OFFER_FILE_PREFIX, OFFER_QUIET_MS, now);
    if (!await createOnce(storage, `${OFFER_FILE_PREFIX}${process.ppid}`)) {
      return;
    }
    const action = await vscode.window.showInformationMessage(
      "guget is not installed. Install it to manage this workspace's packages.",
      "Install guget",
      "Not Now",
      "Don't Ask Again"
    );
    if (action === "Install guget") {
      await this.install();
    } else if (action === "Not Now") {
      await state.update(OFFER_DECLINED_KEY, Date.now());
    } else if (action === "Don't Ask Again") {
      await state.update(OFFER_OFF_KEY, true);
    }
  }

  private async reportInvalidPath(): Promise<void> {
    const action = await vscode.window.showWarningMessage(
      `guget.binaryPath "${configuredBinaryPath()}" must be an absolute path to an executable file. Correct or clear this setting to launch guget.`,
      "Open Settings"
    );
    if (action === "Open Settings") {
      void vscode.commands.executeCommand("workbench.action.openSettings", "guget.binaryPath");
    }
  }

  private async choosePath(): Promise<string | undefined> {
    const picked = await vscode.window.showOpenDialog({
      canSelectFiles: true,
      canSelectFolders: false,
      canSelectMany: false,
      openLabel: "Use as guget",
    });
    const file = picked?.[0]?.fsPath;
    if (!file) {
      return undefined;
    }
    await vscode.workspace.getConfiguration("guget").update("binaryPath", file, vscode.ConfigurationTarget.Global);
    const binary = await resolveGugetBinary();
    if (binary) {
      await this.onChanged();
    }
    return binary;
  }

  // Runs the official installer, then returns the binary it installed.
  install(): Promise<string | undefined> {
    return this.exclusive(async () => {
      const installer = installerCommand();
      const result = await this.runVisible("Installing guget", installer.command, installer.args, installer.display);
      if (result.cancelled) {
        return undefined;
      }
      if (result.code !== 0) {
        this.reportFailure("guget installation failed.");
        return undefined;
      }
      const binary = await resolveGugetBinary();
      if (!binary) {
        const action = await vscode.window.showWarningMessage(
          "guget was installed, but VS Code cannot find it. Restart VS Code so it sees the updated PATH, or set guget.binaryPath.",
          "Open Settings"
        );
        if (action === "Open Settings") {
          void vscode.commands.executeCommand("workbench.action.openSettings", "guget.binaryPath");
        }
        return undefined;
      }
      const version = await this.version(binary);
      void vscode.window.showInformationMessage(`Installed guget${version ? ` ${version}` : ""}.`);
      await this.onChanged();
      return binary;
    });
  }

  // Guget: Install/Update guget. Installs when no binary resolves, otherwise
  // runs `guget self-update`.
  async installOrUpdate(): Promise<void> {
    const binary = await resolveGugetBinary();
    if (!binary) {
      if (configuredBinaryPath()) {
        await this.reportInvalidPath();
        return;
      }
      await this.install();
      return;
    }
    await this.update(binary);
  }

  update(binary: string): Promise<void> {
    return this.exclusive(async () => {
      const sessions = openSessions();
      if (sessions.length > 0) {
        const choice = await vscode.window.showWarningMessage(
          "Close the open guget sessions before updating guget?",
          { modal: true },
          "Close and Update"
        );
        if (choice !== "Close and Update") {
          return;
        }
        sessions.forEach(terminal => terminal.dispose());
      }
      const result = await this.runVisible("Updating guget", binary, ["self-update"], `${binary} self-update`, gugetEnvironment());
      if (result.cancelled) {
        return;
      }
      if (result.code !== 0) {
        const reason = firstLine(result.stderr) ?? firstLine(result.stdout);
        this.reportFailure(reason ? `guget could not update: ${reason}` : "guget could not update.");
        return;
      }
      const version = await this.version(binary);
      const summary = firstLine(result.stdout) ?? "guget is current.";
      void vscode.window.showInformationMessage(version ? `${summary} Running guget ${version}.` : summary);
      await this.onChanged();
    });
  }

  // Updates guget without being asked, from version current to at least
  // wanted. It reports the result once and leaves the output channel closed.
  async updateAutomatically(binary: string, current: string, wanted: string): Promise<void> {
    const work = this.exclusive(async () => {
      const result = await this.runVisible("Updating guget", binary, ["self-update"], `${binary} self-update`, gugetEnvironment(), true);
      const version = await this.version(binary);
      if (result.code === 0 && version && version !== current) {
        void vscode.window.showInformationMessage(`Updated guget ${current} to ${version}.`);
        await this.onChanged();
        return;
      }
      this.reportNotUpdated(wanted, firstLine(result.stderr) ?? firstLine(result.stdout));
    });
    this.automatic = work;
    try {
      await work;
    } finally {
      this.automatic = undefined;
    }
  }

  // The one message about an automatic update that did not happen.
  reportNotUpdated(wanted: string, reason: string | undefined) {
    const message = `guget was not updated to ${wanted}${reason ? `: ${reason}` : "."}`;
    this.channel().appendLine(message);
    void vscode.window.showWarningMessage(message, "Show Output").then(action => {
      if (action === "Show Output") {
        this.channel().show(true);
      }
    });
  }

  // A launch waits for a running automatic update, so it opens the new guget.
  // Cancelling the wait opens guget at once; the update goes on.
  private async waitForAutomaticUpdate(): Promise<void> {
    const automatic = this.automatic;
    if (!automatic) {
      return;
    }
    await vscode.window.withProgress(
      { location: vscode.ProgressLocation.Notification, title: "Updating guget before it opens", cancellable: true },
      (_progress, token) => Promise.race([
        automatic.then(() => undefined, () => undefined),
        new Promise<undefined>(resolve => { token.onCancellationRequested(() => resolve(undefined)); }),
      ])
    );
  }

  // Checks for a newer guget release at most once a day, using guget's own
  // check, and offers to update. Network access happens in guget only; it
  // sends nothing about the workspace.
  async checkForUpdates(binary: string | undefined, now = Date.now()): Promise<void> {
    if (!binary || this.running) {
      return;
    }
    if (!vscode.workspace.getConfiguration("guget").get<boolean>("checkForUpdates", true)) {
      return;
    }
    const last = this.context.globalState.get<number>(LAST_CHECK_KEY, 0);
    if (now - last < UPDATE_CHECK_INTERVAL_MS && now >= last) {
      return;
    }
    // Respect guget's own update-check setting (and GUGET_NO_UPDATE_CHECK).
    const setting = await execText(binary, ["config", "get", "update-check"], 10_000);
    if (setting?.trim() === "false") {
      return;
    }
    await this.context.globalState.update(LAST_CHECK_KEY, now);
    const stdout = await execText(binary, ["self-update", "--check"], 30_000);
    const available = stdout && parseUpdateCheck(stdout);
    if (!available) {
      return;
    }
    const action = await vscode.window.showInformationMessage(
      `guget ${available} is available.`,
      "Update",
      "Don't Check Again"
    );
    if (action === "Update") {
      await this.update(binary);
    } else if (action === "Don't Check Again") {
      await vscode.workspace.getConfiguration("guget").update("checkForUpdates", false, vscode.ConfigurationTarget.Global);
    }
  }

  // The version guget reports, such as "2.0.0".
  async version(binary: string): Promise<string | undefined> {
    return reportedVersion(await execText(binary, ["--version"], 10_000));
  }

  private async exclusive<T>(work: () => Promise<T>): Promise<T | undefined> {
    if (this.running) {
      void vscode.window.showInformationMessage("guget is already being installed or updated.");
      return undefined;
    }
    const promise = work();
    this.running = promise;
    try {
      return await promise;
    } finally {
      this.running = undefined;
    }
  }

  private reportFailure(message: string) {
    void vscode.window.showErrorMessage(message, "Show Output").then(action => {
      if (action === "Show Output") {
        this.channel().show(true);
      }
    });
  }

  // Runs a command with its output in the guget output channel. quiet leaves
  // the channel closed and shows progress in the status bar only; otherwise a
  // notification shows it and can cancel it.
  private runVisible(
    title: string, command: string, args: string[], display: string, env?: NodeJS.ProcessEnv, quiet = false,
  ): Promise<RunResult> {
    const output = this.channel();
    if (!quiet) {
      output.show(true);
    }
    output.appendLine(`$ ${display}`);
    const location = quiet ? vscode.ProgressLocation.Window : vscode.ProgressLocation.Notification;
    return Promise.resolve(vscode.window.withProgress(
      { location, title, cancellable: !quiet },
      (_progress, token) => new Promise<RunResult>(resolve => {
        let stdout = "";
        let stderr = "";
        let cancelled = false;
        // The installer is a shell with children of its own. As the leader of
        // a process group, all of it stops on Cancel.
        const group = process.platform !== "win32";
        const child = spawn(command, args, { env: env ?? process.env, windowsHide: true, detached: group });
        token.onCancellationRequested(() => {
          cancelled = true;
          stop(child, group);
        });
        child.stdout?.on("data", (chunk: Buffer) => { const text = chunk.toString(); stdout += text; output.append(text); });
        child.stderr?.on("data", (chunk: Buffer) => { const text = chunk.toString(); stderr += text; output.append(text); });
        child.on("error", error => {
          output.appendLine(String(error));
          resolve({ code: -1, cancelled, stdout, stderr: stderr || String(error) });
        });
        child.on("close", code => {
          output.appendLine(cancelled ? "[cancelled]" : `[exit ${code ?? "signal"}]`);
          resolve({ code, cancelled, stdout, stderr });
        });
      })
    ));
  }
}

function stop(child: ChildProcess, group: boolean) {
  if (group && child.pid) {
    try {
      process.kill(-child.pid);
      return;
    } catch {
      // The group is gone already.
    }
  }
  child.kill();
}

function firstLine(text: string | undefined): string | undefined {
  return text?.split(/\r?\n/).map(line => line.trim()).find(line => line !== "");
}
