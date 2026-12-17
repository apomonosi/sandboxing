import * as vscode from "vscode";
import * as path from "node:path";
import * as fs from "node:fs";
import * as fsp from "node:fs/promises";
import { createHash } from "node:crypto";
import { NoticeGate, Notice, noticeMessage, parseNotices, splitComplete } from "./alerts";
import {
  Agentctl,
  AgentctlError,
  CreateRequest,
  MountRequest,
  ShowFrom,
  allowEntryProblem,
  lanEntryProblem,
  lanHostProblem,
  ruleEntry,
  splitAllowEntries,
  validName,
} from "./agentctl";
import { folderProblem } from "./folders";
import {
  branchName,
  displaySafe,
  formatNetworkChange,
  formatPlan,
  protectedFiles,
  reviewTotals,
  statusText,
  suggestName,
  taskStage,
} from "./present";
import { SANDBOX_SCHEME } from "./guestfs";
import { EditorRefresher, SandboxFS, SandboxFilesTree, searchSandbox } from "./sandboxfiles";
import { notesFile, notesMarkdown, notesPrompt } from "./notes";
import { ReviewNotes } from "./reviewnotes";
import { readSettings } from "./settings";
import { ChangeDecorations, ChangesTree, Node, SandboxTree } from "./trees";
import { ChangesListing, CreatePlan, FileChange, Instance, PlanMount, SecretDecl, Task } from "./types";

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
  const sandboxFs = new SandboxFS(client);
  const files = new SandboxFilesTree(client, () => sandboxes.instances, () => changes.listings());
  const filesView = vscode.window.createTreeView("agentctl.files", { treeDataProvider: files });
  const changesView = vscode.window.createTreeView("agentctl.changes", { treeDataProvider: changes, canSelectMany: true });
  const sandboxesView = vscode.window.createTreeView("agentctl.sandboxes", { treeDataProvider: sandboxes });
  const status = vscode.window.createStatusBarItem("agentctl.status", vscode.StatusBarAlignment.Left, 50);
  status.name = "agentctl";
  status.command = "agentctl.changes.focus";
  context.subscriptions.push(
    output,
    sandboxesView,
    changesView,
    status,
    vscode.window.registerFileDecorationProvider(new ChangeDecorations()),
    filesView,
    vscode.workspace.registerFileSystemProvider(SANDBOX_SCHEME, sandboxFs, { isCaseSensitive: true }),
    new EditorRefresher(sandboxFs, client),
  );

  // What's waiting for you across every review sandbox: in the status bar
  // and as a badge on the agentctl icon.
  const updateStatus = (): void => {
    const listings = changes.listings();
    const t = reviewTotals(listings);
    if (sandboxes.instances.length === 0) {
      status.hide();
      changesView.badge = undefined;
      return;
    }
    status.text = statusText(t);
    status.backgroundColor = t.movedOn > 0 ? new vscode.ThemeColor("statusBarItem.warningBackground") : undefined;
    const md = new vscode.MarkdownString(undefined, true);
    md.appendMarkdown(`**agentctl**: ${sandboxes.instances.length} sandbox(es), ${t.sandboxes} in review mode running\n\n`);
    for (const l of listings) {
      for (const task of l.tasks) {
        md.appendText(`${l.sandbox} / ${task.name}: ${taskStage(task)}\n`);
      }
    }
    if (t.movedOn > 0) {
      md.appendMarkdown("\n$(warning) Your branch has moved on since some tasks started: merging them makes a merge commit.");
    }
    md.appendMarkdown("\n\nClick to open Sandbox Changes.");
    status.tooltip = md;
    status.show();
    const waiting = t.toFetch + t.toMerge;
    changesView.badge = waiting > 0 ? { value: waiting, tooltip: `${t.toFetch} task(s) to fetch, ${t.toMerge} to merge` } : undefined;
  };
  context.subscriptions.push(
    changes.onDidChangeTreeData(updateStatus),
    sandboxes.onDidChangeTreeData(updateStatus),
    changes.onDidChangeTreeData(() => files.update()),
    sandboxes.onDidChangeTreeData(() => files.update()),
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
    updateStatus();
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

  const terminals = new AgentTerminals(context, () => changes.redraw());
  changes.isWaiting = (sandbox, task) => terminals.isWaiting(sandbox, task);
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

  // Every command takes its target from where it was run: the item
  // clicked (inline or right-click, with the multi-selection), else the
  // selection in the views (Command Palette, keybinding), else a picker.
  const selected = (): Node | undefined => changesView.selection[0] ?? sandboxesView.selection[0];
  const sandboxArg = async (n: Node | undefined, want: (i: Instance) => boolean, what: string): Promise<string | undefined> => {
    const from = n ?? selected();
    const name = from ? sandboxNameOf(from) : undefined;
    if (name) {
      return name;
    }
    const fits = sandboxes.instances.filter(want);
    if (fits.length === 1) {
      return fits[0].name;
    }
    if (fits.length === 0) {
      throw new Error(`no sandbox to ${what}`);
    }
    const pick = await vscode.window.showQuickPick(
      fits.map((i) => ({ label: displaySafe(i.name), description: `${i.status} · ${i.mode}`, name: i.name })),
      { title: `Sandbox to ${what}` },
    );
    return pick?.name;
  };
  const taskArg = async (n: Node | undefined, what: string, want: (t: Task) => boolean = () => true): Promise<TaskRef | undefined> => {
    const from = n ?? selected();
    if (from && "task" in from && "listing" in from) {
      return { listing: from.listing, task: from.task };
    }
    const all = changes.listings().flatMap((listing) => listing.tasks.filter(want).map((task) => ({ listing, task })));
    if (all.length === 1) {
      return all[0];
    }
    if (all.length === 0) {
      throw new Error(`no task to ${what} in a running review sandbox`);
    }
    const pick = await vscode.window.showQuickPick(
      all.map((r) => ({
        label: displaySafe(r.task.name),
        description: `${displaySafe(r.listing.sandbox)} · ${taskStage(r.task)}`,
        ref: r,
      })),
      { title: `Task to ${what}` },
    );
    return pick?.ref;
  };
  /** The changed files a command acts on: the clicked or selected ones, of one task. */
  const fileArgs = async (n: Node | undefined, nodes: Node[] | undefined, uncommitted: boolean, what: string): Promise<FileRef | undefined> => {
    let picked = (nodes && nodes.length > 0 ? nodes : n ? [n] : [...changesView.selection]).filter(
      (x): x is Extract<Node, { kind: "file" }> => x.kind === "file" && x.uncommitted === uncommitted,
    );
    if (picked.length > 0) {
      const first = picked[0];
      picked = picked.filter((x) => x.listing.sandbox === first.listing.sandbox && x.task.name === first.task.name);
      return { listing: first.listing, task: first.task, files: picked.map((x) => x.file) };
    }
    const ref = await taskArg(undefined, what, (t) => (uncommitted ? t.uncommitted : t.files).length > 0);
    if (!ref) {
      return undefined;
    }
    const files = await vscode.window.showQuickPick(
      (uncommitted ? ref.task.uncommitted : ref.task.files).map((f) => ({
        label: displaySafe(f.path),
        description: f.protected ? `${f.status} · PROTECTED` : f.status,
        file: f,
      })),
      { title: `Files to ${what}`, canPickMany: uncommitted },
    );
    if (!files) {
      return undefined;
    }
    const list = Array.isArray(files) ? files : [files];
    return list.length > 0 ? { ...ref, files: list.map((f) => f.file) } : undefined;
  };

  register("agentctl.refresh", refresh);
  register("agentctl.walkthrough", () =>
    vscode.commands.executeCommand("workbench.action.openWalkthrough", `${context.extension.id}#gettingStarted`, false),
  );
  register("agentctl.setup", () =>
    vscode.env.openExternal(vscode.Uri.parse("https://github.com/apomonosi/sandboxing/blob/main/docs/user/installation.md")),
  );

  const startSandbox = (name: string): Thenable<void> =>
    withProgress(`Starting ${name}`, async () => {
      log(await client().start(name));
      await refresh();
    });
  register("agentctl.start", async (n?: Node) => {
    const name = await sandboxArg(n, (i) => i.status !== "running", "start");
    if (name) {
      await startSandbox(name);
    }
  });
  register("agentctl.stop", async (n?: Node) => {
    const name = await sandboxArg(n, (i) => i.status === "running", "stop");
    if (!name) {
      return;
    }
    await withProgress(`Stopping ${name}`, async () => {
      log(await client().stop(name));
      await refresh();
    });
  });
  register("agentctl.delete", async (n?: Node) => {
    const name = await sandboxArg(n, () => true, "delete");
    if (!name) {
      return;
    }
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
  register("agentctl.status", async (n?: Node) => {
    const name = await sandboxArg(n, () => true, "show");
    if (!name) {
      return;
    }
    const inst = await client().status(name);
    output.appendLine(JSON.stringify(inst, null, 2));
    output.show(true);
  });
  register("agentctl.shell", async (n?: Node) => {
    const name = await sandboxArg(n, (i) => i.status === "running", "open a shell in");
    if (!name) {
      return;
    }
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

  register("agentctl.editNetwork", async (n?: Node) => {
    const name = await sandboxArg(n, () => true, "change the network access of");
    if (name) {
      await editNetwork(client(), name);
    }
  });
  register("agentctl.setSecret", async (n?: Node) => {
    const name = await sandboxArg(n, (i) => i.status === "running", "set a secret in");
    if (!name) {
      return;
    }
    const c = client();
    const listing = await c.secrets(name);
    type Item = vscode.QuickPickItem & { decl?: SecretDecl; other?: boolean };
    const items: Item[] = listing.secrets.map((s) => ({
      label: `$(key) ${s.name}`,
      description: s.set === undefined ? undefined : s.set ? "set" : "not set",
      detail: s.declared ? (s.description ? displaySafe(s.description) : undefined) : "not declared by a profile",
      decl: { name: s.name, description: s.description },
    }));
    items.push({ label: "$(add) Another secret…", other: true });
    const picked = await vscode.window.showQuickPick(items, { title: `Secret to set in ${displaySafe(name)}` });
    if (!picked) {
      return;
    }
    let decl = picked.decl;
    if (picked.other) {
      const secret = await vscode.window.showInputBox({
        title: "Secret name",
        prompt: "Upper-case letters, digits and _; read in the sandbox from ~/.agentctl/secrets/<NAME>",
        validateInput: (v) => (/^[A-Z][A-Z0-9_]{0,63}$/.test(v) ? undefined : "e.g. LITELLM_API_KEY"),
      });
      if (!secret) {
        return;
      }
      decl = { name: secret };
    }
    if (!decl) {
      return;
    }
    const value = await askSecret(context.secrets, name, decl);
    if (value === undefined || value === "skip") {
      return;
    }
    await withProgress(`Setting ${decl.name} in ${name}`, async () => {
      log(await c.setSecret(name, decl.name, value));
    });
  });
  register("agentctl.syncModels", async (n?: Node) => {
    const name = await sandboxArg(n, (i) => i.status === "running" && i.modelProviders.length > 0, "refresh the models of");
    if (!name) {
      return;
    }
    const res = await withProgress(`Fetching the models for ${name}`, () => client().modelsSync(name));
    for (const p of res.providers) {
      log({ stdout: `${p.id}: ${p.models.length} model(s)${p.models.length > 0 ? ": " + p.models.join(", ") : ""}${p.note ? ` (${p.note})` : ""}\n`, stderr: "" });
    }
    const written = res.files.filter((f) => f.written).map((f) => `~/${f.path}`);
    const problems = [...res.providers.filter((p) => p.note).map((p) => `${p.id}: ${p.note}`), ...res.files.filter((f) => f.note).map((f) => `~/${f.path}: ${f.note}`)];
    const total = res.providers.reduce((n, p) => n + p.models.length, 0);
    const msg = `${displaySafe(name)}: ${total} model(s)${written.length > 0 ? `, written to ${written.join(", ")}` : ""}.`;
    if (problems.length > 0) {
      void vscode.window.showWarningMessage(`${msg} ${displaySafe(problems.join(" · "), 500)}`);
    } else {
      void vscode.window.showInformationMessage(msg);
    }
  });
  register("agentctl.forgetSecret", async () => {
    const secret = await vscode.window.showInputBox({
      title: "Forget a secret saved in your keychain",
      prompt: "Its name, e.g. LITELLM_API_KEY. Sandboxes that have it keep it.",
      validateInput: (v) => (/^[A-Z][A-Z0-9_]{0,63}$/.test(v) ? undefined : "e.g. LITELLM_API_KEY"),
    });
    if (secret) {
      await context.secrets.delete(keychainKey(secret));
      void vscode.window.showInformationMessage(`${secret} is no longer in your keychain.`);
    }
  });
  register("agentctl.create", async () => {
    const made = await createWizard(client, refresh, context.workspaceState, context.globalState, context.secrets);
    if (!made) {
      return;
    }
    // create --agent leaves it running: its secrets can go in now, before
    // the agent is opened.
    let secretsGiven = made.secrets.size === 0;
    if (!secretsGiven && (await client().status(made.name)).status === "running") {
      await applySecrets(client(), made.name, made.secrets);
      secretsGiven = true;
    }
    if (made.agent) {
      // The agent terminal runs the agent installed here, without asking.
      await context.workspaceState.update(`agent:${made.name}`, made.agent);
    }
    const startAndOpen = "Start and Open Agent";
    const pick = await vscode.window.showInformationMessage(
      made.mode === "review"
        ? `Sandbox ${displaySafe(made.name)} is created. Starting it clones your project into it; the agent then works on task "default" (branch agent/default).`
        : `Sandbox ${displaySafe(made.name)} is created.`,
      ...(made.mode === "review" && made.agent ? [startAndOpen] : ["Start"]),
    );
    if (pick === startAndOpen || pick === "Start") {
      await startSandbox(made.name);
      if (!secretsGiven) {
        await applySecrets(client(), made.name, made.secrets);
        secretsGiven = true;
      }
    }
    if (!secretsGiven) {
      void vscode.window.showInformationMessage(
        `${[...made.secrets.keys()].join(", ")} not set: the sandbox isn't running. Start it, then use Set Secret….`,
      );
    }
    if (pick === startAndOpen) {
      const listing = changes.listing(made.name);
      const task = listing?.tasks.find((t) => t.name === "default") ?? listing?.tasks[0];
      if (listing && task) {
        await terminals.open(client(), listing, task);
      }
    }
  });

  register("agentctl.newTask", async (n?: Node) => {
    const name = await sandboxArg(
      n,
      (i) => i.mode === "review" && i.status === "running",
      "start a task in",
    );
    if (!name) {
      return;
    }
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

  register("agentctl.files.refresh", () => files.refresh());

  register("agentctl.searchSandbox", async (n?: Parameters<SandboxFilesTree["folderOf"]>[0]) => {
    let folder = files.folderOf(n);
    if (!folder) {
      const all = files.folders();
      if (all.length === 0) {
        void vscode.window.showInformationMessage("No sandbox is running: start one to search its files.");
        return;
      }
      const picked =
        all.length === 1
          ? { folder: all[0] }
          : await vscode.window.showQuickPick(
              all.map((f) => ({ label: displaySafe(f.label), description: displaySafe(f.path), folder: f })),
              { title: "Search which folder in the sandbox?" },
            );
      if (!picked) {
        return;
      }
      folder = picked.folder;
    }
    await searchSandbox(client(), folder);
  });

  register("agentctl.openAgent", async (n?: Node) => {
    const ref = await taskArg(n, "open the agent for");
    if (ref) {
      await terminals.open(client(), ref.listing, ref.task);
    }
  });

  const notes = new ReviewNotes(() => changes.listings(), SCHEME, SANDBOX_SCHEME);
  context.subscriptions.push(notes);
  register("agentctl.notes.add", (reply: vscode.CommentReply) => notes.add(reply));
  register("agentctl.notes.delete", (c: vscode.Comment) => notes.deleteNote(c));
  register("agentctl.notes.deleteThread", (t: vscode.CommentThread) => notes.deleteThread(t));
  register("agentctl.notes.send", async (arg?: Node | vscode.CommentThread) => {
    let ref: TaskRef | undefined;
    if (arg && "uri" in arg && "comments" in arg) {
      const where = notes.threadTarget(arg);
      const listing = where && changes.listing(where.sandbox);
      const task = listing?.tasks.find((t) => t.name === where?.task);
      if (!listing || !task) {
        throw new Error("this note's task isn't in a running review sandbox any more");
      }
      ref = { listing, task };
    } else {
      ref = await taskArg(arg, "send review notes to", (t) => notes.count(changes.listings().find((l) => l.tasks.includes(t))?.sandbox ?? "", t.name) > 0);
    }
    if (!ref) {
      return;
    }
    const { listing, task } = ref;
    const { notes: list, threads } = notes.collect(listing.sandbox, task.name);
    if (list.length === 0) {
      void vscode.window.showInformationMessage(
        `No notes on ${displaySafe(task.name)} yet: in one of its diffs, click + beside a line on the right to write one.`,
      );
      return;
    }
    const file = notesFile(task.name);
    await client().filesWrite(listing.sandbox, file, new TextEncoder().encode(notesMarkdown(task.name, list)), false);
    for (const t of threads) {
      notes.deleteThread(t);
    }
    await terminals.type(client(), listing, task, notesPrompt(task.name, list.length));
    void vscode.window.showInformationMessage(
      `${list.length === 1 ? "1 note" : `${list.length} notes`} written to ${file} in ${displaySafe(listing.sandbox)}; the request to read them is typed into the agent's prompt. Press Enter there to send it.`,
    );
  });

  register("agentctl.deleteTask", async (n?: Node) => {
    const ref = await taskArg(n, "delete");
    if (!ref) {
      return;
    }
    const { listing, task } = ref;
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

  register("agentctl.fetch", async (n?: Node) => {
    requireTrust();
    const ref = await taskArg(n, "fetch", (t) => taskStage(t) === "toFetch");
    if (!ref) {
      return;
    }
    const { listing, task } = ref;
    await withProgress(`Fetching ${task.name}`, async () => {
      log(await client().fetch(listing.sandbox, task.name));
      await refresh();
    });
    const now = changes.listing(listing.sandbox)?.tasks.find((t) => t.name === task.name) ?? task;
    const pick = await vscode.window.showInformationMessage(
      `Fetched task ${displaySafe(task.name)} into ${now.hostRef}. Your branch and files are unchanged until you merge.`,
      "Review Changes",
      "Merge…",
    );
    const fresh: TaskRef = { listing: changes.listing(listing.sandbox) ?? listing, task: now };
    if (pick === "Review Changes") {
      await reviewTask(fresh);
    } else if (pick === "Merge…") {
      await vscode.commands.executeCommand("agentctl.merge", { kind: "task", ...fresh });
    }
  });

  register("agentctl.review", async (n?: Node) => {
    const ref = await taskArg(n, "review", (t) => t.files.length > 0);
    if (ref) {
      await reviewTask(ref);
    }
  });

  register("agentctl.merge", async (n?: Node) => {
    requireTrust();
    const ref = await taskArg(n, "merge", (t) => t.commits.length > 0 && !t.merged);
    if (!ref) {
      return;
    }
    const { listing, task } = ref;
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
      await refresh();
    });
    const pick = await vscode.window.showInformationMessage(
      `Merged task ${displaySafe(task.name)} into ${into}${how.mergeCommit ? " with a merge commit" : ""}.`,
      "Open Source Control",
      "New Task…",
    );
    if (pick === "Open Source Control") {
      await vscode.commands.executeCommand("workbench.view.scm");
    } else if (pick === "New Task…") {
      await vscode.commands.executeCommand("agentctl.newTask", { kind: "reviewSandbox", inst: { name: listing.sandbox } });
    }
  });

  register("agentctl.openDiff", async (n?: Node, nodes?: Node[]) => {
    const target = n?.kind === "file" ? n : undefined;
    let uncommitted = target?.uncommitted ?? false;
    let ref: FileRef | undefined;
    if (target) {
      ref = { listing: target.listing, task: target.task, files: [target.file] };
    } else {
      ref = (await fileArgs(undefined, nodes, false, "open")) ?? undefined;
    }
    if (!ref) {
      return;
    }
    const { listing, task } = ref;
    const file = ref.files[0];
    uncommitted = target ? uncommitted : false;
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

  register("agentctl.apply", async (n?: Node, nodes?: Node[]) => {
    requireTrust();
    const ref = await fileArgs(n, nodes, true, "accept into your workspace");
    if (!ref) {
      return;
    }
    const prot = ref.files.filter((f) => f.protected);
    let allowProtected = false;
    if (prot.length > 0) {
      const ok = await vscode.window.showWarningMessage(
        prot.length === 1
          ? `${displaySafe(prot[0].path)} is a protected path (${displaySafe(prot[0].protected ?? "")}).`
          : `${prot.length} of these files are protected paths.`,
        {
          modal: true,
          detail:
            "Tools on your machine run or read them. Accept them only if you've read the change.\n\n" +
            prot.map((f) => `  ${displaySafe(f.path)}`).join("\n"),
        },
        "Accept Anyway",
      );
      if (ok !== "Accept Anyway") {
        return;
      }
      allowProtected = true;
    }
    log(await client().apply(ref.listing.sandbox, ref.task.name, ref.files.map((f) => f.path), allowProtected));
    await refresh();
    void vscode.window.showInformationMessage(
      ref.files.length === 1
        ? `Copied ${displaySafe(ref.files[0].path)} into your workspace, uncommitted.`
        : `Copied ${ref.files.length} files into your workspace, uncommitted.`,
    );
  });

  register("agentctl.discard", async (n?: Node, nodes?: Node[]) => {
    const ref = await fileArgs(n, nodes, true, "discard in the sandbox");
    if (!ref) {
      return;
    }
    const ok = await vscode.window.showWarningMessage(
      ref.files.length === 1
        ? `Discard the sandbox's uncommitted change to ${displaySafe(ref.files[0].path)}?`
        : `Discard the sandbox's uncommitted changes to ${ref.files.length} files?`,
      { modal: true, detail: "This changes the task's worktree in the sandbox, not your files." },
      "Discard",
    );
    if (ok !== "Discard") {
      return;
    }
    log(await client().discard(ref.listing.sandbox, ref.task.name, ref.files.map((f) => f.path)));
    await refresh();
  });

  register("agentctl.revealFolder", async (n?: Node) => {
    if (n?.kind === "mount") {
      await vscode.commands.executeCommand("revealFileInOS", vscode.Uri.file(n.mount.host_path));
    }
  });
  register("agentctl.copyFolderPath", async (n?: Node) => {
    if (n?.kind === "mount") {
      await vscode.env.clipboard.writeText(n.mount.host_path);
    }
  });
  register("agentctl.openFolderInNewWindow", async (n?: Node) => {
    if (n?.kind === "mount") {
      await vscode.commands.executeCommand("vscode.openFolder", vscode.Uri.file(n.mount.host_path), { forceNewWindow: true });
    }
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

interface TaskRef {
  listing: ChangesListing;
  task: Task;
}

interface FileRef extends TaskRef {
  files: FileChange[];
}

/** The sandbox a node belongs to, whichever view it's in. */
function sandboxNameOf(n: Node): string | undefined {
  switch (n.kind) {
    case "sandbox":
    case "reviewSandbox":
    case "mount":
      return n.inst.name;
    case "task":
    case "next":
    case "group":
    case "file":
      return n.listing.sandbox;
    default:
      return undefined;
  }
}

/**
 * Every changed file of a task, side by side from the task's start to its
 * last commit, in one multi-file diff editor (as Source Control does).
 */
async function reviewTask(ref: TaskRef): Promise<void> {
  const { listing, task } = ref;
  if (task.files.length === 0) {
    void vscode.window.showInformationMessage(`Task ${displaySafe(task.name)} has no committed changes yet.`);
    return;
  }
  const resources = task.files.map((f) => [
    reviewUri(listing.sandbox, task.name, f.path, "tip"),
    reviewUri(listing.sandbox, task.name, f.path, "base"),
    reviewUri(listing.sandbox, task.name, f.path, "tip"),
  ]);
  try {
    await vscode.commands.executeCommand("vscode.changes", `${displaySafe(task.name, 40)}: start ↔ last commit`, resources);
  } catch {
    // An older VS Code without the multi-file diff editor: the first file.
    const f = task.files[0];
    await vscode.commands.executeCommand(
      "vscode.diff",
      reviewUri(listing.sandbox, task.name, f.path, "base"),
      reviewUri(listing.sandbox, task.name, f.path, "tip"),
      displaySafe(f.path, 80),
    );
  }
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
    const notifyFile = s.agentAlerts !== "off" && (await client.supportsNotifyFile()) ? await this.notifyFile(key) : undefined;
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

interface Created {
  name: string;
  mode: CreateRequest["mode"];
  agent?: string;
  /** Secret values to give the sandbox once it runs; held in memory only. */
  secrets: Map<string, string>;
}

/** The agents a profile allows, or undefined when it doesn't restrict them. */
async function profileAgents(c: Agentctl, name: string, image: string, profile: string): Promise<string[] | undefined> {
  try {
    const probe = await c.plan({ name, image, mode: "isolated", profiles: profile ? [profile] : [], mounts: [] });
    return probe.agents;
  } catch {
    return undefined; // the plan step reports what's wrong
  }
}

/** The agent to install: a name, undefined for none, null for a cancel. */
async function pickAgent(
  commands: Record<string, string[]>,
  allowed: string[] | undefined,
  profile: string,
): Promise<string | undefined | null> {
  const names = Object.keys(commands).filter((a) => !allowed || allowed.includes(a));
  const items: vscode.QuickPickItem[] = [
    ...names.map((a) => ({ label: a })),
    { label: "None", description: "install an agent yourself" },
  ];
  const pick = await vscode.window.showQuickPick(items, {
    title: "Agent to install in the sandbox",
    placeHolder: allowed
      ? `Profile ${displaySafe(profile)} allows only ${allowed.length > 0 ? allowed.join(", ") : "no agent"}: its code stays with its own models`
      : undefined,
  });
  if (!pick) {
    return null;
  }
  return pick.label === "None" ? undefined : pick.label;
}

/** Where "Remember" keeps a secret: the OS keychain, by secret name. */
const keychainKey = (secret: string): string => `agentctl.secret.${secret}`;

/**
 * Asks for one secret's value: from the keychain if you saved it there,
 * else typed into a password box. "skip" leaves it unset; undefined is
 * a cancel.
 */
async function askSecret(
  store: vscode.SecretStorage,
  sandbox: string,
  decl: SecretDecl,
): Promise<string | "skip" | undefined> {
  const key = keychainKey(decl.name);
  const saved = await store.get(key);
  if (saved) {
    const pick = await vscode.window.showQuickPick(
      [
        { label: "$(key) Use the saved value", detail: "From your keychain, where you asked VS Code to remember it", id: "saved" },
        { label: "$(edit) Enter a new value", id: "new" },
        { label: "Skip for now", detail: "Set it later with Set Secret…", id: "skip" },
      ],
      { title: `${decl.name} for ${displaySafe(sandbox)}`, placeHolder: decl.description ? displaySafe(decl.description) : undefined, ignoreFocusOut: true },
    );
    if (!pick || pick.id === "skip") {
      return pick ? "skip" : undefined;
    }
    if (pick.id === "saved") {
      return saved;
    }
  }
  const value = await vscode.window.showInputBox({
    title: `${decl.name} for ${displaySafe(sandbox)}`,
    prompt:
      (decl.description ? `${displaySafe(decl.description)}. ` : "") +
      "Written into the sandbox as ~/.agentctl/secrets/" +
      decl.name +
      ", where the agent can read it: use a key you can revoke. Leave empty to skip.",
    password: true,
    ignoreFocusOut: true,
  });
  if (value === undefined) {
    return undefined;
  }
  if (value.trim() === "") {
    return "skip";
  }
  const remember = await vscode.window.showQuickPick(
    [
      { label: "Don't remember it", detail: "VS Code passes it to the sandbox and forgets it", id: "no" },
      { label: "$(key) Remember in my keychain", detail: `Offered again for ${decl.name} in other sandboxes`, id: "yes" },
    ],
    { title: `Remember ${decl.name}?`, ignoreFocusOut: true },
  );
  if (!remember) {
    return undefined;
  }
  if (remember.id === "yes") {
    await store.store(key, value);
  }
  return value;
}

/** Gives a running sandbox its secrets; reports, never echoes, each. */
async function applySecrets(c: Agentctl, name: string, secrets: Map<string, string>): Promise<void> {
  for (const [secret, value] of secrets) {
    try {
      log(await c.setSecret(name, secret, value));
    } catch (e) {
      void vscode.window.showErrorMessage(
        `Couldn't set ${secret} in ${displaySafe(name)}: ${displaySafe(e instanceof Error ? e.message : String(e), 400)}. Try Set Secret… once it runs.`,
      );
    }
  }
}

async function createWizard(
  client: () => Agentctl,
  refresh: () => Promise<void>,
  state: vscode.Memento,
  global: vscode.Memento,
  store: vscode.SecretStorage,
): Promise<Created | undefined> {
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
  const c = client();
  const image = s.defaultImage || (await pickImage(c, global));
  if (!image) {
    return;
  }

  let profile = await pickProfile(c);
  if (profile === undefined) {
    return;
  }

  // Folders besides the project: the profile's own (a team's scratch or
  // data directory, the default profile's workspace) and any you add.
  const folderKey = `folders:${project}`;
  let dataFolders = await pickFolders(c, { name, image, profile, project }, state.get<FolderChoice>(folderKey));
  if (!dataFolders) {
    return;
  }

  // Asked after the profile: an on-premise profile allows only the
  // agents that use its own models, and only those are offered.
  const allowedAgents = await profileAgents(c, name, image, profile);
  const agent = await pickAgent(s.agentCommands, allowedAgents, profile);
  if (agent === null) {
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
    req = { name, image, project, mode: mode.value, agent, profiles: profile ? [profile] : [], ...net, mounts: dataFolders.mounts };
    try {
      plan = await c.plan(req);
      break;
    } catch (e) {
      const again = await vscode.window.showErrorMessage(
        displaySafe(e instanceof Error ? e.message : String(e), 600),
        { modal: true },
        "Edit Network Access",
        "Edit Folders",
        "Choose Another Profile",
      );
      if (again === "Choose Another Profile") {
        const other = await pickProfile(c);
        if (other === undefined) {
          return;
        }
        profile = other;
        // Its own folders may differ: ask again.
        const f = await pickFolders(c, { name, image, profile, project }, dataFolders);
        if (!f) {
          return;
        }
        dataFolders = f;
      } else if (again === "Edit Folders") {
        const other = await pickFolders(c, { name, image, profile, project }, dataFolders);
        if (!other) {
          return;
        }
        dataFolders = other;
      } else if (again !== "Edit Network Access") {
        return;
      }
    }
  }
  await state.update(netKey, net);
  await state.update(folderKey, dataFolders);
  const ok = await vscode.window.showWarningMessage(
    `Create sandbox ${displaySafe(name)}?`,
    { modal: true, detail: formatPlan(plan) },
    "Create",
  );
  if (ok !== "Create") {
    return;
  }
  // Asked before anything is created, so a cancel leaves nothing behind.
  // The values stay in memory until the sandbox runs.
  const secrets = new Map<string, string>();
  for (const decl of plan.secrets) {
    const v = await askSecret(store, name, decl);
    if (v === undefined) {
      return;
    }
    if (v !== "skip") {
      secrets.set(decl.name, v);
    }
  }
  await withProgress(`Creating ${name}${agent ? ` and installing ${agent}` : ""}`, async () => {
    log(await c.create(req));
    await refresh();
  });
  return { name, mode: mode.value, agent, secrets };
}

/**
 * A quick pick of images where typing a reference that isn't listed offers
 * it as the first choice, rather than "No matching results".
 */
function pickOrType<T extends vscode.QuickPickItem & { ref?: string }>(items: T[], provider: string): Promise<T | undefined> {
  return new Promise((resolve) => {
    const qp = vscode.window.createQuickPick<T>();
    qp.title = provider ? `Image (${provider})` : "Image";
    qp.placeholder = "Pick one, or type an image reference. Set agentctl.defaultImage to skip this step.";
    qp.matchOnDescription = true;
    qp.matchOnDetail = true;
    qp.items = items;
    let done = false;
    const finish = (v: T | undefined): void => {
      if (!done) {
        done = true;
        resolve(v);
        qp.dispose();
      }
    };
    qp.onDidChangeValue((value) => {
      const typed = value.trim();
      const listed = items.some((i) => i.ref === typed);
      const typedItem = { label: `$(arrow-right) Use ${displaySafe(typed, 120)}`, detail: "The image reference you typed", ref: typed, alwaysShow: true } as T;
      qp.items = typed && !listed && !/\s/.test(typed) ? [typedItem, ...items] : items;
    });
    qp.onDidAccept(() => finish(qp.selectedItems[0]));
    qp.onDidHide(() => finish(undefined));
    qp.show();
  });
}

/**
 * The image to create from, in the backend's own spelling: agentctl lists
 * the common ones for the backend in use (and, for Lima, the templates
 * the installed Lima has). Another reference can still be typed.
 */
async function pickImage(c: Agentctl, global: vscode.Memento): Promise<string | undefined> {
  type ImageItem = vscode.QuickPickItem & { ref?: string; other?: boolean };
  let items: ImageItem[] = [];
  let provider = "";
  try {
    const sug = await c.images();
    provider = sug.provider;
    const last = global.get<string>(`image:${provider}`);
    const common = sug.images.filter((i) => i.source === "agentctl");
    const more = sug.images.filter((i) => i.source !== "agentctl");
    const item = (i: (typeof sug.images)[number]): ImageItem => ({
      label: `${i.recommended ? "$(star-full) " : ""}${displaySafe(i.label)}`,
      description: displaySafe(i.ref),
      detail: [i.ref === last ? "last used" : "", i.recommended ? "recommended" : "", i.description ? displaySafe(i.description) : ""]
        .filter(Boolean)
        .join(" · ") || undefined,
      ref: i.ref,
    });
    const lastItem = last && !sug.images.some((i) => i.ref === last) ? [{ label: displaySafe(last), description: "last used", ref: last }] : [];
    items = [
      { label: `Common images for ${provider}`, kind: vscode.QuickPickItemKind.Separator },
      ...lastItem,
      ...common.map(item),
      ...(more.length > 0 ? [{ label: `Also in your ${provider}`, kind: vscode.QuickPickItemKind.Separator }, ...more.map(item)] : []),
      { label: "", kind: vscode.QuickPickItemKind.Separator },
    ];
    if (sug.note) {
      output.appendLine(`agentctl image suggest: ${sug.note}`);
    }
  } catch (e) {
    output.appendLine(`agentctl image suggest: ${e instanceof Error ? e.message : String(e)}`);
  }
  items.push({ label: "$(edit) Another image…", detail: "Any reference your backend takes", other: true, alwaysShow: true });
  const picked = items.length === 1 ? items[0] : await pickOrType(items, provider);
  if (!picked) {
    return undefined;
  }
  let ref = picked.ref;
  if (picked.other) {
    ref = (
      await vscode.window.showInputBox({
        title: provider ? `Image (${provider})` : "Image",
        prompt:
          provider === "lima"
            ? "A Lima template (template://debian-12; `limactl create --list-templates` lists them), a URL, or a template file"
            : provider === "incus"
              ? "An Incus image, e.g. images:ubuntu/24.04 (`incus image list images:` lists them)"
              : "e.g. images:ubuntu/24.04 (Incus) or template://ubuntu-lts (Lima)",
      })
    )?.trim();
  }
  if (!ref) {
    return undefined;
  }
  if (provider) {
    await global.update(`image:${provider}`, ref);
  }
  return ref;
}

/** The folders step's answer, remembered per project. */
interface FolderChoice {
  mounts: MountRequest[];
  /** Profile folders that were left out, by host path. */
  droppedProfile: string[];
}

type FolderItem = vscode.QuickPickItem & { mount?: MountRequest; fromProfile?: boolean; add?: "scratch" | "cases" };

/**
 * Host folders the sandbox may use besides the project: the profile's
 * (shown as agentctl would resolve them) and ones you add, writable for
 * scratch output or read-only for test cases. Each is mounted at the
 * same path in the sandbox as on your machine, so a path the agent
 * prints opens here as it is.
 */
async function pickFolders(
  c: Agentctl,
  base: { name: string; image: string; profile: string; project: string },
  prev: FolderChoice | undefined,
): Promise<FolderChoice | undefined> {
  let profileMounts: PlanMount[] = [];
  try {
    // What the profile mounts by itself: a plan with its mounts kept.
    const probe = await c.plan({
      name: base.name,
      image: base.image,
      mode: "isolated",
      profiles: base.profile ? [base.profile] : [],
      mounts: "profile",
    });
    profileMounts = probe.mounts.filter((m) => !m.review);
  } catch (e) {
    output.appendLine(`agentctl: couldn't read the profile's folders: ${e instanceof Error ? e.message : String(e)}`);
  }
  const dropped = new Set(prev?.droppedProfile ?? []);
  const own = (prev?.mounts ?? []).filter((m) => !profileMounts.some((p) => p.hostPath === m.host));
  const describe = (m: MountRequest): string =>
    `${m.guest && m.guest !== m.host ? `→ ${m.guest}` : "same path in the sandbox"} · ${m.writable ? "writable" : "read-only"}`;
  for (;;) {
    const items: FolderItem[] = [];
    if (profileMounts.length > 0) {
      items.push({ label: "From the profile", kind: vscode.QuickPickItemKind.Separator });
      for (const m of profileMounts) {
        const mount = { host: m.hostPath, guest: m.guestPath, writable: m.writable };
        items.push({
          label: `$(${m.writable ? "folder-opened" : "folder-library"}) ${displaySafe(m.hostPath)}`,
          description: describe(mount),
          detail: m.guestPath === "/workspace" ? "A workspace of the sandbox's own, for scratch files" : undefined,
          picked: !dropped.has(m.hostPath),
          mount,
          fromProfile: true,
        });
      }
    }
    items.push({ label: "Your folders", kind: vscode.QuickPickItemKind.Separator });
    for (const m of own) {
      items.push({
        label: `$(${m.writable ? "folder-opened" : "folder-library"}) ${displaySafe(m.host)}`,
        description: describe(m),
        picked: true,
        mount: m,
      });
    }
    items.push(
      {
        label: "$(new-folder) Add a scratch folder (writable)…",
        detail: "For outputs you open here, e.g. post-processed results for ParaView. Pick one outside any git repository.",
        add: "scratch",
      },
      {
        label: "$(folder-library) Add a folder of test cases (read-only)…",
        detail: "Large inputs the agent reads but can't change: meshes, reference cases.",
        add: "cases",
      },
    );
    const picked = await vscode.window.showQuickPick(items, {
      canPickMany: true,
      title: `Folders ${displaySafe(base.name)} can use besides the project`,
      placeHolder: "Nothing else on your machine is visible to the sandbox. Uncheck a folder to leave it out.",
      ignoreFocusOut: true,
    });
    if (!picked) {
      return undefined;
    }
    const chosen = picked.filter((i) => i.mount).map((i) => i.mount!);
    const addKinds = picked.filter((i) => i.add).map((i) => i.add!);
    // Kept own folders stay; unchecked ones go.
    own.splice(0, own.length, ...chosen.filter((m) => !profileMounts.some((p) => p.hostPath === m.host)));
    dropped.clear();
    for (const m of profileMounts) {
      if (!chosen.some((x) => x.host === m.hostPath)) {
        dropped.add(m.hostPath);
      }
    }
    if (addKinds.length === 0) {
      return { mounts: chosen, droppedProfile: [...dropped] };
    }
    for (const kind of addKinds) {
      const writable = kind === "scratch";
      const uris = await vscode.window.showOpenDialog({
        canSelectFolders: true,
        canSelectFiles: false,
        canSelectMany: false,
        openLabel: writable ? "Use as Scratch Folder" : "Use as Test Cases",
        title: writable ? "Scratch folder (the sandbox can write here)" : "Test cases (read-only in the sandbox)",
      });
      const dir = uris?.[0]?.fsPath;
      if (!dir) {
        continue;
      }
      const problem = folderProblem(path.resolve(dir), base.project, writable);
      if (problem) {
        void vscode.window.showErrorMessage(displaySafe(problem, 600));
        continue;
      }
      if (![...profileMounts.map((m) => m.hostPath), ...own.map((m) => m.host)].includes(dir)) {
        own.push({ host: dir, writable });
      }
    }
    // Back to the list, to show what was added.
  }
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
