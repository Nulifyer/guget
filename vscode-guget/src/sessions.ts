import * as path from "path";
import * as vscode from "vscode";
import { samePath } from "./workspaceRoot";

// What a guget session was opened for.
export interface SessionTarget {
  folder: string;
  // The manifest passed as --select.
  select?: string;
  // The manifest of the project to show when the folder has others too; a
  // session on All Projects or on the folder's only project has none.
  project?: string;
}

const NAME = "guget";

// The name of a session's tab: the folder, or the project it was opened for.
export function sessionName(target: SessionTarget): string {
  const { folder, project } = target;
  let label = path.basename(folder);
  if (project) {
    label = /\.(cs|fs|vb)proj$/i.test(project) ? path.parse(project).name : path.basename(path.dirname(project));
  }
  return label ? `${NAME}: ${label}` : NAME;
}

// The terminals of this window's running guget sessions, oldest first. The
// options they were created with identify them: the user can rename a tab,
// and a restarted extension host still has the options.
export function openSessions(): vscode.Terminal[] {
  return (vscode.window.terminals ?? []).filter(terminal => isSession(terminal) && !terminal.exitStatus);
}

export function isSession(terminal: vscode.Terminal): boolean {
  const name = terminal.creationOptions.name;
  return name === NAME || name?.startsWith(`${NAME}: `) === true;
}

// The open session that shows target. guget cannot be told to select another
// project once it runs, so a project matches only the session opened for it.
// A folder prefers the session on all its projects.
export function findSession(target: SessionTarget): vscode.Terminal | undefined {
  const found = openSessions().filter(terminal => {
    const { cwd, shellArgs } = terminal.creationOptions as vscode.TerminalOptions;
    if (typeof cwd !== "string" || !samePath(cwd, target.folder)) {
      return false;
    }
    if (!target.project) {
      return true;
    }
    const at = Array.isArray(shellArgs) ? shellArgs.indexOf("--select") : -1;
    return at >= 0 && samePath(shellArgs![at + 1], target.project);
  });
  const named = found.filter(terminal => terminal.creationOptions.name === sessionName(target));
  if (!target.project) {
    // A project can have the folder's name, and its session the folder's tab name.
    const whole = named.filter(terminal => !selects(terminal));
    if (whole.length > 0) {
      return whole.at(-1);
    }
  }
  return named.at(-1) ?? found.at(-1);
}

// Reports whether the session was opened with --select.
function selects(terminal: vscode.Terminal): boolean {
  const { shellArgs } = terminal.creationOptions as vscode.TerminalOptions;
  return Array.isArray(shellArgs) && shellArgs.includes("--select");
}
