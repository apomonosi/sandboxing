// The Sandbox Files view: the files inside a running sandbox, as an
// expandable tree, opened and saved in ordinary editor tabs.
//
// Everything goes through `agentctl files`, which runs as the sandbox
// user: it reaches what the agent reaches, and nothing on this machine.
// The sandbox's files are deliberately not a workspace folder: VS Code
// would then honour their .vscode/settings.json and tasks.json, which the
// agent can write. Names and content are the sandbox's: data, never a
// command.

import * as vscode from "vscode";
import { Agentctl, AgentctlError } from "./agentctl";
import {
  FilesRoot,
  MAX_ENTRIES,
  SANDBOX_SCHEME,
  filesRoots,
  guestErrorKind,
  isDirType,
  joinGuest,
  smartCase,
  sortEntries,
} from "./guestfs";
import { displaySafe } from "./present";
import { ChangesListing, GuestFileType, Instance } from "./types";

const REVIEW_MOUNT = "/mnt/agentctl/review";

export function sandboxUri(sandbox: string, path: string): vscode.Uri {
  return vscode.Uri.from({ scheme: SANDBOX_SCHEME, authority: sandbox, path });
}

function fileType(t: GuestFileType | undefined): vscode.FileType {
  switch (t) {
    case "file":
      return vscode.FileType.File;
    case "dir":
      return vscode.FileType.Directory;
    case "link-file":
      return vscode.FileType.File | vscode.FileType.SymbolicLink;
    case "link-dir":
      return vscode.FileType.Directory | vscode.FileType.SymbolicLink;
    default:
      return vscode.FileType.Unknown;
  }
}

/** An agentctl failure as the FileSystemError VS Code expects. */
function fsError(e: unknown, uri: vscode.Uri): Error {
  const msg = e instanceof Error ? e.message : String(e);
  switch (guestErrorKind(msg)) {
    case "notFound":
      return vscode.FileSystemError.FileNotFound(uri);
    case "notDir":
      return vscode.FileSystemError.FileNotADirectory(uri);
    case "isDir":
      return vscode.FileSystemError.FileIsADirectory(uri);
    case "exists":
      return vscode.FileSystemError.FileExists(uri);
    case "notRunning":
      return vscode.FileSystemError.Unavailable(`${uri.authority} isn't running: ${msg}`);
  }
  return e instanceof AgentctlError ? vscode.FileSystemError.Unavailable(msg) : (e as Error);
}

/** agentctl-sandbox://<sandbox>/<path>: files inside a running sandbox. */
export class SandboxFS implements vscode.FileSystemProvider {
  private readonly emitter = new vscode.EventEmitter<vscode.FileChangeEvent[]>();
  readonly onDidChangeFile = this.emitter.event;
  /** The last mtime seen per open file, for EditorRefresher. */
  readonly mtimes = new Map<string, number>();

  constructor(private readonly client: () => Agentctl) {}

  watch(): vscode.Disposable {
    return new vscode.Disposable(() => undefined);
  }

  async stat(uri: vscode.Uri): Promise<vscode.FileStat> {
    let st;
    try {
      st = await this.client().filesStat(uri.authority, uri.path);
    } catch (e) {
      throw fsError(e, uri);
    }
    if (!st.exists) {
      throw vscode.FileSystemError.FileNotFound(uri);
    }
    const mtime = st.mtime * 1000;
    this.mtimes.set(uri.toString(), mtime);
    return { type: fileType(st.type), ctime: mtime, mtime, size: st.size };
  }

  async readDirectory(uri: vscode.Uri): Promise<[string, vscode.FileType][]> {
    try {
      const l = await this.client().filesLs(uri.authority, uri.path);
      return l.entries.map((e) => [e.name, fileType(e.type)]);
    } catch (e) {
      throw fsError(e, uri);
    }
  }

  async readFile(uri: vscode.Uri): Promise<Uint8Array> {
    try {
      return new Uint8Array(await this.client().filesCat(uri.authority, uri.path));
    } catch (e) {
      throw fsError(e, uri);
    }
  }

  async writeFile(uri: vscode.Uri, content: Uint8Array, opts: { create: boolean; overwrite: boolean }): Promise<void> {
    const c = this.client();
    let exists: boolean;
    try {
      const st = await c.filesStat(uri.authority, uri.path);
      if (st.exists && isDirType(st.type)) {
        throw vscode.FileSystemError.FileIsADirectory(uri);
      }
      exists = st.exists;
    } catch (e) {
      throw e instanceof vscode.FileSystemError ? e : fsError(e, uri);
    }
    if (!exists && !opts.create) {
      throw vscode.FileSystemError.FileNotFound(uri);
    }
    if (exists && !opts.overwrite) {
      throw vscode.FileSystemError.FileExists(uri);
    }
    try {
      await c.filesWrite(uri.authority, uri.path, content, !exists);
    } catch (e) {
      throw fsError(e, uri);
    }
    this.emitter.fire([{ type: exists ? vscode.FileChangeType.Changed : vscode.FileChangeType.Created, uri }]);
  }

