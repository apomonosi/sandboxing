// Review notes: what you write on lines of a task's changes, handed to
// the task's agent as a Markdown file in the sandbox. Nothing here
// imports vscode, so it can be tested on its own.

import { displaySafe } from "./present";

/** Which version of the file a note's line numbers refer to. */
export type NoteSide = "tip" | "worktree";

export interface ReviewNote {
  path: string;
  /** 1-based, inclusive. */
  startLine: number;
  endLine: number;
  side: NoteSide;
  /** The text of the first line, as you saw it. */
  quote?: string;
  text: string;
}

export interface NoteTarget {
  sandbox: string;
  task: string;
  /** Relative to the task's worktree. */
  path: string;
  side: NoteSide;
}

/** Where a note on a document belongs, if it can have one. */
export function noteTarget(
  uri: { scheme: string; authority: string; path: string; query: string },
  reviewScheme: string,
  sandboxScheme: string,
  listings: readonly { sandbox: string; tasks: readonly { name: string; worktree: string }[] }[],
): NoteTarget | undefined {
  if (uri.scheme === reviewScheme) {
    const q = new URLSearchParams(uri.query);
    const sandbox = q.get("sandbox") ?? "";
    const task = q.get("task") ?? "";
    const path = q.get("path") ?? "";
    const from = q.get("from");
    if (!sandbox || !task || !path || (from !== "tip" && from !== "worktree")) {
      return undefined; // the base side is what the agent started from
    }
    return { sandbox, task, path, side: from };
  }
  if (uri.scheme === sandboxScheme) {
    const l = listings.find((x) => x.sandbox === uri.authority);
    for (const t of l?.tasks ?? []) {
      const root = t.worktree.replace(/\/+$/, "") + "/";
      if (uri.path.startsWith(root) && uri.path.length > root.length) {
        return { sandbox: uri.authority, task: t.name, path: uri.path.slice(root.length), side: "worktree" };
      }
    }
  }
  return undefined;
}

/** The notes file for a task, in the sandbox user's home. */
export function notesFile(task: string): string {
  return `~/.agentctl/review-notes-${task.replace(/[^A-Za-z0-9._-]/g, "_")}.md`;
}

/** What is typed into the agent's prompt: one line, not sent. */
export function notesPrompt(task: string, count: number): string {
  const what = count === 1 ? "a review note" : `${count} review notes`;
  return `I left ${what} on your changes in ${notesFile(task)}. Please read it and address each one.`;
}

/**
 * The notes as Markdown, ordered by file and line. Note text is yours; a
 * quoted line came from the sandbox, so it is cleaned and fenced.
 */
export function notesMarkdown(task: string, notes: readonly ReviewNote[]): string {
  const sorted = [...notes].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : a.startLine - b.startLine));
  const out = [
    `# Review notes on task ${task}`,
    "",
    "Notes from the person reviewing your work, each on a line of a file in",
    "this task's worktree. Lines marked (committed) are numbered as in your",
    "latest commit; (working tree) as in the file now. Address each note,",
    "then commit. If you disagree with one, say why instead.",
  ];
  for (const n of sorted) {
    const lines = n.endLine > n.startLine ? `${n.startLine}-${n.endLine}` : `${n.startLine}`;
    out.push("", `## ${n.path}:${lines} (${n.side === "tip" ? "committed" : "working tree"})`, "");
    if (n.quote && n.quote.trim() !== "") {
      out.push("```", displaySafe(n.quote, 200).replace(/`/g, "'"), "```", "");
    }
    out.push(n.text.trim());
  }
  return out.join("\n") + "\n";
}
