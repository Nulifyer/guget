import { randomUUID } from "crypto";
import { FSWatcher, watch } from "fs";
import { mkdir, readFile, readdir, stat, unlink, writeFile } from "fs/promises";
import * as path from "path";
import * as vscode from "vscode";
import { configuredBinaryPath, execText, resolveGugetBinary } from "./gugetBinary";
import { GugetSetup, openSessions } from "./install";
import { createOnce } from "./storage";
import { DEVELOPMENT_VERSION, compareVersions, raisesMajor } from "./version";

// A session marker older than this belongs to a window that crashed and
// whose process id now names something else.
const MARKER_LIFETIME_MS = 7 * 24 * 60 * 60 * 1000;
// How long to follow an update another window runs; self-update itself gives
// up after two minutes.
const FOLLOW_MS = 3 * 60 * 1000;
const FOLLOW_INTERVAL_MS = 1000;

// The extension and guget are released together with the same version. When
// the extension has moved ahead of the guget it launches, AutoUpdate runs
// `guget self-update`, once per extension version, or asks first when that
// raises the major version. guget never downgrades.
//
// The windows of one VS Code agree through files in the extension's global
// storage: update-<version>.json, which the window that acts creates, and
// session-<pid>-<id>, which a window keeps while it has guget open.
export class AutoUpdate {
  private readonly storage: string;
  private readonly marker = `session-${process.pid}-${randomUUID()}`;
  // Orders this window's marker writes and removals.
  private markerWork: Promise<void> = Promise.resolve();
  // Whether an update waits for guget sessions to close, and the watcher that
  // sees other windows remove their markers.
  private pending = false;
  private watcher: FSWatcher | undefined;

  constructor(
    private readonly context: vscode.ExtensionContext,
    private readonly setup: GugetSetup,
    // Called after another window updated guget.
    private readonly onChanged: () => Promise<void>,
  ) {
    this.storage = context.globalStorageUri.fsPath;
    context.subscriptions.push({ dispose: () => this.stopWaiting() });
  }

  // Updates guget, or offers to, when it is older than the extension.
  // Reports whether it did either, so the daily check can stay quiet.
  async run(): Promise<boolean> {
    this.stopWaiting();
    const wanted = String(this.context.extension.packageJSON.version);
    if (wanted === DEVELOPMENT_VERSION || compareVersions(wanted, wanted) === undefined || !updatesAllowed()) {
      return false;
    }
    const claim = await this.readClaim(wanted);
    if (claim) {
      return this.follow(wanted, claim);
    }
    const binary = await resolveGugetBinary();
    if (!binary) {
      return false;
    }
    const chosen = configuredBinaryPath() !== "";
    const current = await this.setup.version(binary);
    const order = current === undefined ? undefined : compareVersions(current, wanted);
    if (order === undefined ? chosen : order >= 0) {
      return false;
    }
    // guget's own update-check setting. A guget without settings has none.
    if ((await execText(binary, ["config", "get", "update-check"], 10_000))?.trim() === "false") {
      return false;
    }
    // The user decides on a binary the user picked, and on a new major version.
    const asks = chosen || (current !== undefined && raisesMajor(current, wanted));
    if (!asks && await this.held()) {
      await this.waitForSessions();
      return false;
    }
    if (!await this.claim(wanted)) {
      const other = await this.readClaim(wanted);
      return other ? this.follow(wanted, other) : false;
    }
    try {
      if (current === undefined || order === undefined) {
        this.setup.reportNotUpdated(wanted, "it does not report a release version.");
      } else if (asks) {
        // The offer does not hold up the claim.
        void this.offer(binary, current, wanted, chosen);
      } else {
        await this.setup.updateAutomatically(binary, current, wanted);
      }
    } finally {
      await this.writeClaim(wanted, { pid: process.pid, done: true });
    }
    return true;
  }

  // Runs an update that waited for guget sessions to close.
  async retry(): Promise<void> {
    if (this.pending && !await this.held() && this.pending) {
      await this.run();
    }
  }

  // Whether replacing guget now would pull it from under someone.
  private async held(): Promise<boolean> {
    return this.setup.busy || openSessions().length > 0 || await this.sessionElsewhere();
  }

