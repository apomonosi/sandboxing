import * as vscode from "vscode";
import { displaySafe } from "./present";
import { NoteTarget, noteTarget, ReviewNote } from "./notes";
import { ChangesListing } from "./types";

export const NOTES_CONTROLLER = "agentctl.reviewNotes";

/** One note you wrote. Its body is your own text, shown as plain text. */
class Note implements vscode.Comment {
  readonly mode = vscode.CommentMode.Preview;
  readonly author = { name: "You" };
  readonly contextValue = "agentctl.note";
  body: string;

  constructor(
    text: string,
    readonly thread: vscode.CommentThread,
  ) {
    this.body = text;
  }
}

/**
 * Notes on the lines of a task's changes: on the right side of a diff
 * (committed or working-tree version) or on a file of a task's worktree
 * opened from Sandbox Files. They stay in this window until sent.
 */
export class ReviewNotes implements vscode.Disposable {
  private readonly controller: vscode.CommentController;
  private readonly threads = new Set<vscode.CommentThread>();

  constructor(
    private readonly listings: () => ChangesListing[],
    private readonly reviewScheme: string,
    private readonly sandboxScheme: string,
  ) {
    this.controller = vscode.comments.createCommentController(NOTES_CONTROLLER, "Notes for the agent");
    this.controller.options = { prompt: "Note for the agent…", placeHolder: "What should the agent change here?" };
    this.controller.commentingRangeProvider = {
      provideCommentingRanges: (doc) => (this.target(doc.uri) ? [new vscode.Range(0, 0, Math.max(0, doc.lineCount - 1), 0)] : []),
    };
  }

  dispose(): void {
    this.controller.dispose();
  }

  target(uri: vscode.Uri): NoteTarget | undefined {
    return noteTarget(
      uri,
      this.reviewScheme,
      this.sandboxScheme,
      this.listings().map((l) => ({ sandbox: l.sandbox, tasks: l.tasks })),
    );
  }

  add(reply: vscode.CommentReply): void {
    const text = reply.text.trim();
    if (!text) {
      return;
    }
    const t = reply.thread;
    t.comments = [...t.comments, new Note(text, t)];
    t.label = "Note for the agent";
    t.contextValue = "agentctl.notes";
    t.collapsibleState = vscode.CommentThreadCollapsibleState.Expanded;
    this.threads.add(t);
  }

  deleteNote(c: unknown): void {
    if (!(c instanceof Note)) {
      return;
    }
    const t = c.thread;
    t.comments = t.comments.filter((x) => x !== c);
    if (t.comments.length === 0) {
      this.deleteThread(t);
    }
  }

  deleteThread(t: vscode.CommentThread): void {
    this.threads.delete(t);
    t.dispose();
  }

  /** The task a thread's notes are on. */
  threadTarget(t: vscode.CommentThread): NoteTarget | undefined {
    return this.target(t.uri);
  }

  count(sandbox: string, task: string): number {
    return this.collect(sandbox, task).notes.length;
  }

  /** Every note on a task, with the threads they're in. */
  collect(sandbox: string, task: string): { notes: ReviewNote[]; threads: vscode.CommentThread[] } {
    const notes: ReviewNote[] = [];
    const threads: vscode.CommentThread[] = [];
    for (const t of this.threads) {
      const where = this.target(t.uri);
      if (!where || where.sandbox !== sandbox || where.task !== task || t.comments.length === 0) {
        continue;
      }
      threads.push(t);
      const start = t.range ? t.range.start.line : 0;
      const end = t.range ? t.range.end.line : start;
      const doc = vscode.workspace.textDocuments.find((d) => d.uri.toString() === t.uri.toString());
      const quote = doc && start < doc.lineCount ? displaySafe(doc.lineAt(start).text, 200) : undefined;
      const text = t.comments.map((c) => (typeof c.body === "string" ? c.body : c.body.value)).join("\n\n");
      notes.push({ path: where.path, startLine: start + 1, endLine: end + 1, side: where.side, quote, text });
    }
    return { notes, threads };
  }
}
