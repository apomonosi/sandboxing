// Agent terminals: one per task, running the agent's own TUI in the
// task's worktree, and the notifications it sends back through agentctl
// (exec --notify-file).

import * as vscode from "vscode";
import * as path from "node:path";
import * as fs from "node:fs";
import * as fsp from "node:fs/promises";
import { createHash } from "node:crypto";
import { Agentctl } from "./agentctl";
import { NoticeGate, Notice, noticeMessage, parseNotices, splitComplete } from "./alerts";
import { displaySafe } from "./present";
import { readSettings } from "./settings";
import { ChangesListing, Task } from "./types";

/** One terminal per task, running the agent in the task's worktree. */
export class AgentTerminals implements vscode.Disposable {
  private readonly open_ = new Map<string, OpenAgent>();
  private readonly waiting = new Set<string>();
  private readonly gate = new NoticeGate(30_000);
  private readonly subs: vscode.Disposable[];

  constructor(
    private readonly context: vscode.ExtensionContext,
    private readonly onWaitingChanged: () => void,
  ) {
    this.subs = [
      vscode.window.onDidCloseTerminal((t) => {
        for (const [k, v] of this.open_) {
          if (v.terminal === t) {
            this.close(k);
          }
        }
      }),
      // Looking at the agent's terminal answers its call.
      vscode.window.onDidChangeActiveTerminal(() => this.seen()),
      vscode.window.onDidChangeWindowState(() => this.seen()),
    ];
  }

  dispose(): void {
    for (const k of [...this.open_.keys()]) {
      this.close(k);
    }
    vscode.Disposable.from(...this.subs).dispose();
  }

  isWaiting(sandbox: string, task: string): boolean {
    return this.waiting.has(`${sandbox}/${task}`);
  }

  async open(client: Agentctl, listing: ChangesListing, task: Task): Promise<void> {
    const key = `${listing.sandbox}/${task.name}`;
    const existing = this.open_.get(key);
    if (existing) {
      existing.terminal.show();
      return;
    }
    const agent = await this.pickAgent(listing.sandbox);
    if (!agent) {
      return;
    }
    const s = readSettings();
    const command = s.agentCommands[agent];
    const notifyFile = s.agentAlerts !== "off" && (await client.hasFeature("exec-notify-file")) ? await this.notifyFile(key) : undefined;
    const t = vscode.window.createTerminal({
      name: `${agent}: ${displaySafe(task.name, 30)} (${displaySafe(listing.sandbox, 30)})`,
      shellPath: client.bin,
      shellArgs: client.agentTerminalArgs(listing.sandbox, task.worktree, command, notifyFile),
      location: vscode.TerminalLocation.Editor,
      iconPath: new vscode.ThemeIcon("comment-discussion"),
      isTransient: true,
    });
    const entry: OpenAgent = { terminal: t, sandbox: listing.sandbox, task: task.name };
    this.open_.set(key, entry);
    if (notifyFile) {
      entry.watch = new NoticeWatch(notifyFile, (n) => this.notice(key, n));
    }
    t.show();
  }

  /**
   * Types text into a task's agent prompt without pressing Enter, opening
   * the terminal first if need be (and giving the agent a moment to
   * start).
   */
  async type(client: Agentctl, listing: ChangesListing, task: Task, text: string): Promise<void> {
    const key = `${listing.sandbox}/${task.name}`;
    let entry = this.open_.get(key);
    if (!entry) {
      await this.open(client, listing, task);
      entry = this.open_.get(key);
      if (!entry) {
        return;
      }
      await new Promise((r) => setTimeout(r, 3000));
    }
    entry.terminal.show();
    entry.terminal.sendText(text, false);
  }

  /** A fresh, empty notify file for a task's terminal, in the extension's own storage. */
  private async notifyFile(key: string): Promise<string> {
    const dir = path.join(this.context.globalStorageUri.fsPath, "notify");
    await fsp.mkdir(dir, { recursive: true, mode: 0o700 });
    const name = createHash("sha256").update(key).digest("hex").slice(0, 32) + ".jsonl";
    const file = path.join(dir, name);
    await fsp.writeFile(file, "", { mode: 0o600 });
    return file;
  }

