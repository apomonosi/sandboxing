// Network access, chosen in the create wizard or changed on an existing
// sandbox: presets, single allow entries, LAN servers by name, and (with
// a warning) the whole local network.

import * as vscode from "vscode";
import { Agentctl, allowEntryProblem, lanEntryProblem, lanHostProblem, ruleEntry, splitAllowEntries } from "./agentctl";
import { displaySafe, formatNetworkChange } from "./present";
import { readSettings } from "./settings";
import { Preset } from "./types";
import { output, withProgress } from "./ui";

/** The wizard's network step, remembered per project. */
export interface NetworkChoice {
  allow: string[];
  allowPresets: string[];
  allowLAN: boolean;
  /** Servers on the local network, reached by name: --allow-lan-host. */
  allowLANHosts?: string[];
}

type NetItem = vscode.QuickPickItem & {
  kind_?: "current" | "entry" | "preset" | "add" | "lanhost" | "addlan" | "lan";
  value?: string;
};

async function presetsOrNone(c: Agentctl): Promise<Preset[]> {
  try {
    return await c.presets();
  } catch {
    return []; // an older agentctl, or none: entries still work
  }
}

function presetItem(p: Preset, picked: boolean): NetItem {
  return { label: `preset: ${p.name}`, description: displaySafe(p.description, 120), picked, kind_: "preset", value: p.name };
}

/**
 * An allow entry to offer. One agentctl would refuse while the LAN is
 * blocked is marked, with the reason, so it doesn't fail the plan again.
 */
function entryItem(e: string, description: string | undefined, picked: (problem: string | undefined) => boolean): NetItem {
  const problem = lanEntryProblem(e, true);
  return {
    label: problem ? `$(warning) ${e}` : e,
    description: problem ? `${description ? `${description}; ` : ""}needs a port: uncheck, and add it again with one` : description,
    detail: problem,
    picked: picked(problem),
    kind_: "entry",
    value: e,
  };
}

const addHostsItem: NetItem = { label: "$(add) Add hosts…", description: "host, host:port, 10.1.2.3:8000, https://url", kind_: "add" };

/** The "Local network" section: servers by name, then the whole LAN. */
function lanItems(lanHosts: readonly string[], wholeLAN: { description: string; picked: boolean }): NetItem[] {
  return [
    { label: "Local network", kind: vscode.QuickPickItemKind.Separator },
    ...lanHosts.map((h) => ({ label: h, description: "server on your network, by name", picked: true, kind_: "lanhost" as const, value: h })),
    {
      label: "$(add) Add a server on your network, by name…",
      description: "llm.corp.example:443",
      detail: "For a LAN server called by name (TLS checks it). The rest of the LAN stays blocked.",
      kind_: "addlan",
    },
    {
      label: "$(warning) Whole local network",
      description: wholeLAN.description,
      detail: "Every private address, every port. To reach one machine, add it by name or as IP:port instead.",
      picked: wholeLAN.picked,
      kind_: "lan",
    },
  ];
}

/** Asks for allow entries; undefined if cancelled. */
async function askHosts(lanOpen: boolean): Promise<string[] | undefined> {
  const typed = await vscode.window.showInputBox({
    title: "Add hosts",
    prompt:
      "Separate entries with spaces. A machine on your local network: its IP address with ports (10.1.2.3:8000) keeps the rest of the LAN blocked.",
    placeHolder: "inference.corp.example.com:443 10.1.2.3:8000 https://pypi.corp.example.com",
    ignoreFocusOut: true,
    validateInput: (v) =>
      splitAllowEntries(v)
        .map((e) => allowEntryProblem(e) ?? lanEntryProblem(e, !lanOpen))
        .find((p) => p !== undefined),
  });
  return typed === undefined ? undefined : splitAllowEntries(typed);
}

/** Asks for LAN servers to reach by name, host:port each; undefined if cancelled. */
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

const values = (picked: readonly NetItem[], kind: NetItem["kind_"]): string[] =>
  picked.filter((i) => i.kind_ === kind).map((i) => i.value!);

/**
 * Which hosts a new sandbox may reach, beyond its profile and agent:
 * presets, single entries, and (with a warning) the whole local network.
 */
