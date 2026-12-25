import { execFile } from "child_process";
import * as path from "path";
import { samePath } from "./workspaceRoot";

// What `guget detect --format json` reports for one ecosystem.
export interface DetectedEcosystem {
  ecosystem: string;
  projects: number;
  tools: string[];
  features: string[];
  // The ecosystem's manifest file names, as globs ("*.csproj"). Empty from
  // a guget release that predates the field.
  manifests: string[];
}

export interface Detection {
  ecosystems: DetectedEcosystem[];
  // The base names of the manifests of the projects found.
  projectFiles: string[];
  // The absolute paths of those manifests.
  projectPaths: string[];
  // Whether this guget reports manifest names, which came with --select.
  reportsManifests: boolean;
  // The manifest names and globs of every ecosystem this guget opens,
  // found in the workspace or not; undefined from a release without them.
  supportedManifests?: string[];
}

// Each ecosystem's manifests, as guget reports them, for use until detect
// answers or when the guget release is older than its manifest lists.
export const FALLBACK_MANIFESTS: Record<string, string[]> = {
  nuget: ["*.csproj", "*.fsproj", "*.vbproj"],
  npm: ["package.json", "pnpm-workspace.yaml"],
  libman: ["libman.json"],
  go: ["go.mod", "go.work"],
  cargo: ["Cargo.toml"],
  pypi: ["pyproject.toml", "requirements*.txt", "*requirements.txt", "requirements*.in", "*requirements.in"],
  maven: [
    "pom.xml", "build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts",
    "libs.versions.toml", "gradle.properties", "gradle.lockfile",
  ],
};

// Manifests that describe a workspace rather than a project, so detect never
// lists them as projects. Opening guget from one shows All Projects.
const WORKSPACE_MANIFESTS = [
  "pnpm-workspace.yaml", "go.work", "settings.gradle", "settings.gradle.kts", "libs.versions.toml", "gradle.properties", "gradle.lockfile",
];

export function isWorkspaceManifest(manifest: string): boolean {
  return WORKSPACE_MANIFESTS.includes(path.basename(manifest));
}

// Reports whether guget, opened on the folder detection describes, can show
// what manifest declares.
export function listsManifest(detection: Detection, manifest: string): boolean {
  return isWorkspaceManifest(manifest) ||
    detection.projectPaths.some(project => samePath(project, manifest));
}

// Directories of installed or built packages. Their manifests never change
// what the workspace declares.
export const EXCLUDED_DIRS = ["node_modules", "vendor", "target", ".venv", "build"];

// The exclude pattern for findFiles.
export const EXCLUDE_GLOB = `**/{${EXCLUDED_DIRS.join(",")}}/**`;

// The manifests that can change what detect reports. Watchers use it to
// rescan; events under EXCLUDED_DIRS are ignored by the caller.
export const MANIFEST_GLOB = manifestGlob(Object.values(FALLBACK_MANIFESTS).flat());

// A findFiles pattern for manifest names and globs at any depth.
export function manifestGlob(manifests: string[]): string {
  return `**/{${[...new Set(manifests)].join(",")}}`;
}

// Reports whether relativePath, a path inside a workspace folder, lies under
// one of EXCLUDED_DIRS. The folder's own location does not count.
export function isExcludedPath(relativePath: string): boolean {
  return relativePath.split(/[\\/]/).slice(0, -1).some(segment => EXCLUDED_DIRS.includes(segment));
}

// The values of the guget:manifestNames and guget:manifestExtensions context
// keys: exact file names, and the extensions of "*.ext" globs. Other globs
// ("requirements*.txt") have no when-clause form; the projects found stand
// in for them by name.
export interface ManifestContext {
  names: string[];
  extensions: string[];
}

