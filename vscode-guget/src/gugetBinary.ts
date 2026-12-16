import * as vscode from "vscode";
import { execFile } from "child_process";
import { access, constants, stat } from "fs/promises";
import * as path from "path";

const BINARY_NAME = process.platform === "win32" ? "guget.exe" : "guget";

// Finds guget without reporting anything. An invalid guget.binaryPath finds
// none, so a launch never falls back to another guget.
export async function resolveGugetBinary(): Promise<string | undefined> {
  // 1. Explicit setting takes priority
  const configured = configuredBinaryPath();

  if (configured) {
    return path.isAbsolute(configured) && await isExecutable(configured) ? configured : undefined;
  }

  // 2. Well-known install locations (match .scripts/install.ps1 and .scripts/install.sh)
  for (const candidate of wellKnownPaths()) {
    if (await isExecutable(candidate)) {
      return candidate;
    }
  }

  // 3. PATH lookup
  const fromPath = await findOnPath(BINARY_NAME);
  return fromPath && await isExecutable(fromPath) ? fromPath : undefined;
}

function wellKnownPaths(): string[] {
  const paths: string[] = [];
  if (process.platform === "win32") {
    const localAppData = process.env.LOCALAPPDATA;
    if (localAppData) {
      paths.push(path.join(localAppData, "Programs", "guget", "guget.exe"));
    }
  } else {
    paths.push("/usr/local/bin/guget");
    const home = process.env.HOME;
    if (home) {
      paths.push(path.join(home, ".local", "bin", "guget"));
    }
  }
  return paths;
}

async function isExecutable(filePath: string): Promise<boolean> {
  try {
    if (!(await stat(filePath)).isFile()) {
      return false;
    }
    await access(filePath, constants.X_OK);
    return true;
  } catch {
    return false;
  }
}

function findOnPath(name: string): Promise<string | undefined> {
  // Plain `where name` also looks in the current folder, which can be the
  // workspace; $PATH: limits it to PATH.
  const [cmd, pattern] = process.platform === "win32" ? ["where", `$PATH:${name}`] : ["which", name];
  return new Promise((resolve) => {
    execFile(cmd, [pattern], { windowsHide: true }, (err, stdout) => {
      if (err || !stdout.trim()) {
        resolve(undefined);
      } else {
        resolve(stdout.trim().split(/\r?\n/)[0]);
      }
    });
  });
}

// The guget.binaryPath setting, empty when unset.
export function configuredBinaryPath(): string {
  return vscode.workspace.getConfiguration("guget").get<string>("binaryPath", "");
}

// Ecosystem ids guget.ecosystems may name; guget validates them.
export const ECOSYSTEM_IDS = ["nuget", "npm", "libman", "go", "cargo", "pypi", "maven"];

// The ecosystems enabled by guget.ecosystems, or undefined when the setting
// is empty and guget's own setting applies.
export function enabledEcosystems(): string[] | undefined {
  const value = vscode.workspace.getConfiguration("guget").get<unknown>("ecosystems", []);
  const ids = Array.isArray(value)
    ? [...new Set(value.filter((id): id is string => typeof id === "string").map(id => id.trim().toLowerCase()).filter(id => id !== ""))]
    : [];
  return ids.length > 0 ? ids : undefined;
}

// Environment variables the extension sets for every guget process it
// starts, or undefined when it sets none.
export function gugetEnvOverrides(): Record<string, string> | undefined {
  const ecosystems = enabledEcosystems();
  return ecosystems ? { GUGET_ECOSYSTEMS: ecosystems.join(",") } : undefined;
}

// The full environment for a guget child process, or undefined to inherit
// the extension host's environment unchanged.
export function gugetEnvironment(): NodeJS.ProcessEnv | undefined {
  const overrides = gugetEnvOverrides();
  return overrides ? { ...process.env, ...overrides } : undefined;
}

// Runs binary with args and returns its stdout, or undefined when it fails.
export function execText(binary: string, args: string[], timeout: number): Promise<string | undefined> {
  return new Promise(resolve => {
    execFile(binary, args, { timeout, windowsHide: true, env: gugetEnvironment() ?? process.env }, (error, stdout) => {
      resolve(error ? undefined : String(stdout));
    });
  });
}