  private notice(key: string, n: Notice): void {
    const entry = this.open_.get(key);
    const setting = readSettings().agentAlerts;
    if (!entry || setting === "off" || (setting === "messages" && n.kind === "bell")) {
      return;
    }
    if (this.looking(entry)) {
      return;
    }
    if (!this.waiting.has(key)) {
      this.waiting.add(key);
      this.onWaitingChanged();
    }
    if (!this.gate.allow(key, Date.now())) {
      return;
    }
    void vscode.window.showInformationMessage(noticeMessage(entry.task, entry.sandbox, n), "Show Agent").then((pick) => {
      if (pick) {
        entry.terminal.show();
      }
    });
  }

  /** Whether you're looking at this agent's terminal right now. */
  private looking(entry: OpenAgent): boolean {
    return vscode.window.state.focused && vscode.window.activeTerminal === entry.terminal;
  }

  private seen(): void {
    let changed = false;
    for (const [k, v] of this.open_) {
      if (this.waiting.has(k) && this.looking(v)) {
        this.waiting.delete(k);
        this.gate.forget(k);
        changed = true;
      }
    }
    if (changed) {
      this.onWaitingChanged();
    }
  }

  private close(key: string): void {
    const entry = this.open_.get(key);
    this.open_.delete(key);
    entry?.watch?.dispose();
    this.gate.forget(key);
    if (this.waiting.delete(key)) {
      this.onWaitingChanged();
    }
  }

  /** Which agent runs in a sandbox: asked once, then remembered. */
  private async pickAgent(sandbox: string): Promise<string | undefined> {
    const agents = Object.keys(readSettings().agentCommands);
    const key = `agent:${sandbox}`;
    const remembered = this.context.workspaceState.get<string>(key);
    if (remembered && agents.includes(remembered)) {
      return remembered;
    }
    const picked = await vscode.window.showQuickPick(agents, {
      title: `Which agent runs in ${displaySafe(sandbox)}?`,
      placeHolder: "The command for each is in the agentctl.agentCommands setting",
    });
    if (picked) {
      await this.context.workspaceState.update(key, picked);
    }
    return picked;
  }
}

interface OpenAgent {
  terminal: vscode.Terminal;
  sandbox: string;
  task: string;
  watch?: NoticeWatch;
}

/**
 * Follows a notify file that agentctl appends to, reading what's new each
 * time it changes. Once everything in it has been read and it has grown
 * past a few KiB, it is emptied, so it never reaches the size at which
 * agentctl stops writing.
 */
class NoticeWatch implements vscode.Disposable {
  private offset = 0;
  private partial = "";
  private reading = false;
  private again = false;
  private readonly listener = (): void => void this.read();

  constructor(
    private readonly file: string,
    private readonly onNotice: (n: Notice) => void,
  ) {
    fs.watchFile(file, { interval: 1000, persistent: false }, this.listener);
  }

  dispose(): void {
    fs.unwatchFile(this.file, this.listener);
    void fsp.rm(this.file, { force: true });
  }

  private async read(): Promise<void> {
    if (this.reading) {
      this.again = true;
      return;
    }
    this.reading = true;
    try {
      do {
        this.again = false;
        await this.readOnce();
      } while (this.again);
    } finally {
      this.reading = false;
    }
  }

  private async readOnce(): Promise<void> {
    let fh: fsp.FileHandle;
    try {
      fh = await fsp.open(this.file, "r");
    } catch {
      return;
    }
    try {
      const { size } = await fh.stat();
      if (size < this.offset) {
        this.offset = 0; // emptied: start over
        this.partial = "";
      }
      const len = Math.min(size - this.offset, 64 * 1024);
      if (len <= 0) {
        return;
      }
      const buf = Buffer.alloc(len);
      const { bytesRead } = await fh.read(buf, 0, len, this.offset);
      this.offset += bytesRead;
      const [complete, rest] = splitComplete(this.partial + buf.subarray(0, bytesRead).toString("utf8"));
      this.partial = rest.length > 4096 ? "" : rest;
      for (const n of parseNotices(complete)) {
        this.onNotice(n);
      }
      if (this.offset < size) {
        this.again = true;
      } else if (this.offset > 16 * 1024 && this.partial === "") {
        await fsp.truncate(this.file, 0).catch(() => undefined);
        this.offset = 0;
      }
    } finally {
      await fh.close();
    }
  }
}
