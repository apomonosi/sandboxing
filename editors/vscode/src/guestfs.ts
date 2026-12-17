// Helpers for the Sandbox Files view that don't need vscode, so the unit
// tests run them under plain Node. Every name and path here came from the
// sandbox: they're data, shown with displaySafe and never passed to a
// shell.

import { GuestEntry, GuestFileType, Instance, ChangesListing } from "./types";

/** The URI scheme of a file inside a sandbox: agentctl-sandbox://<sandbox>/<path>. */
export const SANDBOX_SCHEME = "agentctl-sandbox";

/** The guest path a review sandbox's project is mounted at, read-only. */
export const REVIEW_MOUNT = "/mnt/agentctl/review";

/** The most entries one folder shows; the rest are summed up in one line. */
export const MAX_ENTRIES = 2000;

/** dir joined with one entry name, both from the sandbox. */
export function joinGuest(dir: string, name: string): string {
  return dir === "/" ? `/${name}` : `${dir.replace(/\/+$/, "")}/${name}`;
}

export function isDirType(t: GuestFileType | undefined): boolean {
  return t === "dir" || t === "link-dir";
}

/** Folders first, then by name, ignoring case. */
export function sortEntries(entries: readonly GuestEntry[]): GuestEntry[] {
  return [...entries].sort((a, b) => {
    const da = isDirType(a.type) ? 0 : 1;
    const db = isDirType(b.type) ? 0 : 1;
    if (da !== db) {
      return da - db;
    }
    const la = a.name.toLowerCase();
    const lb = b.name.toLowerCase();
    return la < lb ? -1 : la > lb ? 1 : a.name < b.name ? -1 : a.name > b.name ? 1 : 0;
  });
}

export type GuestErrorKind = "notFound" | "notDir" | "isDir" | "exists" | "notRunning";

/** What an agentctl files error means, from its message. */
export function guestErrorKind(message: string): GuestErrorKind | undefined {
  if (/doesn't exist/.test(message)) {
    return "notFound";
  }
  if (/isn't a folder/.test(message)) {
    return "notDir";
  }
  if (/is a folder|isn't a file/.test(message)) {
    return "isDir";
  }
  if (/already exists/.test(message)) {
    return "exists";
  }
  if (/not running|isn't running|no such instance|not found/i.test(message)) {
    return "notRunning";
  }
  return undefined;
}

/** A folder the view starts from, under a sandbox. */
export interface FilesRoot {
  sandbox: string;
  label: string;
  /** Absolute, or "~" until the sandbox says where its home is. */
  path: string;
  description?: string;
  icon: string;
  tooltip: string;
}

/**
 * The folders to start from in each running sandbox: each review task's
 * worktree, each folder from the host except the review project's
 * read-only mount (its clone is what the tasks work on), and the sandbox
 * user's home.
 */
export function filesRoots(instances: readonly Instance[], listings: readonly ChangesListing[], reviewMount: string): Map<string, FilesRoot[]> {
  const out = new Map<string, FilesRoot[]>();
  for (const inst of instances) {
    if (inst.status !== "running") {
      continue;
    }
    const roots: FilesRoot[] = [];
    const listing = listings.find((l) => l.sandbox === inst.name);
    for (const t of listing?.tasks ?? []) {
      if (t.worktree.startsWith("/")) {
        roots.push({
          sandbox: inst.name,
          label: `Task: ${t.name}`,
          path: t.worktree,
          description: `agent/${t.name}`,
          icon: "git-branch",
          tooltip: `The worktree of task ${t.name} (branch agent/${t.name}) in ${inst.name}`,
        });
      }
    }
    for (const m of inst.mounts) {
      if (m.guest_path === reviewMount || !m.guest_path.startsWith("/")) {
        continue;
      }
      roots.push({
        sandbox: inst.name,
        label: m.guest_path,
        path: m.guest_path,
        description: m.writable ? "from the host, writable" : "from the host, read-only",
        icon: m.writable ? "folder-opened" : "lock",
        tooltip: `${m.host_path} on this machine, at ${m.guest_path} in ${inst.name}`,
      });
    }
    roots.push({ sandbox: inst.name, label: "Home", path: "~", icon: "home", tooltip: `The sandbox user's home folder in ${inst.name}` });
    out.set(inst.name, roots);
  }
  return out;
}

/** Search is case-sensitive only when the text has an upper-case letter. */
export function smartCase(text: string): boolean {
  return text === text.toLowerCase();
}
