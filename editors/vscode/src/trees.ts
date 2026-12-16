import * as vscode from "vscode";
import { Agentctl } from "./agentctl";
import { displaySafe, instanceDescription, instanceTooltip, orderFiles, taskSummary } from "./present";
import { ChangesListing, Commit, FileChange, Instance, Task } from "./types";

export type Node =
  | { kind: "sandbox"; inst: Instance }
  | { kind: "message"; text: string; icon: string }
  | { kind: "reviewSandbox"; inst: Instance; listing?: ChangesListing; error?: string }
  | { kind: "task"; listing: ChangesListing; task: Task }
  | { kind: "group"; listing: ChangesListing; task: Task; group: "commits" | "files" | "uncommitted" }
  | { kind: "commit"; commit: Commit }
  | { kind: "file"; listing: ChangesListing; task: Task; file: FileChange; uncommitted: boolean };

/** Builds a Node's TreeItem: shared by both views. */
function toItem(n: Node): vscode.TreeItem {
  switch (n.kind) {
    case "sandbox": {
      const it = new vscode.TreeItem(displaySafe(n.inst.name), vscode.TreeItemCollapsibleState.None);
      it.description = instanceDescription(n.inst);
      it.tooltip = instanceTooltip(n.inst);
      const running = n.inst.status === "running";
      it.iconPath = new vscode.ThemeIcon(
        n.inst.mode === "live" ? "warning" : running ? "vm-running" : "vm",
        n.inst.mode === "live" ? new vscode.ThemeColor("problemsWarningIcon.foreground") : undefined,
      );
      it.contextValue = `sandbox.${running ? "running" : "stopped"}.${n.inst.mode}`;
      return it;
    }
    case "message": {
      const it = new vscode.TreeItem(n.text, vscode.TreeItemCollapsibleState.None);
      it.iconPath = new vscode.ThemeIcon(n.icon);
      return it;
    }
    case "reviewSandbox": {
      const it = new vscode.TreeItem(displaySafe(n.inst.name), vscode.TreeItemCollapsibleState.Expanded);
      it.description = n.inst.reviewProject ? displaySafe(n.inst.reviewProject) : undefined;
      it.iconPath = new vscode.ThemeIcon("vm-running");
      it.contextValue = "review.sandbox";
      return it;
    }
    case "task": {
      const it = new vscode.TreeItem(displaySafe(n.task.name), vscode.TreeItemCollapsibleState.Collapsed);
      it.description = taskSummary(n.task);
      it.tooltip = `Branch agent/${displaySafe(n.task.name)} in the sandbox, worktree ${displaySafe(n.task.worktree)}\nFetches into ${n.task.hostRef}`;
      it.iconPath = new vscode.ThemeIcon("git-branch");
      it.contextValue = "review.task";
      return it;
    }
    case "group": {
      const label = { commits: "Commits", files: "Changed files", uncommitted: "Uncommitted in the sandbox" }[n.group];
      const count = n.group === "commits" ? n.task.commits.length : n.group === "files" ? n.task.files.length : n.task.uncommitted.length;
      const it = new vscode.TreeItem(`${label} (${count})`, vscode.TreeItemCollapsibleState.Expanded);
      it.contextValue = `review.group.${n.group}`;
      return it;
    }
    case "commit": {
      const it = new vscode.TreeItem(displaySafe(n.commit.subject), vscode.TreeItemCollapsibleState.None);
      it.description = n.commit.sha.slice(0, 10);
      it.iconPath = new vscode.ThemeIcon("git-commit");
      return it;
    }
    case "file": {
      const it = new vscode.TreeItem(displaySafe(n.file.path), vscode.TreeItemCollapsibleState.None);
      it.description = n.file.protected ? `${n.file.status} · PROTECTED (${displaySafe(n.file.protected)})` : n.file.status;
      it.iconPath = n.file.protected
        ? new vscode.ThemeIcon("shield", new vscode.ThemeColor("problemsWarningIcon.foreground"))
        : new vscode.ThemeIcon("file");
      it.tooltip = n.file.protected
        ? `${displaySafe(n.file.path)} matches protected path ${displaySafe(n.file.protected)}: files that tools on your machine run or read (git config, CI, editor settings). Read it before you accept it.`
        : displaySafe(n.file.path);
      it.contextValue = `review.file.${n.uncommitted ? "uncommitted" : "committed"}`;
      it.command = { command: "agentctl.openDiff", title: "Open Changes", arguments: [n] };
      return it;
    }
  }
}

