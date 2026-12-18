// Notifications from agents in sandboxes. agentctl exec --notify-file
// writes one JSON line per notification the agent's terminal output asks
// for (a bell, OSC 9, 99 or 777, or an OSC 7501 status record saying it
// is blocked on you, which pi and pi-subagents send); this reads them. Nothing here imports
// vscode, so it can be tested on its own.

import { displaySafe } from "./present";

export type NoticeKind = "bell" | "osc9" | "osc99" | "osc777" | "osc7501";

export interface Notice {
  kind: NoticeKind;
  /** Cleaned by agentctl, and again here; empty for a bell. */
  text: string;
}

const KINDS: ReadonlySet<string> = new Set(["bell", "osc9", "osc99", "osc777", "osc7501"]);

/** At most this much text is shown from one notice. */
export const MAX_NOTICE_TEXT = 200;

/**
 * Parses complete lines of a notify file. A line that isn't what agentctl
 * writes is skipped: the file is agentctl's, but its text came from the
 * sandbox.
 */
export function parseNotices(text: string): Notice[] {
  const out: Notice[] = [];
  for (const line of text.split("\n")) {
    if (line.trim() === "") {
      continue;
    }
    let v: unknown;
    try {
      v = JSON.parse(line);
    } catch {
      continue;
    }
    if (typeof v !== "object" || v === null) {
      continue;
    }
    const o = v as Record<string, unknown>;
    if (typeof o.kind !== "string" || !KINDS.has(o.kind) || typeof o.text !== "string") {
      continue;
    }
    out.push({ kind: o.kind as NoticeKind, text: displaySafe(o.text, MAX_NOTICE_TEXT) });
  }
  return out;
}

/**
 * Splits what was read from a notify file into its complete lines and the
 * partial line after them, which waits for the rest.
 */
export function splitComplete(text: string): [complete: string, rest: string] {
  const i = text.lastIndexOf("\n");
  return i < 0 ? ["", text] : [text.slice(0, i + 1), text.slice(i + 1)];
}

/** The message shown for a notice from the agent of a task. */
export function noticeMessage(task: string, sandbox: string, n: Notice): string {
  const who = `${displaySafe(task, 40)} in ${displaySafe(sandbox, 40)}`;
  return n.text ? `${who}: ${n.text}` : `${who} needs you`;
}

/** Lets one notification through per key per interval. */
export class NoticeGate {
  private readonly last = new Map<string, number>();

  constructor(private readonly intervalMs: number) {}

  allow(key: string, now: number): boolean {
    const t = this.last.get(key);
    if (t !== undefined && now - t < this.intervalMs) {
      return false;
    }
    this.last.set(key, now);
    return true;
  }

  forget(key: string): void {
    this.last.delete(key);
  }
}
