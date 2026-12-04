import * as vscode from "vscode";
import { execFile, spawn } from "child_process";
import { configuredBinaryPath, gugetEnvironment, resolveGugetBinary } from "./gugetBinary";

const INSTALL_GUIDE = "https://github.com/nulifyer/guget/blob/main/docs/installation.md";
const SCRIPT_BASE = "https://raw.githubusercontent.com/nulifyer/guget/main/.scripts/";

// Time between automatic release checks, and where the last one is kept.
const UPDATE_CHECK_INTERVAL_MS = 24 * 60 * 60 * 1000;
const LAST_CHECK_KEY = "guget.lastUpdateCheck";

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
  stdout: string;
  stderr: string;
}

// Installs, updates, and checks guget. Output of commands it runs goes to the
// "guget" output channel, which is shown while they run.
export class GugetSetup {
  private output: vscode.OutputChannel | undefined;
  private running: Promise<unknown> | undefined;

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

  // Resolves the guget binary for an action the user started. When none is
  // found, offers to install it or choose its path, then returns the binary
  // so the action continues.
  async requireBinary(): Promise<string | undefined> {
    const binary = await resolveGugetBinary();
    if (binary) {
      return binary;
    }
    if (configuredBinaryPath()) {
      // resolveGugetBinary warned about the setting; installing would not
      // change which binary it names.
      const action = await vscode.window.showErrorMessage(
        "guget binary not found. Install it or set guget.binaryPath in settings.",
        "Open Settings",
        "Installation Guide"
      );
      if (action === "Open Settings") {
        void vscode.commands.executeCommand("workbench.action.openSettings", "guget.binaryPath");
      } else if (action === "Installation Guide") {
        void vscode.env.openExternal(vscode.Uri.parse(INSTALL_GUIDE));
      }
      return undefined;
    }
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
      void vscode.window.showInformationMessage(`Installed ${version ?? "guget"}.`);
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
        return; // resolveGugetBinary reported the invalid setting.
      }
      await this.install();
      return;
    }
    await this.update(binary);
  }

  update(binary: string): Promise<void> {
    return this.exclusive(async () => {
      const sessions = (vscode.window.terminals ?? []).filter(terminal => terminal.name === "guget");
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
      if (result.code !== 0) {
        const reason = firstLine(result.stderr) ?? firstLine(result.stdout);
        this.reportFailure(reason ? `guget could not update: ${reason}` : "guget could not update.");
        return;
      }
      const version = await this.version(binary);
      const summary = firstLine(result.stdout) ?? "guget is current.";
      void vscode.window.showInformationMessage(version ? `${summary} Running ${version}.` : summary);
      await this.onChanged();
    });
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

  private async version(binary: string): Promise<string | undefined> {
    return firstLine(await execText(binary, ["--version"], 10_000) ?? "");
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

  // Runs a command with its output in the guget output channel and a
  // cancellable progress notification.
  private runVisible(title: string, command: string, args: string[], display: string, env?: NodeJS.ProcessEnv): Promise<RunResult> {
    const output = this.channel();
    output.show(true);
    output.appendLine(`$ ${display}`);
    return Promise.resolve(vscode.window.withProgress(
      { location: vscode.ProgressLocation.Notification, title, cancellable: true },
      (_progress, token) => new Promise<RunResult>(resolve => {
        let stdout = "";
        let stderr = "";
        const child = spawn(command, args, { env: env ?? process.env, windowsHide: true });
        token.onCancellationRequested(() => child.kill());
        child.stdout?.on("data", (chunk: Buffer) => { const text = chunk.toString(); stdout += text; output.append(text); });
        child.stderr?.on("data", (chunk: Buffer) => { const text = chunk.toString(); stderr += text; output.append(text); });
        child.on("error", error => {
          output.appendLine(String(error));
          resolve({ code: -1, stdout, stderr: stderr || String(error) });
        });
        child.on("close", code => {
          output.appendLine(`[exit ${code ?? "signal"}]`);
          resolve({ code, stdout, stderr });
        });
      })
    ));
  }
}

function firstLine(text: string | undefined): string | undefined {
  return text?.split(/\r?\n/).map(line => line.trim()).find(line => line !== "");
}

// Runs binary with args and returns its stdout, or undefined when it fails.
function execText(binary: string, args: string[], timeout: number): Promise<string | undefined> {
  const env = gugetEnvironment();
  return new Promise(resolve => {
    execFile(binary, args, { timeout, windowsHide: true, env: env ?? process.env }, (error, stdout) => {
      resolve(error ? undefined : String(stdout));
    });
  });
}
