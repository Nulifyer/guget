import * as path from "path";
import * as vscode from "vscode";
import { FALLBACK_MANIFESTS } from "./detect";
import { enabledEcosystems } from "./gugetBinary";
import { containingFolder } from "./workspaceRoot";

// Files besides project files that hold NuGet versions, such as
// Directory.Packages.props.
const NUGET_SHARED = ["*.props", "*.targets"];

const SAVE = "Save and Open";
const SKIP = "Open Without Saving";

// guget reads and edits the files on disk, so an update made under unsaved
// edits ends in a save conflict. Offers to save the manifests in folder
// first. Reports whether to go on and open guget.
export async function offerToSave(folder: string): Promise<boolean> {
  const ids = enabledEcosystems() ?? Object.keys(FALLBACK_MANIFESTS);
  const globs = ids.flatMap(id => [...(FALLBACK_MANIFESTS[id] ?? []), ...(id === "nuget" ? NUGET_SHARED : [])]);
  // MSBuild also reads the shared files in the folders above.
  const above = (file: string) => ids.includes("nuget") && matchesAny(path.basename(file), NUGET_SHARED) &&
    containingFolder([path.dirname(file)], folder) !== undefined;
  const unsaved = vscode.workspace.textDocuments.filter(document =>
    document.isDirty && document.uri.scheme === "file" &&
    (containingFolder([folder], document.uri.fsPath) !== undefined || above(document.uri.fsPath)) &&
    matchesAny(path.basename(document.uri.fsPath), globs));
  if (unsaved.length === 0) {
    return true;
  }
  const names = unsaved.map(document => path.relative(folder, document.uri.fsPath));
  const action = await vscode.window.showWarningMessage(
    names.length === 1 ? `${names[0]} has unsaved changes.` : `${names.length} project files have unsaved changes.`,
    { modal: true, detail: [...(names.length === 1 ? [] : names), "guget reads and edits the saved files."].join("\n") },
    SAVE, SKIP,
  );
  if (action !== SAVE) {
    return action === SKIP;
  }
  const saved = await Promise.all(unsaved.map(document => document.save()));
  const failed = names.filter((_name, i) => !saved[i]);
  if (failed.length > 0) {
    void vscode.window.showErrorMessage(`guget did not open: could not save ${failed.join(", ")}.`);
    return false;
  }
  return true;
}

// Reports whether name matches one of globs, in which * is the only wildcard.
function matchesAny(name: string, globs: string[]): boolean {
  return globs.some(glob => {
    const pattern = glob.split("*").map(part => part.replace(/[.+?^${}()|[\]\\]/g, "\\$&")).join(".*");
    return new RegExp(`^${pattern}$`, "i").test(name);
  });
}
