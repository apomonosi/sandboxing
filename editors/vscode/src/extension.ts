import * as vscode from "vscode";
import {
  Agentctl,
  AgentctlError,
  CreateRequest,
  ShowFrom,
  allowEntryProblem,
  lanEntryProblem,
  lanHostProblem,
  ruleEntry,
  splitAllowEntries,
  validName,
} from "./agentctl";
import { branchName, displaySafe, formatNetworkChange, formatPlan, protectedFiles, suggestName } from "./present";
import { readSettings } from "./settings";
import { ChangesTree, Node, SandboxTree } from "./trees";
import { ChangesListing, CreatePlan, Task } from "./types";

const SCHEME = "agentctl-review";

let output: vscode.OutputChannel;

export function activate(context: vscode.ExtensionContext): void {
  output = vscode.window.createOutputChannel("agentctl");
  const client = (): Agentctl => {
    const s = readSettings();
    return new Agentctl({ bin: s.path, provider: s.provider || undefined });
  };

  const sandboxes = new SandboxTree(client);
  const changes = new ChangesTree(client, () => sandboxes.instances);
  const changesView = vscode.window.createTreeView("agentctl.changes", { treeDataProvider: changes });
  context.subscriptions.push(
    output,
    vscode.window.createTreeView("agentctl.sandboxes", { treeDataProvider: sandboxes }),
    changesView,
  );

  let versionChecked = false;
  const refresh = async (): Promise<void> => {
    if (!versionChecked) {
      try {
        await client().version();
        versionChecked = true;
      } catch (e) {
        report(e);
      }
    }
    await sandboxes.reload();
    await changes.reload();
  };

  // The Changes view refreshes on a timer while it's visible, so commits
  // appear as the agent makes them.
  let timer: NodeJS.Timeout | undefined;
  const schedule = (): void => {
    if (timer) {
      clearInterval(timer);
      timer = undefined;
    }
    const secs = safeSettings()?.refreshSeconds ?? 0;
    if (changesView.visible && secs > 0) {
      timer = setInterval(() => void refresh(), secs * 1000);
    }
  };
  context.subscriptions.push(
    changesView.onDidChangeVisibility(schedule),
    vscode.workspace.onDidChangeConfiguration((e) => {
      if (e.affectsConfiguration("agentctl")) {
        versionChecked = false;
        schedule();
        void refresh();
      }
    }),
    { dispose: () => timer && clearInterval(timer) },
  );

  context.subscriptions.push(
    vscode.workspace.registerTextDocumentContentProvider(SCHEME, new ReviewContent(client)),
  );

  const terminals = new AgentTerminals(context);
  context.subscriptions.push(terminals);

  const register = (id: string, fn: (...args: any[]) => Promise<unknown> | unknown): void => {
    context.subscriptions.push(
      vscode.commands.registerCommand(id, async (...args: unknown[]) => {
        try {
          await fn(...args);
        } catch (e) {
          report(e);
        }
      }),
    );
  };

  register("agentctl.refresh", refresh);
  register("agentctl.setup", () =>
    vscode.env.openExternal(vscode.Uri.parse("https://github.com/apomonosi/sandboxing/blob/main/docs/user/installation.md")),
  );

  register("agentctl.start", (n: Node) =>
    withProgress(`Starting ${sandboxOf(n)}`, async () => {
      log(await client().start(sandboxOf(n)));
      await refresh();
    }),
  );
  register("agentctl.stop", (n: Node) =>
    withProgress(`Stopping ${sandboxOf(n)}`, async () => {
      log(await client().stop(sandboxOf(n)));
      await refresh();
    }),
  );
  register("agentctl.delete", async (n: Node) => {
    const name = sandboxOf(n);
    const ok = await vscode.window.showWarningMessage(
      `Delete sandbox ${displaySafe(name)}?`,
      { modal: true, detail: "The VM and everything in it go, including task branches you haven't fetched." },
      "Delete",
    );
    if (ok !== "Delete") {
      return;
    }
    await withProgress(`Deleting ${name}`, async () => {
      log(await client().delete(name));
      await refresh();
    });
  });
  register("agentctl.status", async (n: Node) => {
    const inst = await client().status(sandboxOf(n));
    output.appendLine(JSON.stringify(inst, null, 2));
    output.show(true);
  });
  register("agentctl.shell", (n: Node) => {
    const name = sandboxOf(n);
    const c = client();
    const t = vscode.window.createTerminal({
      name: `sandbox: ${displaySafe(name, 40)}`,
      shellPath: c.bin,
      shellArgs: c.shellArgs(name),
      iconPath: new vscode.ThemeIcon("vm"),
      isTransient: true,
    });
    t.show();
  });

  register("agentctl.editNetwork", (n: Node) => editNetwork(client(), sandboxOf(n)));
  register("agentctl.create", () => createWizard(client, refresh, context.workspaceState));

  register("agentctl.newTask", async (n: Node) => {
    const name = sandboxOf(n);
    const task = await vscode.window.showInputBox({
      title: `New task in ${displaySafe(name)}`,
      prompt: "Task name: becomes the branch agent/<name> in the sandbox",
      validateInput: (v) => (validName(v) ? undefined : "lowercase letters, digits, '.', '-' and '_'; up to 63"),
    });
    if (!task) {
      return;
    }
    await withProgress(`Creating task ${task}`, async () => {
      log(await client().taskNew(name, task));
      await changes.reload();
    });
    const listing = changes.listing(name);
    const created = listing?.tasks.find((t) => t.name === task);
    if (listing && created) {
      await terminals.open(client(), listing, created);
    }
  });

  register("agentctl.openAgent", (n: Node) => {
    const { listing, task } = taskOf(n);
    return terminals.open(client(), listing, task);
  });

  register("agentctl.deleteTask", async (n: Node) => {
    const { listing, task } = taskOf(n);
    const unfetched = task.commits.length > 0 && task.fetched !== task.tip;
    const ok = await vscode.window.showWarningMessage(
      `Delete task ${displaySafe(task.name)} in ${displaySafe(listing.sandbox)}?`,
      {
        modal: true,
        detail:
          (unfetched ? "It has commits you haven't fetched; they'll be lost. " : "") +
          (task.uncommitted.length > 0 ? `${task.uncommitted.length} uncommitted file(s) will be lost. ` : "") +
          "Its branch and worktree in the sandbox are removed.",
      },
      "Delete",
    );
    if (ok !== "Delete") {
      return;
    }
    await withProgress(`Deleting task ${task.name}`, async () => {
      log(await client().taskDelete(listing.sandbox, task.name, true));
      await changes.reload();
    });
  });

  register("agentctl.fetch", async (n: Node) => {
    requireTrust();
    const { listing, task } = taskOf(n);
    await withProgress(`Fetching ${task.name}`, async () => {
      log(await client().fetch(listing.sandbox, task.name));
      await changes.reload();
    });
  });

  register("agentctl.merge", async (n: Node) => {
    requireTrust();
    const { listing, task } = taskOf(n);
    if (task.commits.length === 0) {
      void vscode.window.showInformationMessage(`Task ${displaySafe(task.name)} has no commits to merge.`);
      return;
    }
    const into = branchName(listing);
    const ahead = task.hostAhead ?? 0;
    let how: { mergeCommit: boolean } | undefined;
    if (ahead > 0) {
      // A fast-forward would fail: say why and offer the merge commit.
      const ok = await vscode.window.showWarningMessage(
        `${into[0].toUpperCase()}${into.slice(1)} has moved on since task ${displaySafe(task.name)} started.`,
        {
          modal: true,
          detail:
            `The agent's ${task.commits.length} commit(s) on agent/${displaySafe(task.name)} start from ${task.base.slice(0, 10)}. ` +
            `Since then ${into} got ${ahead} commit(s) the task doesn't have, so the two have diverged and can't fast-forward.\n\n` +
            `A merge commit on ${into} keeps both. The merge runs in your repository (${displaySafe(listing.project)}), not in the sandbox.\n\n` +
            "Or, to have the agent continue from where your branch is now, start a new task instead.",
        },
        "Create Merge Commit",
      );
      if (ok !== "Create Merge Commit") {
        return;
      }
      how = { mergeCommit: true };
    } else {
      how = await vscode.window.showQuickPick(
        [
          { label: "Fast-forward", description: `move ${into} to the task's last commit`, mergeCommit: false },
          { label: "Merge commit", description: "record a merge, even though a fast-forward would do", mergeCommit: true },
        ],
        { title: `Merge task ${displaySafe(task.name)} (agent/${displaySafe(task.name)}) into ${into}` },
      );
      if (!how) {
        return;
      }
    }
    const prot = protectedFiles(task);
    let allowProtected = false;
    if (prot.length > 0) {
      const shown = prot.slice(0, 12).map((f) => `  ${displaySafe(f.path)}  (${displaySafe(f.protected ?? "")})`);
      const ok = await vscode.window.showWarningMessage(
        `Task ${displaySafe(task.name)} changes ${prot.length} protected path(s).`,
        {
          modal: true,
          detail:
            "These are files that tools on your machine run or read: git configuration and hooks, CI, editor settings. " +
            "Open each one's diff first.\n\n" +
            shown.join("\n") +
            (prot.length > shown.length ? `\n  … and ${prot.length - shown.length} more` : ""),
        },
        "Merge Anyway",
      );
      if (ok !== "Merge Anyway") {
        return;
      }
      allowProtected = true;
    }
    await withProgress(`Merging ${task.name}`, async () => {
      if (task.fetched !== task.tip) {
        log(await client().fetch(listing.sandbox, task.name));
      }
      log(await client().merge(listing.sandbox, task.name, { mergeCommit: how.mergeCommit, allowProtected }));
      await changes.reload();
    });
  });

  register("agentctl.openDiff", async (n: Node) => {
    if (n.kind !== "file") {
      return;
    }
    const { listing, task, file, uncommitted } = n;
    const left: ShowFrom = uncommitted ? "tip" : "base";
    const right: ShowFrom = uncommitted ? "worktree" : "tip";
    const title = `${displaySafe(file.path, 80)} (${displaySafe(task.name, 30)}: ${uncommitted ? "committed ↔ uncommitted" : "start ↔ last commit"})`;
    await vscode.commands.executeCommand(
      "vscode.diff",
      reviewUri(listing.sandbox, task.name, file.path, left),
      reviewUri(listing.sandbox, task.name, file.path, right),
      title,
      { preview: true },
    );
  });

  register("agentctl.apply", async (n: Node) => {
    requireTrust();
    if (n.kind !== "file") {
      return;
    }
    let allowProtected = false;
    if (n.file.protected) {
      const ok = await vscode.window.showWarningMessage(
        `${displaySafe(n.file.path)} is a protected path (${displaySafe(n.file.protected)}).`,
        { modal: true, detail: "Tools on your machine run or read it. Accept it only if you've read the change." },
        "Accept Anyway",
      );
      if (ok !== "Accept Anyway") {
        return;
      }
      allowProtected = true;
    }
    log(await client().apply(n.listing.sandbox, n.task.name, [n.file.path], allowProtected));
    await changes.reload();
  });

  register("agentctl.discard", async (n: Node) => {
    if (n.kind !== "file") {
      return;
    }
    const ok = await vscode.window.showWarningMessage(
      `Discard the sandbox's uncommitted change to ${displaySafe(n.file.path)}?`,
      { modal: true, detail: "This changes the task's worktree in the sandbox, not your files." },
      "Discard",
    );
    if (ok !== "Discard") {
      return;
    }
    log(await client().discard(n.listing.sandbox, n.task.name, [n.file.path]));
    await changes.reload();
  });

  void refresh();
}