export async function pickNetwork(c: Agentctl, prev: NetworkChoice, agent: string | undefined): Promise<NetworkChoice | undefined> {
  const presets = await presetsOrNone(c);
  const entries = [...new Set([...readSettings().allow, ...prev.allow])];
  const items: NetItem[] = [
    { label: "Presets", kind: vscode.QuickPickItemKind.Separator },
    ...presets.filter((p) => p.name !== agent).map((p) => presetItem(p, prev.allowPresets.includes(p.name))),
    { label: "Hosts", kind: vscode.QuickPickItemKind.Separator },
    ...entries.map((e) => entryItem(e, undefined, (problem) => prev.allow.includes(e) && (!problem || prev.allowLAN))),
    addHostsItem,
    ...lanItems(prev.allowLANHosts ?? [], { description: "every private address, every port (--allow-lan)", picked: prev.allowLAN }),
  ];
  const picked = await vscode.window.showQuickPick(items, {
    canPickMany: true,
    title: "Network access",
    placeHolder: agent ? `Everything else is blocked. ${agent}'s own hosts are added for you.` : "Everything not listed is blocked.",
    ignoreFocusOut: true,
  });
  if (!picked) {
    return undefined;
  }
  const choice: NetworkChoice = {
    allowPresets: values(picked, "preset"),
    allow: values(picked, "entry"),
    allowLAN: picked.some((i) => i.kind_ === "lan"),
    allowLANHosts: values(picked, "lanhost"),
  };
  if (picked.some((i) => i.kind_ === "addlan")) {
    const typed = await askLANHosts();
    if (typed === undefined) {
      return undefined;
    }
    choice.allowLANHosts = [...new Set([...(choice.allowLANHosts ?? []), ...typed])];
  }
  if (picked.some((i) => i.kind_ === "add")) {
    const typed = await askHosts(choice.allowLAN);
    if (typed === undefined) {
      return undefined;
    }
    choice.allow = [...new Set([...choice.allow, ...typed])];
  }
  // Checked entries agentctl would refuse: say which, before the plan.
  const refused = choice.allow.map((e) => lanEntryProblem(e, !choice.allowLAN)).filter((p) => p !== undefined);
  if (refused.length > 0) {
    void vscode.window.showWarningMessage(refused.join("\n"));
    return pickNetwork(c, { ...choice, allow: choice.allow.filter((e) => !lanEntryProblem(e, !choice.allowLAN)) }, agent);
  }
  return choice;
}

/**
 * Changes an existing sandbox's allowlist: what's checked stays or is
 * added, what's unchecked is revoked. Shows the change and asks before
 * applying it.
 */
export async function editNetwork(c: Agentctl, name: string): Promise<void> {
  const cur = await c.networkShow(name);
  const presets = await presetsOrNone(c);
  const current = cur.allow.map(ruleEntry);
  const suggested = readSettings().allow.filter((e) => !current.includes(e));
  const items: NetItem[] = [
    { label: "Allowed now (uncheck to revoke)", kind: vscode.QuickPickItemKind.Separator },
    ...cur.allow.map((r) => ({
      label: displaySafe(ruleEntry(r)),
      description: r.lan ? "may reach the LAN address this name resolves to" : undefined,
      picked: true,
      kind_: "current" as const,
      value: ruleEntry(r),
    })),
    { label: "Add", kind: vscode.QuickPickItemKind.Separator },
    ...suggested.map((e) => entryItem(e, "from agentctl.allow", () => false)),
    ...presets.map((p) => presetItem(p, false)),
    addHostsItem,
    ...lanItems([], { description: cur.denyLAN ? "blocked now" : "REACHABLE now", picked: !cur.denyLAN }),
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
  const keep = new Set(values(picked, "current"));
  const revoke = current.filter((e) => !keep.has(e));
  let add = values(picked, "entry");
  const addPresets = values(picked, "preset");
  const lanWanted = picked.some((i) => i.kind_ === "lan");
  if (picked.some((i) => i.kind_ === "add")) {
    const typed = await askHosts(lanWanted);
    if (typed === undefined) {
      return;
    }
    add = [...new Set([...add, ...typed])].filter((e) => !current.includes(e));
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
