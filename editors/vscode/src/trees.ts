import * as vscode from "vscode";
import { Agentctl } from "./agentctl";
import * as path from "node:path";
import { displaySafe, fileBadge, instanceDescription, instanceTooltip, NextStep, nextStep, orderFiles, taskFlow, TaskStage, taskStage, taskSummary } from "./present";
import { REVIEW_MOUNT } from "./guestfs";
import { ChangesListing, Commit, FileChange, Instance, Mount, Task } from "./types";

/** The scheme of a changed file's resourceUri: only for its badge. */
export const CHANGE_SCHEME = "agentctl-change";

export type Node =
  | { kind: "sandbox"; inst: Instance }
  | { kind: "mount"; inst: Instance; mount: Mount }
  | { kind: "message"; text: string; icon: string }
  | { kind: "reviewSandbox"; inst: Instance; listing?: ChangesListing; error?: string }
  | { kind: "task"; listing: ChangesListing; task: Task; waiting?: boolean }
  | { kind: "next"; listing: ChangesListing; task: Task; step: NextStep }
  | { kind: "group"; listing: ChangesListing; task: Task; group: "commits" | "files" | "uncommitted" }
  | { kind: "commit"; commit: Commit }
  | { kind: "file"; listing: ChangesListing; task: Task; file: FileChange; uncommitted: boolean };

/** Builds a Node's TreeItem: shared by both views. */
function toItem(n: Node): vscode.TreeItem {
  switch (n.kind) {
    case "sandbox": {
      const it = new vscode.TreeItem(
        displaySafe(n.inst.name),
        n.inst.mounts.length > 0 ? vscode.TreeItemCollapsibleState.Collapsed : vscode.TreeItemCollapsibleState.None,
      );
      it.id = `sandbox:${n.inst.name}`;
      it.description = instanceDescription(n.inst);
      it.tooltip = instanceTooltip(n.inst);
      const running = n.inst.status === "running";
      it.iconPath = new vscode.ThemeIcon(
        n.inst.mode === "live" ? "warning" : running ? "vm-running" : "vm",
        n.inst.mode === "live" ? new vscode.ThemeColor("problemsWarningIcon.foreground") : undefined,
      );
      it.contextValue = `sandbox.${running ? "running" : "stopped"}.${n.inst.mode}${n.inst.secrets.length > 0 ? ".secrets" : ""}${n.inst.modelProviders.length > 0 ? ".models" : ""}`;
      return it;
    }
    case "mount": {
      const m = n.mount;
      const review = n.inst.mode === "review" && m.guest_path === REVIEW_MOUNT;
      // The folder's name first, as the Explorer shows it; the path and
      // what the sandbox may do there after it.
      const it = new vscode.TreeItem(displaySafe(path.basename(m.host_path) || m.host_path), vscode.TreeItemCollapsibleState.None);
      it.resourceUri = vscode.Uri.file(m.host_path);
      it.description = review
        ? "project · read-only, for review"
        : `${m.writable ? "writable" : "read-only"} · ${m.guest_path === m.host_path ? displaySafe(m.host_path) : `${displaySafe(m.host_path)} → ${displaySafe(m.guest_path)}`}`;
      it.iconPath = new vscode.ThemeIcon(
        m.writable ? "folder-opened" : "folder-library",
        m.writable ? new vscode.ThemeColor("gitDecoration.modifiedResourceForeground") : undefined,
      );
      it.tooltip = m.writable
        ? `${displaySafe(m.host_path)} is writable from the sandbox (in it: ${displaySafe(m.guest_path)}).\n\n` +
          "Anything in it may have been written by the agent. Data files (VTK, EnSight, CGNS, HDF5, CSV) are fine to open. " +
          "Files that run code when opened, such as ParaView state (.pvsm), Python and shell scripts, are worth reading first."
        : `${displaySafe(m.host_path)} is visible read-only in the sandbox at ${displaySafe(m.guest_path)}.`;
      it.contextValue = `sandbox.mount.${m.writable ? "writable" : "readonly"}`;
      return it;
    }
    case "next": {
      const it = new vscode.TreeItem(n.step.label, vscode.TreeItemCollapsibleState.None);
      const done = taskStage(n.task) === "merged";
      it.iconPath = done
        ? new vscode.ThemeIcon("pass", new vscode.ThemeColor("charts.green"))
        : new vscode.ThemeIcon("arrow-circle-right", new vscode.ThemeColor("charts.blue"));
      it.tooltip = n.step.tooltip;
      if (n.step.command) {
        it.command = { command: n.step.command, title: n.step.label, arguments: [{ kind: "task", listing: n.listing, task: n.task }] };
      }
      it.contextValue = "review.next";
      return it;
    }
    case "message": {
      const it = new vscode.TreeItem(n.text, vscode.TreeItemCollapsibleState.None);
      it.iconPath = new vscode.ThemeIcon(n.icon);
      return it;
    }
    case "reviewSandbox": {
      const it = new vscode.TreeItem(displaySafe(n.inst.name), vscode.TreeItemCollapsibleState.Expanded);
      it.id = `review:${n.inst.name}`;
      const branch = n.listing?.hostBranch ? ` → ${displaySafe(n.listing.hostBranch)}` : "";
      it.description = n.inst.reviewProject ? displaySafe(path.basename(n.inst.reviewProject)) + branch : undefined;
      it.tooltip = n.inst.reviewProject
        ? `Review sandbox for ${displaySafe(n.inst.reviewProject)}.${n.listing?.hostBranch ? ` Tasks merge into your branch ${displaySafe(n.listing.hostBranch)}.` : ""}`
        : undefined;
      it.iconPath = new vscode.ThemeIcon("vm-running");
      it.contextValue = "review.sandbox";
      return it;
    }
    case "task": {
      const it = new vscode.TreeItem(displaySafe(n.task.name), vscode.TreeItemCollapsibleState.Collapsed);
      it.id = `task:${n.listing.sandbox}/${n.task.name}`;
      const stage = taskStage(n.task);
      it.description = taskSummary(n.task);
      it.tooltip = taskFlow(n.listing, n.task);
      it.iconPath = stageIcon(stage);
      if (n.waiting) {
        it.description = `needs you · ${it.description}`;
        it.tooltip = `The agent asked for your attention.\n\n${it.tooltip}`;
        it.iconPath = new vscode.ThemeIcon("bell-dot", new vscode.ThemeColor("notificationsWarningIcon.foreground"));
      }
      it.contextValue = `review.task.${stage}`;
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
      // Named like Source Control: the file, then its folder; the badge
      // (M, A, D, U) comes from the resourceUri's decoration.
      const dir = path.posix.dirname(n.file.path);
      const it = new vscode.TreeItem(displaySafe(path.posix.basename(n.file.path)), vscode.TreeItemCollapsibleState.None);
      it.resourceUri = changeUri(n.listing.sandbox, n.task.name, n.file, n.uncommitted);
      it.description =
        (dir === "." ? "" : displaySafe(dir)) + (n.file.protected ? `${dir === "." ? "" : " · "}PROTECTED (${displaySafe(n.file.protected)})` : "");
      it.iconPath = n.file.protected
        ? new vscode.ThemeIcon("shield", new vscode.ThemeColor("problemsWarningIcon.foreground"))
        : vscode.ThemeIcon.File;
      it.tooltip = n.file.protected
        ? `${displaySafe(n.file.path)} matches protected path ${displaySafe(n.file.protected)}: files that tools on your machine run or read (git config, CI, editor settings). Read it before you accept it.`
        : `${displaySafe(n.file.path)} (${fileBadge(n.file.status).label}${n.uncommitted ? ", not committed yet" : ""})`;
      it.contextValue = `review.file.${n.uncommitted ? "uncommitted" : "committed"}`;
      it.command = { command: "agentctl.openDiff", title: "Open Changes", arguments: [n] };
      return it;
    }
  }
}

