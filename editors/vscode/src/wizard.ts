// The create wizard: folder, name, mode, image, profile, data folders,
// agent and network access, then the resolved plan to confirm, then the
// secrets the profiles ask for.

import * as vscode from "vscode";
import * as path from "node:path";
import { Agentctl, CreateRequest, MountRequest, validName } from "./agentctl";
import { folderProblem } from "./folders";
import { NetworkChoice, pickNetwork } from "./network";
import { displaySafe, formatPlan, suggestName } from "./present";
import { readSettings } from "./settings";
import { CreatePlan, PlanMount, SecretDecl } from "./types";
import { log, output, requireTrust, withProgress } from "./ui";

export interface Created {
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
export const keychainKey = (secret: string): string => `agentctl.secret.${secret}`;

/**
 * Asks for one secret's value: from the keychain if you saved it there,
 * else typed into a password box. "skip" leaves it unset; undefined is
 * a cancel.
 */
export async function askSecret(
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
export async function applySecrets(c: Agentctl, name: string, secrets: Map<string, string>): Promise<void> {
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

export async function createWizard(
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