export function deactivate(): void {}

function safeSettings(): ReturnType<typeof readSettings> | undefined {
  try {
    return readSettings();
  } catch {
    return undefined;
  }
}

function sandboxOf(n: Node | undefined): string {
  if (n && (n.kind === "sandbox" || n.kind === "reviewSandbox")) {
    return n.inst.name;
  }
  throw new Error("pick a sandbox in the agentctl view");
}

function taskOf(n: Node | undefined): { listing: ChangesListing; task: Task } {
  if (n && (n.kind === "task" || n.kind === "group" || n.kind === "file")) {
    return { listing: n.listing, task: n.task };
  }
  throw new Error("pick a task in the Sandbox Changes view");
}

/**
 * Commands that run git in the workspace folder wait for workspace
 * trust: a repository someone else wrote can configure git to run
 * commands. The command enablement already says so; this is the check
 * for callers that bypass it.
 */
function requireTrust(): void {
  if (!vscode.workspace.isTrusted) {
    throw new Error("this runs git in your workspace folder; trust the workspace first");
  }
}

function reviewUri(sandbox: string, task: string, file: string, from: ShowFrom): vscode.Uri {
  // The path is only there so the editor picks a language; the query is
  // what ReviewContent reads.
  const q = new URLSearchParams({ sandbox, task, path: file, from }).toString();
  return vscode.Uri.from({ scheme: SCHEME, path: "/" + file.replace(/^\/+/, ""), query: q });
}

