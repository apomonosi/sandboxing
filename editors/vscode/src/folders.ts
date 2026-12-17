// Checks for the extra host folders a sandbox gets (scratch space,
// test cases): plain Node, no vscode import, so the unit tests run it.

import * as fs from "node:fs";
import * as path from "node:path";

/** The git repository dir is in, if any: its top directory. */
export function gitRepoOf(dir: string): string | undefined {
  let d = path.resolve(dir);
  for (;;) {
    if (fs.existsSync(path.join(d, ".git"))) {
      return d;
    }
    const up = path.dirname(d);
    if (up === d) {
      return undefined;
    }
    d = up;
  }
}

function inside(child: string, parent: string): boolean {
  const rel = path.relative(parent, child);
  return rel === "" || (!rel.startsWith("..") && !path.isAbsolute(rel));
}

/**
 * Why dir can't be one of a sandbox's data folders, or undefined if it
 * can. agentctl checks its own rules (system directories, ~/.ssh and the
 * like, the mount policy) when it makes the plan; these are the ones that
 * keep review mode's promise:
 *
 *  - no folder overlapping the project: review mode mounts the project
 *    read-only, and a second mount of it, or of a folder around it, would
 *    undo that;
 *  - no writable folder inside a git repository: the sandbox could write
 *    hooks or configuration that your git, and editors running it for
 *    you, would then run.
 */
export function folderProblem(dir: string, project: string | undefined, writable: boolean): string | undefined {
  if (!path.isAbsolute(dir)) {
    return `${dir} isn't an absolute path`;
  }
  if (project && (inside(dir, project) || inside(project, dir))) {
    return `${dir} overlaps the project folder ${project}; pick a folder outside it`;
  }
  if (writable) {
    const repo = gitRepoOf(dir);
    if (repo) {
      return `${dir} is in the git repository ${repo}. A writable folder there would let the sandbox write git hooks and settings your own git runs. Pick a folder outside any repository, or add it read-only`;
    }
  }
  return undefined;
}

/**
 * Files an agent may write that run code when you open them on your
 * machine, though they look like data: ParaView state and Python, shell
 * scripts, macOS launchers. Shown with a warning in a writable data
 * folder; opening them is your call, after reading them.
 */
export const RUNNABLE_EXTENSIONS = [".pvsm", ".py", ".pvpython", ".sh", ".bash", ".zsh", ".command", ".app", ".tool", ".fvx", ".scr"];

export function isRunnable(file: string): boolean {
  return RUNNABLE_EXTENSIONS.includes(path.extname(file).toLowerCase());
}
