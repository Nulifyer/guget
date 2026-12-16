import { readFile, readdir } from "fs/promises";
import * as path from "path";

// A workspace member (an npm workspace package, a Cargo member, a Go module
// under go.work, a Gradle subproject) only makes sense beside its workspace,
// so guget opens at the workspace root and selects the member with --select.

interface RootRule {
  // The manifests the rule applies to.
  manifest: RegExp;
  // Reports whether dir, which holds names, is a workspace root.
  isRoot(dir: string, names: string[]): boolean | Promise<boolean>;
  // Take the highest root rather than the nearest one. An inner Maven
  // aggregator inherits versions from the ones above it.
  highest?: boolean;
}

// Each ecosystem has its own roots. A solution says nothing about the npm
// workspace a package.json below it belongs to.
const ROOT_RULES: RootRule[] = [
  {
    manifest: /^(.*\.(cs|fs|vb)proj|libman\.json)$/i,
    isRoot: (_dir, names) => names.some(name => /\.slnx?$/i.test(name)),
  },
  {
    manifest: /^(package\.json|pnpm-workspace\.yaml)$/,
    isRoot: (dir, names) => names.includes("pnpm-workspace.yaml") ||
      contains(dir, names, "package.json", text => JSON.parse(text)?.workspaces !== undefined),
  },
  { manifest: /^go\.(mod|work)$/, isRoot: (_dir, names) => names.includes("go.work") },
  {
    manifest: /^Cargo\.toml$/,
    isRoot: (dir, names) => contains(dir, names, "Cargo.toml", text => /^\s*\[\s*workspace\s*[\].]/m.test(text)),
  },
  {
    manifest: /^(pyproject\.toml|.*requirements.*\.(txt|in))$/,
    isRoot: (dir, names) =>
      contains(dir, names, "pyproject.toml", text => /^\s*\[\s*tool\s*\.\s*uv\s*\.\s*workspace\s*\]/m.test(text)),
  },
  {
    manifest: /^pom\.xml$/,
    isRoot: (dir, names) => contains(dir, names, "pom.xml", text => /<modules\b/.test(text)),
    highest: true,
  },
  {
    manifest: /^((build|settings)\.gradle(\.kts)?|libs\.versions\.toml|gradle\.(properties|lockfile))$/,
    isRoot: (_dir, names) => names.includes("settings.gradle") || names.includes("settings.gradle.kts"),
  },
];

async function contains(dir: string, names: string[], name: string, test: (text: string) => boolean): Promise<boolean> {
  if (!names.includes(name)) {
    return false;
  }
  try {
    return test(await readFile(path.join(dir, name), "utf8"));
  } catch {
    return false;
  }
}

// The folder to open guget in for manifest: the workspace root of the
// manifest's ecosystem between the manifest's folder and boundary (a VS Code
// workspace folder), else boundary. Without a boundary the search goes to the
// filesystem root and ends at the manifest's folder.
export async function findWorkspaceRoot(manifest: string, boundary?: string): Promise<string> {
  const start = path.dirname(manifest);
  const rule = ROOT_RULES.find(candidate => candidate.manifest.test(path.basename(manifest)));
  let found: string | undefined;
  for (let dir = start; rule; dir = path.dirname(dir)) {
    const names = await readdir(dir).catch((): string[] => []);
    if (await rule.isRoot(dir, names)) {
      found = dir;
      if (!rule.highest) {
        break;
      }
    }
    if ((boundary && samePath(dir, boundary)) || path.dirname(dir) === dir) {
      break;
    }
  }
  return found ?? boundary ?? start;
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

export function samePath(a: string, b: string): boolean {
  const ra = path.resolve(a);
  const rb = path.resolve(b);
  return process.platform === "win32" || process.platform === "darwin" ? ra.toLowerCase() === rb.toLowerCase() : ra === rb;
}