  createDirectory(uri: vscode.Uri): void {
    throw vscode.FileSystemError.NoPermissions(`${uri.path}: create folders from the sandbox's terminal`);
  }

  delete(uri: vscode.Uri): void {
    throw vscode.FileSystemError.NoPermissions(`${uri.path}: delete files from the sandbox's terminal`);
  }

  rename(oldUri: vscode.Uri): void {
    throw vscode.FileSystemError.NoPermissions(`${oldUri.path}: rename files from the sandbox's terminal`);
  }

  /** Tells VS Code a file changed in the sandbox, so an open editor reloads. */
  changed(uris: vscode.Uri[]): void {
    if (uris.length > 0) {
      this.emitter.fire(uris.map((uri) => ({ type: vscode.FileChangeType.Changed, uri })));
    }
  }
}

/**
 * Keeps editors on sandbox files current while the agent works: every few
 * seconds, while VS Code has focus, it checks the files in visible
 * editors, and tells VS Code about any the sandbox changed. VS Code then
 * reloads an editor without unsaved edits, and asks before saving over
 * one that has them.
 */
export class EditorRefresher implements vscode.Disposable {
  private readonly timer: NodeJS.Timeout;
  private busy = false;

  constructor(private readonly fs: SandboxFS, private readonly client: () => Agentctl, everyMs = 5000) {
    this.timer = setInterval(() => void this.tick(), everyMs);
  }

  dispose(): void {
    clearInterval(this.timer);
  }

  private async tick(): Promise<void> {
    if (this.busy || !vscode.window.state.focused) {
      return;
    }
    const uris = vscode.window.visibleTextEditors.map((e) => e.document.uri).filter((u) => u.scheme === SANDBOX_SCHEME);
    if (uris.length === 0) {
      return;
    }
    this.busy = true;
    try {
      const changed: vscode.Uri[] = [];
      for (const uri of new Map(uris.map((u) => [u.toString(), u])).values()) {
        const seen = this.fs.mtimes.get(uri.toString());
        try {
          const st = await this.client().filesStat(uri.authority, uri.path);
          const mtime = st.mtime * 1000;
          if (st.exists && seen !== undefined && mtime !== seen) {
            changed.push(uri);
          }
        } catch {
          // A stopped sandbox: nothing to refresh.
        }
      }
      this.fs.changed(changed);
    } finally {
      this.busy = false;
    }
  }
}

type FNode =
  | { kind: "sandbox"; sandbox: string }
  | { kind: "root"; root: FilesRoot }
  | { kind: "entry"; sandbox: string; path: string; name: string; type: GuestFileType }
  | { kind: "more"; count: number }
  | { kind: "message"; text: string; icon: string };

/** A folder a search or a listing can start from. */
export interface FolderRef {
  sandbox: string;
  path: string;
  label: string;
}

export class SandboxFilesTree implements vscode.TreeDataProvider<FNode> {
  private readonly changedEmitter = new vscode.EventEmitter<FNode | undefined>();
  readonly onDidChangeTreeData = this.changedEmitter.event;
  private roots = new Map<string, FilesRoot[]>();
  private signature = "";
  /** "~" resolved, per sandbox. */
  private readonly homes = new Map<string, string>();

  constructor(
    private readonly client: () => Agentctl,
    private readonly instances: () => readonly Instance[],
    private readonly listings: () => readonly ChangesListing[],
  ) {}

  /** Picks up started, stopped and new sandboxes and tasks; leaves open folders alone otherwise. */
  update(): void {
    const roots = filesRoots(this.instances(), this.listings(), REVIEW_MOUNT);
    const sig = JSON.stringify([...roots.entries()]);
    if (sig === this.signature) {
      return;
    }
    this.roots = roots;
    this.signature = sig;
    for (const name of this.homes.keys()) {
      if (!roots.has(name)) {
        this.homes.delete(name);
      }
    }
    this.changedEmitter.fire(undefined);
  }

  refresh(): void {
    this.roots = filesRoots(this.instances(), this.listings(), REVIEW_MOUNT);
    this.signature = JSON.stringify([...this.roots.entries()]);
    this.changedEmitter.fire(undefined);
  }

  /** Every starting folder, for a search started from the palette. */
  folders(): FolderRef[] {
    return [...this.roots.values()].flat().map((r) => ({ sandbox: r.sandbox, path: this.resolve(r), label: `${r.sandbox}: ${r.label}` }));
  }

  /** The folder a node is, if it is one. */
  folderOf(n: FNode | undefined): FolderRef | undefined {
    if (n?.kind === "root") {
      return { sandbox: n.root.sandbox, path: this.resolve(n.root), label: `${n.root.sandbox}: ${n.root.label}` };
    }
    if (n?.kind === "entry" && isDirType(n.type)) {
      return { sandbox: n.sandbox, path: n.path, label: `${n.sandbox}: ${n.path}` };
    }
    return undefined;
  }

  private resolve(r: FilesRoot): string {
    return r.path === "~" ? this.homes.get(r.sandbox) ?? "~" : r.path;
  }