export function manifestContext(globs: Iterable<string>, projectFiles: Iterable<string> = []): ManifestContext {
  const names = new Set<string>();
  const extensions = new Set<string>();
  for (const glob of globs) {
    const extension = /^\*(\.[^*?[\]]+)$/.exec(glob);
    if (extension) {
      extensions.add(extension[1]);
    } else if (!/[*?[]/.test(glob)) {
      names.add(glob);
    }
  }
  for (const name of projectFiles) {
    if (!extensions.has(path.extname(name))) {
      names.add(name);
    }
  }
  return { names: [...names].sort(), extensions: [...extensions].sort() };
}

// The manifests of ecosystems the TUI can open. NuGet is among them unless
// it is known to be turned off: every guget release opens .NET projects.
// enabled is the guget.ecosystems setting, undefined when empty.
export function tuiManifestContext(detection: Detection | undefined, enabled?: readonly string[]): ManifestContext {
  if (!detection) {
    const ids = enabled ?? Object.keys(FALLBACK_MANIFESTS);
    return manifestContext(ids.flatMap(id => FALLBACK_MANIFESTS[id] ?? []));
  }
  const tui = new Set(withFeature(detection, "tui"));
  if (nugetEnabled(detection, enabled)) {
    tui.add("nuget");
  }
  const globs: string[] = [];
  for (const id of tui) {
    const reported = detection.ecosystems.find(e => e.ecosystem === id)?.manifests ?? [];
    globs.push(...(reported.length > 0 ? reported : FALLBACK_MANIFESTS[id] ?? []));
  }
  return manifestContext(globs, detection.projectFiles);
}

// Reports whether NuGet may be on: guget.ecosystems names it or is empty,
// and guget's own manifest list, when it reports one, includes .NET projects.
export function nugetEnabled(detection: Detection | undefined, enabled?: readonly string[]): boolean {
  if (enabled && !enabled.includes("nuget")) {
    return false;
  }
  return !detection?.supportedManifests || detection.supportedManifests.includes("*.csproj");
}

const DETECT_TIMEOUT_MS = 10_000;

// Runs `guget detect` for folder. It reads files only, with no network access
// or package managers. Returns undefined when the binary cannot answer, such
// as a guget release older than the detect command; callers fall back. env
// replaces the inherited environment when given.
export function detectEcosystems(binary: string, folder: string, env?: NodeJS.ProcessEnv): Promise<Detection | undefined> {
  return new Promise(resolve => {
    execFile(
      binary,
      ["detect", "--project", folder, "--format", "json"],
      { timeout: DETECT_TIMEOUT_MS, windowsHide: true, maxBuffer: 16 * 1024 * 1024, ...(env ? { env } : {}) },
      (error, stdout) => {
        if (error) {
          resolve(undefined);
          return;
        }
        resolve(parseDetection(stdout, folder));
      }
    );
  });
}

const strings = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : [];

export function parseDetection(stdout: string, folder: string): Detection | undefined {
  try {
    const doc = JSON.parse(stdout);
    if (doc?.command !== "detect" || !Array.isArray(doc.ecosystems)) {
      return undefined;
    }
    const ecosystems: DetectedEcosystem[] = doc.ecosystems
      .filter((e: any) => typeof e?.ecosystem === "string")
      .map((e: any) => ({
        ecosystem: e.ecosystem,
        projects: typeof e.projects === "number" ? e.projects : 0,
        tools: strings(e.tools),
        features: strings(e.features),
        manifests: strings(e.manifests),
      }));
    const projects: any[] = Array.isArray(doc.projects) ? doc.projects : [];
    const relativePaths = strings(projects.map(p => p?.projectPath));
    const projectFiles = relativePaths.filter(p => !isExcludedPath(p)).map(p => path.basename(p));
    const supportedManifests = Array.isArray(doc.manifestNames) || Array.isArray(doc.manifestPatterns)
      ? [...strings(doc.manifestNames), ...strings(doc.manifestPatterns)]
      : undefined;
    return {
      ecosystems,
      projectFiles: [...new Set(projectFiles)],
      projectPaths: relativePaths.map(p => path.resolve(folder, p)),
      reportsManifests: Array.isArray(doc.manifestNames),
      supportedManifests,
    };
  } catch {
    return undefined;
  }
}

// Merges detections of several workspace folders.
export function mergeDetections(detections: Detection[]): Detection {
  const byId = new Map<string, DetectedEcosystem>();
  const projectFiles = new Set<string>();
  for (const detection of detections) {
    detection.projectFiles.forEach(name => projectFiles.add(name));
    for (const e of detection.ecosystems) {
      const seen = byId.get(e.ecosystem);
      if (!seen) {
        byId.set(e.ecosystem, { ...e, tools: [...e.tools], features: [...e.features], manifests: [...e.manifests] });
        continue;
      }
      seen.projects += e.projects;
      seen.tools = [...new Set([...seen.tools, ...e.tools])];
      seen.features = [...new Set([...seen.features, ...e.features])];
      seen.manifests = [...new Set([...seen.manifests, ...e.manifests])];
    }
  }
  const supported = detections.every(d => d.supportedManifests)
    ? [...new Set(detections.flatMap(d => d.supportedManifests ?? []))]
    : undefined;
  return {
    ecosystems: [...byId.values()],
    projectFiles: [...projectFiles],
    projectPaths: detections.flatMap(detection => detection.projectPaths),
    reportsManifests: detections.length > 0 && detections.every(d => d.reportsManifests),
    supportedManifests: detections.length > 0 ? supported : undefined,
  };
}

// Ecosystems whose given feature this guget supports, such as "tui".
export function withFeature(detection: Detection, feature: string): string[] {
  return detection.ecosystems.filter(e => e.features.includes(feature)).map(e => e.ecosystem);
}

const DISPLAY_NAMES: Record<string, string> = {
  nuget: "NuGet",
  npm: "npm",
  libman: "LibMan",
  go: "Go",
  cargo: "Cargo",
  pypi: "Python",
  maven: "Maven/Gradle",
};

export function displayName(ecosystem: string): string {
  return DISPLAY_NAMES[ecosystem] ?? ecosystem;
}