/** Read-only documents holding one version of a file in a sandbox task. */
class ReviewContent implements vscode.TextDocumentContentProvider {
  constructor(private readonly client: () => Agentctl) {}

  async provideTextDocumentContent(uri: vscode.Uri): Promise<string> {
    const q = new URLSearchParams(uri.query);
    const sandbox = q.get("sandbox") ?? "";
    const task = q.get("task") ?? "";
    const file = q.get("path") ?? "";
    const from = q.get("from") as ShowFrom;
    if (!["base", "tip", "worktree"].includes(from)) {
      return "";
    }
    try {
      return await this.client().show(sandbox, task, file, from);
    } catch {
      // Added or deleted on this side: show it as empty.
      return "";
    }
  }
}

/** One terminal per task, running the agent in the task's worktree. */
class AgentTerminals implements vscode.Disposable {
  private readonly open_ = new Map<string, vscode.Terminal>();
  private readonly sub: vscode.Disposable;

  constructor(private readonly context: vscode.ExtensionContext) {
    this.sub = vscode.window.onDidCloseTerminal((t) => {
      for (const [k, v] of this.open_) {
        if (v === t) {
          this.open_.delete(k);
        }
      }
    });
  }

  dispose(): void {
    this.sub.dispose();
  }

  async open(client: Agentctl, listing: ChangesListing, task: Task): Promise<void> {
    const key = `${listing.sandbox}/${task.name}`;
    const existing = this.open_.get(key);
    if (existing) {
      existing.show();
      return;
    }
    const agent = await this.pickAgent(listing.sandbox);
    if (!agent) {
      return;
    }
    const s = readSettings();
    const command = s.agentCommands[agent];
    const t = vscode.window.createTerminal({
      name: `${agent}: ${displaySafe(task.name, 30)} (${displaySafe(listing.sandbox, 30)})`,
      shellPath: client.bin,
      shellArgs: client.agentTerminalArgs(listing.sandbox, task.worktree, command),
      location: vscode.TerminalLocation.Editor,
      iconPath: new vscode.ThemeIcon("comment-discussion"),
      isTransient: true,
    });
    this.open_.set(key, t);
    t.show();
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

async function createWizard(client: () => Agentctl, refresh: () => Promise<void>, state: vscode.Memento): Promise<void> {
  requireTrust();
  const folders = vscode.workspace.workspaceFolders ?? [];
  const folder =
    folders.length === 1
      ? folders[0]
      : await vscode.window.showWorkspaceFolderPick({ placeHolder: "Folder to open in a sandbox" });
  if (!folder || folder.uri.scheme !== "file") {
    return;
  }
  const project = folder.uri.fsPath;

  const name = await vscode.window.showInputBox({
    title: "Sandbox name",
    value: suggestName(project),
    validateInput: (v) => (validName(v) ? undefined : "lowercase letters, digits, '.', '-' and '_'; up to 63"),
  });
  if (!name) {
    return;
  }

  const mode = await vscode.window.showQuickPick(
    [
      {
        label: "Review",
        description: "recommended",
        detail: "The folder is mounted read-only. The agent commits to its own clone; you review and merge its branches here.",
        value: "review" as const,
      },
      {
        label: "Live",
        description: "the sandbox can write to this folder",
        detail: "The agent edits your files directly. It can also plant files your tools run (git hooks, editor settings).",
        value: "live" as const,
      },
      {
        label: "Isolated",
        description: "no folder",
        detail: "Nothing from your machine is mounted.",
        value: "isolated" as const,
      },
    ],
    { title: `How ${displaySafe(name)} sees ${displaySafe(project)}` },
  );
  if (!mode) {
    return;
  }

  const s = readSettings();
  const agentItems = [...Object.keys(s.agentCommands).map((a) => ({ label: a })), { label: "None", description: "install an agent yourself" }];
  const agentPick = await vscode.window.showQuickPick(agentItems, { title: "Agent to install in the sandbox" });
  if (!agentPick) {
    return;
  }
  const agent = agentPick.label === "None" ? undefined : agentPick.label;

  let image = s.defaultImage;
  if (!image) {
    image =
      (await vscode.window.showInputBox({
        title: "Image",
        prompt: "e.g. images:ubuntu/24.04 (Incus) or template://ubuntu-lts (Lima). Set agentctl.defaultImage to skip this.",
      })) ?? "";
    if (!image) {
      return;
    }
  }

  const c = client();
  let profile = await pickProfile(c);
  if (profile === undefined) {
    return;
  }

  // Network access: asked until agentctl accepts the entries, so a typo
  // sends you back to the list rather than out of the wizard. An entry
  // from the profile can't be fixed there, so the profile can be changed
  // too.
  const netKey = `network:${project}`;
  let net = state.get<NetworkChoice>(netKey) ?? { allow: s.allow, allowPresets: s.allowPresets, allowLAN: false };
  let req: CreateRequest;
  let plan: CreatePlan;
  for (;;) {
    const picked = await pickNetwork(c, net, agent);
    if (!picked) {
      return;
    }
    net = picked;
    req = { name, image, project, mode: mode.value, agent, profiles: profile ? [profile] : [], ...net };
    try {
      plan = await c.plan(req);
      break;
    } catch (e) {
      const again = await vscode.window.showErrorMessage(
        displaySafe(e instanceof Error ? e.message : String(e), 600),
        { modal: true },
        "Edit Network Access",
        "Choose Another Profile",
      );
      if (again === "Choose Another Profile") {
        const other = await pickProfile(c);
        if (other === undefined) {
          return;
        }
        profile = other;
      } else if (again !== "Edit Network Access") {
        return;
      }
    }
  }
  await state.update(netKey, net);
  const ok = await vscode.window.showWarningMessage(
    `Create sandbox ${displaySafe(name)}?`,
    { modal: true, detail: formatPlan(plan) },
    "Create",
  );
  if (ok !== "Create") {
    return;
  }
  await withProgress(`Creating ${name}${agent ? ` and installing ${agent}` : ""}`, async () => {
    log(await c.create(req));
    await refresh();
  });
  if (!agent) {
    return;
  }
  void vscode.window.showInformationMessage(
    mode.value === "review"
      ? `Sandbox ${name} is ready. Start a task from the Sandbox Changes view.`
      : `Sandbox ${name} is ready. Open a shell from the Sandboxes view.`,
  );
}

type EditItem = vscode.QuickPickItem & {
  kind_?: "current" | "entry" | "preset" | "add" | "addlan" | "lan";
  value?: string;
};

/**
 * Changes an existing sandbox's allowlist: what's checked stays or is
 * added, what's unchecked is revoked. Shows the change and asks before
 * applying it.
 */
async function editNetwork(c: Agentctl, name: string): Promise<void> {
  const cur = await c.networkShow(name);
  let presets: { name: string; description: string }[] = [];
  try {
    presets = await c.presets();
  } catch {
    // Entries still work.
  }
  const s = readSettings();
  const current = cur.allow.map(ruleEntry);
  const suggested = s.allow.filter((e) => !current.includes(e));
  const items: EditItem[] = [
    { label: "Allowed now (uncheck to revoke)", kind: vscode.QuickPickItemKind.Separator },
    ...cur.allow.map((r) => ({
      label: displaySafe(ruleEntry(r)),
      description: r.lan ? "may reach the LAN address this name resolves to" : undefined,
      picked: true,
      kind_: "current" as const,
      value: ruleEntry(r),
    })),
    { label: "Add", kind: vscode.QuickPickItemKind.Separator },
    ...suggested.map((e) => {
      const problem = lanEntryProblem(e, true);
      return {
        label: problem ? `$(warning) ${e}` : e,
        description: problem ? "from agentctl.allow; needs a port" : "from agentctl.allow",
        detail: problem,
        kind_: "entry" as const,
        value: e,
      };
    }),
    ...presets.map((p) => ({
      label: `preset: ${p.name}`,
      description: displaySafe(p.description, 120),
      kind_: "preset" as const,
      value: p.name,
    })),
    { label: "$(add) Add hosts…", description: "host, host:port, 10.1.2.3:8000, https://url", kind_: "add" as const },
    { label: "Local network", kind: vscode.QuickPickItemKind.Separator },
    {
      label: "$(add) Add a server on your network, by name…",
      description: "llm.corp.example:443",
      detail: "For a LAN server called by name (TLS checks it). The rest of the LAN stays blocked.",
      kind_: "addlan" as const,
    },
    {
      label: "$(warning) Whole local network",
      description: cur.denyLAN ? "blocked now" : "REACHABLE now",
      detail: "Every private address, every port. To reach one machine, add it by name or as IP:port instead.",
      picked: !cur.denyLAN,
      kind_: "lan" as const,
    },
  ];
  const picked = await vscode.window.showQuickPick(items, {
    canPickMany: true,
    title: `Network access: ${displaySafe(name)}`,
    placeHolder: "Changes apply to the running sandbox from its next connection",
    ignoreFocusOut: true,
  });
  if (!picked) {
    return;
  }
  const keep = new Set(picked.filter((i) => i.kind_ === "current").map((i) => i.value!));
  const revoke = current.filter((e) => !keep.has(e));
  let add = picked.filter((i) => i.kind_ === "entry").map((i) => i.value!);
  const addPresets = picked.filter((i) => i.kind_ === "preset").map((i) => i.value!);
  const lanWanted = picked.some((i) => i.kind_ === "lan");
  if (picked.some((i) => i.kind_ === "add")) {
    const typed = await vscode.window.showInputBox({
      title: "Add hosts",
      prompt: "Separate entries with spaces. A machine on your local network: its IP address with ports keeps the rest of the LAN blocked.",
      placeHolder: "inference.corp.example.com:443 10.1.2.3:8000",
      ignoreFocusOut: true,
      validateInput: (v) =>
        splitAllowEntries(v)
          .map((e) => allowEntryProblem(e) ?? lanEntryProblem(e, !lanWanted))
          .find((p) => p !== undefined),
    });
    if (typed === undefined) {
      return;
    }
    add = [...new Set([...add, ...splitAllowEntries(typed)])].filter((e) => !current.includes(e));
  }
  let addLANHosts: string[] = [];
  if (picked.some((i) => i.kind_ === "addlan")) {
    const typed = await askLANHosts();
    if (typed === undefined) {
      return;
    }
    addLANHosts = typed;
  }
  const refused = add.map((e) => lanEntryProblem(e, !lanWanted)).filter((p) => p !== undefined);
  if (refused.length > 0) {
    void vscode.window.showErrorMessage(refused.join("\n"));
    return;
  }
  const openLAN = lanWanted && cur.denyLAN;
  const closeLAN = !lanWanted && !cur.denyLAN;
  if (add.length === 0 && addLANHosts.length === 0 && addPresets.length === 0 && revoke.length === 0 && !openLAN && !closeLAN) {
    return;
  }
  const ok = await vscode.window.showWarningMessage(
    `Change ${displaySafe(name)}'s network access?`,
    { modal: true, detail: formatNetworkChange({ add, addLANHosts, addPresets, revoke, openLAN, closeLAN }) },
    "Apply",
  );
  if (ok !== "Apply") {
    return;
  }
  await withProgress(`Changing ${name}'s network access`, async () => {
    // Narrowing first: if widening then fails, the sandbox is left with
    // less access, not more.
    if (revoke.length > 0 || closeLAN) {
      const d = await c.networkRevoke(name, revoke, [], closeLAN);
      output.appendLine(`${name}: revoked ${d.removed.map(ruleEntry).join(" ")}${closeLAN ? " (local network blocked)" : ""}`);
    }
    if (add.length > 0 || addLANHosts.length > 0 || addPresets.length > 0 || openLAN) {
      const d = await c.networkAllow(name, add, addPresets, openLAN, addLANHosts);
      output.appendLine(`${name}: allowed ${d.added.map(ruleEntry).join(" ")}${openLAN ? " (local network opened)" : ""}`);
    }
  });
  void vscode.window.showInformationMessage(`${displaySafe(name)}'s network access was changed.`);
}

interface NetworkChoice {
  allow: string[];
  allowPresets: string[];
  allowLAN: boolean;
  /** Servers on the local network, reached by name: --allow-lan-host. */
  allowLANHosts?: string[];
}

/**
 * Asks for LAN servers to reach by name, host:port each. undefined if
 * cancelled.
 */
async function askLANHosts(): Promise<string[] | undefined> {
  const typed = await vscode.window.showInputBox({
    title: "Servers on your network, by name",
    prompt:
      "host:port, separated by spaces. The sandbox may reach whatever LAN address the name resolves to, on that port only, so use names whose DNS you trust.",
    placeHolder: "llm.corp.example:443",
    ignoreFocusOut: true,
    validateInput: (v) => {
      const entries = splitAllowEntries(v);
      if (entries.length === 0) {
        return "give at least one host:port";
      }
      return entries.map(lanHostProblem).find((p) => p !== undefined);
    },
  });
  return typed === undefined ? undefined : splitAllowEntries(typed);
}

/** The profile to create with: "" for agentctl's default. */
async function pickProfile(c: Agentctl): Promise<string | undefined> {
  let names: string[] = [];
  try {
    names = await c.profiles();
  } catch {
    return "";
  }
  const pick = await vscode.window.showQuickPick(
    [
      {
        label: "Default",
        description: "developer tools (git, compiler, python3), no hosts beyond what you allow next",
        value: "",
      },
      // "default" is what the first item gives when no defaultProfile is
      // configured; listing it again would read as a second choice.
      ...names
        .filter((n) => n !== "default")
        .map((n) =>
          n === "gui"
            ? { label: "GUI", description: "the default tools plus a desktop (X), for graphical agents", value: n }
            : { label: displaySafe(n), value: n },
        ),
    ],
    { title: "Profile", placeHolder: "Most sandboxes need Default; your organisation may ship its own profiles" },
  );
  return pick?.value;
}

type NetItem = vscode.QuickPickItem & { kind_?: "preset" | "entry" | "add" | "lanhost" | "addlan" | "lan"; value?: string };

/**
 * Which hosts the sandbox may reach, beyond its profile and agent:
 * presets, single entries, and (with a warning) the whole local network.
 */
async function pickNetwork(c: Agentctl, prev: NetworkChoice, agent: string | undefined): Promise<NetworkChoice | undefined> {
  let presets: { name: string; description: string }[] = [];
  try {
    presets = await c.presets();
  } catch {
    // An older agentctl, or none: entries still work.
  }
  const s = readSettings();
  const entries = [...new Set([...s.allow, ...prev.allow])];
  const items: NetItem[] = [
    { label: "Presets", kind: vscode.QuickPickItemKind.Separator },
    ...presets
      .filter((p) => p.name !== agent)
      .map((p) => ({
        label: p.name,
        description: displaySafe(p.description, 120),
        picked: prev.allowPresets.includes(p.name),
        kind_: "preset" as const,
        value: p.name,
      })),
    { label: "Hosts", kind: vscode.QuickPickItemKind.Separator },
    ...entries.map((e) => {
      // An entry agentctl would refuse while the LAN is blocked is shown
      // unchecked, with the reason, so it can't fail the plan again.
      const problem = lanEntryProblem(e, true);
      return {
        label: problem ? `$(warning) ${e}` : e,
        description: problem ? "needs a port: uncheck, and add it again with one" : undefined,
        detail: problem,
        picked: prev.allow.includes(e) && (!problem || prev.allowLAN),
        kind_: "entry" as const,
        value: e,
      };
    }),
    {
      label: "$(add) Add hosts…",
      description: "host, host:port, 10.1.2.3:8000, https://url",
      kind_: "add" as const,
    },
    { label: "Local network", kind: vscode.QuickPickItemKind.Separator },
    ...(prev.allowLANHosts ?? []).map((h) => ({
      label: h,
      description: "server on your network, by name",
      picked: true,
      kind_: "lanhost" as const,
      value: h,
    })),
    {
      label: "$(add) Add a server on your network, by name…",
      description: "llm.corp.example:443",
      detail: "For a LAN server called by name (TLS checks it). The rest of the LAN stays blocked.",
      kind_: "addlan" as const,
    },
    {
      label: "$(warning) Whole local network (--allow-lan)",
      description: "every private address, every port",
      detail: "Every private address, every port. To reach one machine, add it by name or as IP:port instead.",
      picked: prev.allowLAN,
      kind_: "lan" as const,
    },
  ];
  const picked = await vscode.window.showQuickPick(items, {
    canPickMany: true,
    title: "Network access",
    placeHolder: agent
      ? `Everything else is blocked. ${agent}'s own hosts are added for you.`
      : "Everything not listed is blocked.",
    ignoreFocusOut: true,
  });
  if (!picked) {
    return undefined;
  }
  const choice: NetworkChoice = {
    allowPresets: picked.filter((i) => i.kind_ === "preset").map((i) => i.value!),
    allow: picked.filter((i) => i.kind_ === "entry").map((i) => i.value!),
    allowLAN: picked.some((i) => i.kind_ === "lan"),
    allowLANHosts: picked.filter((i) => i.kind_ === "lanhost").map((i) => i.value!),
  };
  if (picked.some((i) => i.kind_ === "addlan")) {
    const typed = await askLANHosts();
    if (typed === undefined) {
      return undefined;
    }
    choice.allowLANHosts = [...new Set([...(choice.allowLANHosts ?? []), ...typed])];
  }
  if (picked.some((i) => i.kind_ === "add")) {
    const typed = await vscode.window.showInputBox({
      title: "Add hosts",
      prompt:
        "Separate entries with spaces. A machine on your local network: its IP address with ports (10.1.2.3:8000) keeps the rest of the LAN blocked.",
      placeHolder: "inference.corp.example.com:443 10.1.2.3:8000 https://pypi.corp.example.com",
      ignoreFocusOut: true,
      validateInput: (v) => {
        for (const e of splitAllowEntries(v)) {
          const p = allowEntryProblem(e) ?? lanEntryProblem(e, !choice.allowLAN);
          if (p) {
            return p;
          }
        }
        return undefined;
      },
    });
    if (typed === undefined) {
      return undefined;
    }
    choice.allow = [...new Set([...choice.allow, ...splitAllowEntries(typed)])];
  }
  // Checked entries agentctl would refuse: say which, before the plan.
  const refused = choice.allow.map((e) => lanEntryProblem(e, !choice.allowLAN)).filter((p) => p !== undefined);
  if (refused.length > 0) {
    void vscode.window.showWarningMessage(refused.join("\n"));
    return pickNetwork(c, { ...choice, allow: choice.allow.filter((e) => !lanEntryProblem(e, !choice.allowLAN)) }, agent);
  }
  return choice;
}

function withProgress<T>(title: string, fn: () => Promise<T>): Thenable<T> {
  return vscode.window.withProgress({ location: vscode.ProgressLocation.Notification, title: displaySafe(title, 120) }, fn);
}

function log(r: { stdout: string; stderr: string }): void {
  if (r.stdout) {
    output.append(r.stdout);
  }
  if (r.stderr) {
    output.append(r.stderr);
  }
}

function report(e: unknown): void {
  const msg = e instanceof Error ? e.message : String(e);
  if (e instanceof AgentctlError) {
    output.appendLine(`agentctl ${e.args.join(" ")}: exit ${e.code}`);
    output.appendLine(e.stderr);
  }
  void vscode.window.showErrorMessage(displaySafe(msg, 600), "Show Output").then((pick) => {
    if (pick) {
      output.show();
    }
  });
}