function stageIcon(stage: TaskStage): vscode.ThemeIcon {
  switch (stage) {
    case "empty":
      return new vscode.ThemeIcon("git-branch");
    case "toFetch":
      return new vscode.ThemeIcon("cloud-download", new vscode.ThemeColor("charts.blue"));
    case "toMerge":
      return new vscode.ThemeIcon("git-pull-request", new vscode.ThemeColor("charts.green"));
    case "movedOn":
      return new vscode.ThemeIcon("git-compare", new vscode.ThemeColor("problemsWarningIcon.foreground"));
    case "merged":
      return new vscode.ThemeIcon("pass-filled", new vscode.ThemeColor("charts.green"));
  }
}

/** A changed file's resourceUri: the path for the file icon, the rest for its badge. */
function changeUri(sandbox: string, task: string, file: FileChange, uncommitted: boolean): vscode.Uri {
  const q = new URLSearchParams({ status: file.status, protected: file.protected ? "1" : "", uncommitted: uncommitted ? "1" : "" });
  return vscode.Uri.from({
    scheme: CHANGE_SCHEME,
    authority: "",
    path: `/${encodeURIComponent(sandbox)}/${encodeURIComponent(task)}/${file.path.replace(/^\/+/, "")}`,
    query: q.toString(),
  });
}

/** Badges changed files with M, A, D or U, coloured as Source Control does. */
export class ChangeDecorations implements vscode.FileDecorationProvider {
  provideFileDecoration(uri: vscode.Uri): vscode.FileDecoration | undefined {
    if (uri.scheme !== CHANGE_SCHEME) {
      return undefined;
    }
    const q = new URLSearchParams(uri.query);
    const b = fileBadge(q.get("status") ?? "");
    const d = new vscode.FileDecoration(b.badge, b.label, new vscode.ThemeColor(q.get("protected") ? "problemsWarningIcon.foreground" : b.color));
    return d;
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
      return n.kind === "sandbox" ? n.inst.mounts.map((mount) => ({ kind: "mount", inst: n.inst, mount })) : [];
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
  /** Whether a task's agent is waiting for you; set once the terminals exist. */
  isWaiting: (sandbox: string, task: string) => boolean = () => false;

  constructor(
    private readonly client: () => Agentctl,
    private readonly instances: () => Instance[],
  ) {}

  /** Redraws the view from what was last loaded. */
  redraw(): void {
    this.changed.fire();
  }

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

  /** Every running review sandbox's listing, as last loaded. */
  listings(): ChangesListing[] {
    return this.roots.flatMap((r) => (r.kind === "reviewSandbox" && r.listing ? [r.listing] : []));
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
        return n.listing.tasks.map((task) => ({ kind: "task", listing: n.listing!, task, waiting: this.isWaiting(n.listing!.sandbox, task.name) }));
      case "task": {
        const groups: Node[] = [{ kind: "next", listing: n.listing, task: n.task, step: nextStep(n.listing, n.task) }];
        if (n.task.commits.length > 0) {
          groups.push({ kind: "group", listing: n.listing, task: n.task, group: "commits" });
        }
        if (n.task.files.length > 0) {
          groups.push({ kind: "group", listing: n.listing, task: n.task, group: "files" });
        }
        if (n.task.uncommitted.length > 0) {
          groups.push({ kind: "group", listing: n.listing, task: n.task, group: "uncommitted" });
        }
        return groups;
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