  private async waitForSessions(): Promise<void> {
    this.pending = true;
    try {
      await mkdir(this.storage, { recursive: true });
      this.watcher = watch(this.storage, () => void this.retry().catch(() => undefined));
      this.watcher.on("error", () => undefined);
    } catch {
      // The window's next focus or closed session retries instead.
    }
  }

  private stopWaiting() {
    this.pending = false;
    this.watcher?.close();
    this.watcher = undefined;
  }

  private async offer(binary: string, current: string, wanted: string, chosen: boolean): Promise<void> {
    const action = await vscode.window.showInformationMessage(
      `guget ${current}${chosen ? " (guget.binaryPath)" : ""} is older than this extension, ${wanted}. Update it?`,
      "Update",
      "Not Now"
    );
    if (action === "Update") {
      await this.setup.update(binary);
    }
  }

  // Waits for the window that claimed this version, then rescans.
  private async follow(wanted: string, claim: Claim): Promise<boolean> {
    if (claim.done || !isRunning(claim.pid)) {
      return false;
    }
    const deadline = Date.now() + FOLLOW_MS;
    let seen: Claim | undefined = claim;
    while (seen && !seen.done && Date.now() < deadline) {
      await new Promise(resolve => setTimeout(resolve, FOLLOW_INTERVAL_MS));
      seen = await this.readClaim(wanted);
    }
    if (seen && !seen.done) {
      return false;
    }
    await this.onChanged();
    return true;
  }

  // ─── Claims ───

  private claimName(version: string): string {
    return `update-${version}.json`;
  }

  // Creates the claim file, which only one window can do.
  private claim(version: string): Promise<boolean> {
    return createOnce(this.storage, this.claimName(version), JSON.stringify({ pid: process.pid, done: false }));
  }

  private async writeClaim(version: string, claim: Claim): Promise<void> {
    await writeFile(path.join(this.storage, this.claimName(version)), JSON.stringify(claim)).catch(() => undefined);
  }

  private async readClaim(version: string): Promise<Claim | undefined> {
    let text: string;
    try {
      text = await readFile(path.join(this.storage, this.claimName(version)), "utf8");
    } catch {
      return undefined;
    }
    try {
      const claim = JSON.parse(text);
      return { pid: Number(claim.pid), done: claim.done === true };
    } catch {
      // Another window is writing it.
      return { pid: process.pid, done: false };
    }
  }

  // ─── Sessions ───

  // Tells other windows whether this one has guget open.
  sessionsChanged(): Promise<void> {
    this.markerWork = this.markerWork.then(async () => {
      const marker = path.join(this.storage, this.marker);
      try {
        if (openSessions().length > 0) {
          await mkdir(this.storage, { recursive: true });
          await writeFile(marker, "");
        } else {
          await unlink(marker);
        }
      } catch {
        // No marker to remove, or no storage. Replacing a running guget is
        // still safe: self-update moves the old file aside or fails.
      }
    });
    return this.markerWork;
  }

  private async sessionElsewhere(): Promise<boolean> {
    const names = await readdir(this.storage).catch((): string[] => []);
    for (const name of names) {
      const pid = /^session-(\d+)-/.exec(name)?.[1];
      if (!pid || name === this.marker) {
        continue;
      }
      const file = path.join(this.storage, name);
      const modified = await stat(file).then(info => info.mtimeMs, () => undefined);
      if (modified === undefined) {
        continue;
      }
      if (isRunning(Number(pid)) && Date.now() - modified < MARKER_LIFETIME_MS) {
        return true;
      }
      await unlink(file).catch(() => undefined);
    }
    return false;
  }
}

interface Claim {
  // The extension host that made the claim.
  pid: number;
  done: boolean;
}

// guget.checkForUpdates and GUGET_NO_UPDATE_CHECK turn off every update the
// user did not ask for.
function updatesAllowed(): boolean {
  return vscode.workspace.getConfiguration("guget").get<boolean>("checkForUpdates", true) &&
    ["", "0", "false"].includes(process.env.GUGET_NO_UPDATE_CHECK ?? "");
}

function isRunning(pid: number): boolean {
  try {
    process.kill(pid, 0);
    return true;
  } catch (error) {
    // EPERM means the process exists but belongs to someone else.
    return (error as NodeJS.ErrnoException).code === "EPERM";
  }
}
