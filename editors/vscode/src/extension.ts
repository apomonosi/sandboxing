import * as vscode from "vscode";
import { Agentctl, ShowFrom, outdatedMessage, validName } from "./agentctl";
import { branchName, displaySafe, protectedFiles, reviewTotals, statusText, taskStage } from "./present";
import { SANDBOX_SCHEME } from "./guestfs";
import { editNetwork } from "./network";
import { EditorRefresher, SandboxFS, SandboxFilesTree, searchSandbox } from "./sandboxfiles";
import { notesFile, notesMarkdown, notesPrompt } from "./notes";
import { ReviewNotes } from "./reviewnotes";
import { readSettings } from "./settings";
import { AgentTerminals } from "./terminals";
import { ChangeDecorations, ChangesTree, Node, SandboxTree } from "./trees";
import { ChangesListing, FileChange, Instance, SecretDecl, Task } from "./types";
import { createOutput, log, output, report, requireTrust, withProgress } from "./ui";
import { applySecrets, askSecret, createWizard, keychainKey } from "./wizard";

const SCHEME = "agentctl-review";

export function activate(context: vscode.ExtensionContext): void {
  createOutput();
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

  // The views redraw from what was loaded, and updateStatus runs on
  // their change events. A refresh asked for while one runs (the timer,
  // a command) waits for it and then runs once more.
  //
  // agentctl's version is checked until it answers: a JSON schema this
  // extension can't read is an error, missing features a warning naming
  // what won't work. Each problem is shown once, not on every refresh.
  let versionChecked = false;
  let versionProblem = "";
  const checkVersion = async (): Promise<void> => {
    let v;
    try {
      v = await client().version();
    } catch (e) {
      const msg = e instanceof Error ? e.message : String(e);
      if (msg !== versionProblem) {
        versionProblem = msg;
        report(e);
      }
      return;
    }
    versionChecked = true;
    versionProblem = "";
    const outdated = outdatedMessage(v);
    if (outdated) {
      output.appendLine(outdated);
      void vscode.window.showWarningMessage(displaySafe(outdated, 600), "How to Update").then((pick) => {
        if (pick) {
          void vscode.commands.executeCommand("agentctl.setup");
        }
      });
    }
  };
  let running: Promise<void> | undefined;
  let again = false;
  const refreshOnce = async (): Promise<void> => {
    if (!versionChecked) {
      await checkVersion();
    }
    await sandboxes.reload();
    await changes.reload();
  };
  const refresh = (): Promise<void> => {
    if (running) {
      again = true;
      return running;
    }
    running = (async () => {
      try {
        do {
          again = false;
          await refreshOnce();
        } while (again);
      } finally {
        running = undefined;
      }
    })();
    return running;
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
        versionProblem = "";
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
    const uncommitted = target?.uncommitted ?? false;
    const ref: FileRef | undefined = target
      ? { listing: target.listing, task: target.task, files: [target.file] }
      : await fileArgs(undefined, nodes, false, "open");
    if (!ref) {
      return;
    }
    const { listing, task } = ref;
    const file = ref.files[0];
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
    } catch (e) {
      // Added or deleted on this side: show it as empty. Logged, since a
      // stopped sandbox looks the same.
      output.appendLine(`${sandbox}/${task}: ${file} (${from}): ${e instanceof Error ? e.message : String(e)}`);
      return "";
    }
  }
}