  getTreeItem(n: FNode): vscode.TreeItem {
    switch (n.kind) {
      case "sandbox": {
        const item = new vscode.TreeItem(displaySafe(n.sandbox), vscode.TreeItemCollapsibleState.Expanded);
        item.iconPath = new vscode.ThemeIcon("vm-running");
        item.contextValue = "sandboxFiles.sandbox";
        return item;
      }
      case "root": {
        const item = new vscode.TreeItem(displaySafe(n.root.label), vscode.TreeItemCollapsibleState.Collapsed);
        item.description = n.root.description;
        item.tooltip = displaySafe(n.root.tooltip, 400);
        item.iconPath = new vscode.ThemeIcon(n.root.icon);
        item.contextValue = "sandboxFiles.folder";
        return item;
      }
      case "entry": {
        const dir = isDirType(n.type);
        const uri = sandboxUri(n.sandbox, n.path);
        const item = new vscode.TreeItem(uri, dir ? vscode.TreeItemCollapsibleState.Collapsed : vscode.TreeItemCollapsibleState.None);
        item.label = displaySafe(n.name);
        item.tooltip = displaySafe(n.path, 400) + (n.type.startsWith("link") ? " (a link)" : "");
        item.description = n.type.startsWith("link") ? "→" : undefined;
        item.contextValue = dir ? "sandboxFiles.folder" : n.type === "other" ? "sandboxFiles.other" : "sandboxFiles.file";
        if (!dir && n.type !== "other") {
          item.command = { command: "vscode.open", title: "Open", arguments: [uri] };
        }
        return item;
      }
      case "more":
        return new vscode.TreeItem(`… ${n.count} more (open a terminal in the sandbox to see them all)`);
      case "message": {
        const item = new vscode.TreeItem(displaySafe(n.text, 400));
        item.iconPath = new vscode.ThemeIcon(n.icon);
        return item;
      }
    }
  }

  async getChildren(n?: FNode): Promise<FNode[]> {
    if (!n) {
      return [...this.roots.keys()].map((sandbox) => ({ kind: "sandbox", sandbox }));
    }
    if (n.kind === "sandbox") {
      return (this.roots.get(n.sandbox) ?? []).map((root) => ({ kind: "root", root }));
    }
    const folder = this.folderOf(n);
    if (!folder) {
      return [];
    }
    try {
      const l = await this.client().filesLs(folder.sandbox, folder.path);
      if (n.kind === "root" && n.root.path === "~") {
        this.homes.set(n.root.sandbox, l.path);
      }
      const sorted = sortEntries(l.entries);
      const shown: FNode[] = sorted.slice(0, MAX_ENTRIES).map((e) => ({
        kind: "entry",
        sandbox: folder.sandbox,
        path: joinGuest(l.path, e.name),
        name: e.name,
        type: e.type,
      }));
      if (sorted.length > MAX_ENTRIES) {
        shown.push({ kind: "more", count: sorted.length - MAX_ENTRIES });
      }
      if (shown.length === 0) {
        shown.push({ kind: "message", text: "Empty", icon: "dash" });
      }
      return shown;
    } catch (e) {
      return [{ kind: "message", text: e instanceof Error ? e.message : String(e), icon: "error" }];
    }
  }
}

/**
 * Searches a folder in a sandbox and offers the matches in a quick pick;
 * picking one opens the file at that line.
 */
export async function searchSandbox(client: Agentctl, folder: FolderRef): Promise<void> {
  const text = await vscode.window.showInputBox({
    title: `Search in ${displaySafe(folder.label)}`,
    prompt: "Text to find (case-insensitive unless it has a capital letter). Start with re: for a regular expression.",
    validateInput: (v) => (v.includes("\n") ? "One line only" : undefined),
  });
  if (!text) {
    return;
  }
  const regex = text.startsWith("re:");
  const pattern = regex ? text.slice(3) : text;
  if (!pattern) {
    return;
  }
  const res = await vscode.window.withProgress(
    { location: { viewId: "agentctl.files" }, title: "Searching the sandbox" },
    () => client.filesGrep(folder.sandbox, folder.path, pattern, { regex, ignoreCase: smartCase(pattern) }),
  );
  if (res.matches.length === 0) {
    void vscode.window.showInformationMessage(`No matches for ${displaySafe(pattern, 80)} in ${displaySafe(folder.label)}.`);
    return;
  }
  type Item = vscode.QuickPickItem & { path: string; line: number };
  const items: Item[] = res.matches.map((m) => ({
    label: `${displaySafe(m.path, 160)}:${m.line}`,
    detail: displaySafe(m.text.trim(), 300),
    path: m.path,
    line: m.line,
  }));
  const picked = await vscode.window.showQuickPick(items, {
    title: `${res.matches.length}${res.truncated ? "+" : ""} matches for ${displaySafe(pattern, 60)}${res.truncated ? " (the first ones only)" : ""}`,
    matchOnDetail: true,
  });
  if (!picked) {
    return;
  }
  const uri = sandboxUri(folder.sandbox, joinGuest(res.path, picked.path));
  const pos = new vscode.Position(picked.line - 1, 0);
  await vscode.window.showTextDocument(uri, { selection: new vscode.Range(pos, pos), preview: true });
}
