# Project records

These files hold this project's agreed goal, decisions, status, checks, task ledgers, and upkeep list. Each one exists only once the project needs it. Git tracks them, and git history holds the past.

Read the ones that exist, in this order, and stop once you have what the work needs:

1. `PLAN.md`: goal, scope, boundaries, and phases.
2. `DECISIONS.md`: choices later work must keep, and choices already rejected.
3. `STATUS.md`: verified state, active tasks, and the next action. `Phase: definition` there means the plan is still being agreed.
4. `TESTING.md`: how to prove a change works.
5. `UPKEEP.md`: what to recheck over time that package tools miss.
6. Only the ledgers in `work/` for your task.

Before changing an area, search these files for it, for example `grep -ri sqlite .agents`.

## Maintenance rules

- Each fact lives in one file. A project file names a task in one line and links its ledger in `work/`; the ledger holds the task's goal, checks, state, and local decisions. `STATUS.md` lists each open ledger under `## Active tasks`, one line each: link, owner, status.
- Edit in place: replace stale lines, and never add a section per date, session, or release.
- A ledger keeps its template's sections in order, and its `Status:` is exactly `active`, `blocked`, `complete`, or `dropped`. When it closes, its lasting decisions move to `DECISIONS.md` and it moves to `archive/`.
- One line per decision: `- YYYY-MM-DD-slug: choice; reason (rejected: X). Evidence: commit or path. Revisit when: condition.` The rejected and revisit parts are optional. Move a replaced decision to Superseded decisions as one line instead of deleting it.
- A line saying "Not decided; see <section>" marks a question still open; "None." means nothing applies.
- In `UPKEEP.md`, `Version` is what is in use. A newer version found but not taken goes in `Note` as `behind: <version>`.
- Exact results go in evidence files under `work/<task>/`, not in these files.
- Keep user-added sections.
- Commit, merge, or push only when the user asked for it.
