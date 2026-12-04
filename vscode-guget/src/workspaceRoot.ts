import { readFile, readdir } from "fs/promises";
import * as path from "path";

// A workspace member (an npm workspace package, a Cargo member, a Go module
// under go.work, a Gradle subproject) only makes sense beside its workspace,
// so guget opens at the workspace root and selects the member with --select.

// Reports whether dir holds a file that makes it a workspace root.
export async function isWorkspaceRoot(dir: string): Promise<boolean> {
  let names: string[];
  try {
    names = await readdir(dir);
  } catch {
    return false;
  }
  const has = (name: string) => names.includes(name);
  if (has("pnpm-workspace.yaml") || has("go.work") || has("settings.gradle") || has("settings.gradle.kts")) {
    return true;
  }
  if (names.some(name => /\.slnx?$/i.test(name))) {
    return true;
  }
  if (has("package.json") && await contains(path.join(dir, "package.json"), text => JSON.parse(text)?.workspaces !== undefined)) {
    return true;
  }
  if (has("Cargo.toml") && await contains(path.join(dir, "Cargo.toml"), text => /^\s*\[workspace\]/m.test(text))) {
    return true;
  }
  return has("pom.xml") && await contains(path.join(dir, "pom.xml"), text => /<modules\b/.test(text));
}

async function contains(file: string, test: (text: string) => boolean): Promise<boolean> {
  try {
    return test(await readFile(file, "utf8"));
  } catch {
    return false;
  }
}

// The folder to open guget in for manifest: the nearest folder from the
// manifest's own up to boundary (a VS Code workspace folder) that is a
// workspace root, else boundary. Without a boundary the search goes to the
// filesystem root and ends at the manifest's folder.
export async function findWorkspaceRoot(manifest: string, boundary?: string): Promise<string> {
  const start = path.dirname(manifest);
  for (let dir = start; ; dir = path.dirname(dir)) {
    if (await isWorkspaceRoot(dir)) {
      return dir;
    }
    if ((boundary && samePath(dir, boundary)) || path.dirname(dir) === dir) {
      return boundary ?? start;
    }
  }
}

// The workspace folder of folders that contains file, the innermost when
// folders nest.
export function containingFolder(folders: readonly string[], file: string): string | undefined {
  let best: string | undefined;
  for (const folder of folders) {
    const rel = path.relative(folder, file);
    const outside = rel === ".." || rel.startsWith(".." + path.sep) || path.isAbsolute(rel);
    if (rel && !outside && (!best || folder.length > best.length)) {
      best = folder;
    }
  }
  return best;
}

function samePath(a: string, b: string): boolean {
  const ra = path.resolve(a);
  const rb = path.resolve(b);
  return process.platform === "win32" || process.platform === "darwin" ? ra.toLowerCase() === rb.toLowerCase() : ra === rb;
}