/** The Sandboxes view: every sandbox agentctl lists. */
export class SandboxTree implements vscode.TreeDataProvider<Node> {
  private readonly changed = new vscode.EventEmitter<void>();
  readonly onDidChangeTreeData = this.changed.event;
  instances: Instance[] = [];
  private error?: string;

  constructor(private readonly client: () => Agentctl) {}

  async reload(): Promise<void> {
    try {
      this.instances = await this.client().list();
      this.error = undefined;
    } catch (e) {
      this.instances = [];
      this.error = e instanceof Error ? e.message : String(e);
    }
    this.changed.fire();
  }

  getTreeItem(n: Node): vscode.TreeItem {
    return toItem(n);
  }

  getChildren(n?: Node): Node[] {
    if (n) {
      return [];
    }
    if (this.error) {
      return [{ kind: "message", text: this.error, icon: "error" }];
    }
    return this.instances.map((inst) => ({ kind: "sandbox", inst }));
  }
}

/** The Sandbox Changes view: tasks of every running review sandbox. */
export class ChangesTree implements vscode.TreeDataProvider<Node> {
  private readonly changed = new vscode.EventEmitter<void>();
  readonly onDidChangeTreeData = this.changed.event;
  private roots: Node[] = [];

  constructor(
    private readonly client: () => Agentctl,
    private readonly instances: () => Instance[],
  ) {}

  async reload(): Promise<void> {
    const review = this.instances().filter((i) => i.mode === "review" && i.status === "running");
    this.roots = await Promise.all(
      review.map(async (inst): Promise<Node> => {
        try {
          return { kind: "reviewSandbox", inst, listing: await this.client().changes(inst.name) };
        } catch (e) {
          return { kind: "reviewSandbox", inst, error: e instanceof Error ? e.message : String(e) };
        }
      }),
    );
    this.changed.fire();
  }

  /** The listing of a running review sandbox, as last loaded. */
  listing(sandbox: string): ChangesListing | undefined {
    for (const r of this.roots) {
      if (r.kind === "reviewSandbox" && r.inst.name === sandbox) {
        return r.listing;
      }
    }
    return undefined;
  }

  getTreeItem(n: Node): vscode.TreeItem {
    return toItem(n);
  }

  getChildren(n?: Node): Node[] {
    if (!n) {
      return this.roots;
    }
    switch (n.kind) {
      case "reviewSandbox":
        if (n.error) {
          return [{ kind: "message", text: n.error, icon: "error" }];
        }
        if (!n.listing || n.listing.tasks.length === 0) {
          return [{ kind: "message", text: "No tasks yet", icon: "info" }];
        }
        return n.listing.tasks.map((task) => ({ kind: "task", listing: n.listing!, task }));
      case "task": {
        const groups: Node[] = [];
        if (n.task.commits.length > 0) {
          groups.push({ kind: "group", listing: n.listing, task: n.task, group: "commits" });
        }
        if (n.task.files.length > 0) {
          groups.push({ kind: "group", listing: n.listing, task: n.task, group: "files" });
        }
        if (n.task.uncommitted.length > 0) {
          groups.push({ kind: "group", listing: n.listing, task: n.task, group: "uncommitted" });
        }
        return groups.length > 0 ? groups : [{ kind: "message", text: "No changes yet", icon: "info" }];
      }
      case "group":
        if (n.group === "commits") {
          return n.task.commits.map((commit) => ({ kind: "commit", commit }));
        }
        return orderFiles(n.group === "files" ? n.task.files : n.task.uncommitted).map((file) => ({
          kind: "file",
          listing: n.listing,
          task: n.task,
          file,
          uncommitted: n.group === "uncommitted",
        }));
      default:
        return [];
    }
  }
}
