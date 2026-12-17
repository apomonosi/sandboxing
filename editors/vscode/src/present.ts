// How sandbox data is shown: pure functions, no vscode import.

import { CreatePlan, FileChange, Instance, Task } from "./types";

// C0 and C1 controls, and the invisible characters that make text read
// differently from what it is: bidi overrides and isolates (Trojan
// Source), zero-width characters, the BOM.
const UNSAFE = /[\u0000-\u001f\u007f-\u009f؜​-‏‪-‮⁠-⁩﻿]/g;

/**
 * Text that came from a sandbox, made safe to put in a label: invisible
 * and control characters shown as "?", and cut to max characters.
 */
export function displaySafe(s: string, max = 200): string {
  const clean = s.replace(UNSAFE, "?");
  return clean.length > max ? clean.slice(0, max - 1) + "…" : clean;
}

/** Protected paths first (they need a decision), then by path. */
export function orderFiles(files: readonly FileChange[]): FileChange[] {
  return [...files].sort((a, b) => {
    const pa = a.protected ? 0 : 1;
    const pb = b.protected ? 0 : 1;
    return pa - pb || (a.path < b.path ? -1 : a.path > b.path ? 1 : 0);
  });
}

export function protectedFiles(task: Task): FileChange[] {
  return task.files.filter((f) => f.protected);
}

/**
 * Where a task is on its way to your branch:
 * empty (no commits yet) → toFetch (commits in the sandbox only) →
 * toMerge (fetched; merging can fast-forward) or movedOn (fetched; your
 * branch has commits the task lacks, so a merge commit) → merged.
 */
export type TaskStage = "empty" | "toFetch" | "toMerge" | "movedOn" | "merged";

export function taskStage(task: Task): TaskStage {
  if (task.commits.length === 0) {
    return "empty";
  }
  if (task.merged) {
    return "merged";
  }
  if (!task.fetched || task.fetched !== task.tip) {
    return "toFetch";
  }
  return (task.hostAhead ?? 0) > 0 ? "movedOn" : "toMerge";
}

/** How many commits the sandbox has that weren't fetched: all of them, when unsure. */
function unfetchedCount(task: Task): number {
  if (!task.fetched) {
    return task.commits.length;
  }
  const i = task.commits.findIndex((c) => c.sha === task.fetched);
  return i < 0 ? task.commits.length : i;
}

function plural(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`;
}

export function taskSummary(task: Task): string {
  const parts: string[] = [];
  const n = task.commits.length;
  parts.push(n === 1 ? "1 commit" : `${n} commits`);
  if (task.uncommitted.length > 0) {
    parts.push(`${task.uncommitted.length} uncommitted`);
  }
  const prot = protectedFiles(task).length;
  if (prot > 0) {
    parts.push(`${prot} protected`);
  }
  switch (taskStage(task)) {
    case "toFetch":
      parts.push(task.fetched ? `${unfetchedCount(task)} new to fetch` : "to fetch");
      if ((task.hostAhead ?? 0) > 0) {
        parts.push("your branch moved on");
      }
      break;
    case "toMerge":
      parts.push("ready to merge");
      break;
    case "movedOn":
      parts.push("ready to merge · your branch moved on");
      break;
    case "merged":
      parts.push("merged");
      break;
  }
  return parts.join(" · ");
}

/** The one thing to do next with a task, for its "Next:" row. */
export interface NextStep {
  label: string;
  /** The command it runs, taking the task node; none when nothing is pending. */
  command?: "agentctl.openAgent" | "agentctl.fetch" | "agentctl.merge" | "agentctl.newTask";
  tooltip: string;
}

export function nextStep(listing: { hostBranch?: string }, task: Task): NextStep {
  const into = branchName(listing);
  switch (taskStage(task)) {
    case "empty":
      return {
        label: "Next: give the agent work",
        command: "agentctl.openAgent",
        tooltip: "Open the agent's terminal in this task's worktree. Its commits appear here as it makes them.",
      };
    case "toFetch":
      return {
        label: `Next: fetch ${plural(unfetchedCount(task), "commit")}`,
        command: "agentctl.fetch",
        tooltip: `Copy the task's commits into your repository as ${task.hostRef}. Your branch and files don't change.`,
      };
    case "toMerge":
      return {
        label: `Next: merge into ${into.replace(/^your /, "")}`,
        command: "agentctl.merge",
        tooltip: `Fast-forward ${into} to the task's last commit. Runs in your repository, not in the sandbox.`,
      };
    case "movedOn":
      return {
        label: `Next: merge into ${into.replace(/^your /, "")} with a merge commit`,
        command: "agentctl.merge",
        tooltip: `${into} has ${plural(task.hostAhead ?? 0, "commit")} the task doesn't have, so a fast-forward can't work; a merge commit keeps both.`,
      };
    case "merged":
      return task.uncommitted.length > 0
        ? {
            label: `Merged · ${task.uncommitted.length} uncommitted file(s) left`,
            tooltip: "Every commit is in your branch. The agent still has uncommitted changes: accept them file by file, or let it commit them.",
          }
        : {
            label: "Done: everything is merged",
            command: "agentctl.newTask",
            tooltip: `Every commit is in ${into}. Keep working in this task, or start a new one from where your branch is now.`,
          };
  }
}

/** Totals over every running review sandbox, for the status bar and badge. */
export interface ReviewTotals {
  sandboxes: number;
  tasks: number;
  toFetch: number;
  toMerge: number;
  movedOn: number;
}

export function reviewTotals(listings: readonly { tasks: Task[] }[]): ReviewTotals {
  const t: ReviewTotals = { sandboxes: listings.length, tasks: 0, toFetch: 0, toMerge: 0, movedOn: 0 };
  for (const l of listings) {
    for (const task of l.tasks) {
      t.tasks++;
      const st = taskStage(task);
      if (st === "toFetch") {
        t.toFetch++;
      } else if (st === "toMerge") {
        t.toMerge++;
      } else if (st === "movedOn") {
        t.toMerge++;
        t.movedOn++;
      }
    }
  }
  return t;
}

/** The status bar text: what's waiting for you, or that nothing is. */
export function statusText(t: ReviewTotals): string {
  if (t.sandboxes === 0) {
    return "$(vm) agentctl";
  }
  const parts: string[] = [];
  if (t.toFetch > 0) {
    parts.push(`$(cloud-download) ${t.toFetch} to fetch`);
  }
  if (t.toMerge > 0) {
    parts.push(`$(git-merge) ${t.toMerge} to merge`);
  }
  if (parts.length === 0) {
    parts.push(t.tasks === 0 ? "no tasks" : "up to date");
  }
  return `$(vm-running) agentctl: ${parts.join("  ")}`;
}

/** How a changed file is badged, like Source Control does. */
export interface FileBadge {
  badge: string;
  color: string;
  label: string;
}

export function fileBadge(status: string): FileBadge {
  const s = status.trim();
  if (s === "??") {
    return { badge: "U", color: "gitDecoration.untrackedResourceForeground", label: "untracked" };
  }
  switch (s[0]) {
    case "A":
      return { badge: "A", color: "gitDecoration.addedResourceForeground", label: "added" };
    case "D":
      return { badge: "D", color: "gitDecoration.deletedResourceForeground", label: "deleted" };
    case "R":
      return { badge: "R", color: "gitDecoration.renamedResourceForeground", label: "renamed" };
    default:
      return { badge: "M", color: "gitDecoration.modifiedResourceForeground", label: "modified" };
  }
}

/** branchName names the host's current branch for a message. */
export function branchName(listing: { hostBranch?: string }): string {
  return listing.hostBranch ? `your branch ${displaySafe(listing.hostBranch)}` : "your detached HEAD";
}

/** taskFlow explains where a task's work lives and how it reaches the
 *  host's branch. */
/** The task's progress as one line: committed → fetched → merged. */
export function progressLine(task: Task): string {
  const st = taskStage(task);
  const done = (b: boolean): string => (b ? "✓" : "○");
  const committed = st !== "empty";
  const fetched = st === "toMerge" || st === "movedOn" || st === "merged";
  return `${done(committed)} committed (${task.commits.length})  →  ${done(fetched)} fetched  →  ${done(st === "merged")} merged`;
}

export function taskFlow(listing: { sandbox: string; hostBranch?: string }, task: Task): string {
  const lines = [
    progressLine(task),
    "",
    `The agent commits on branch agent/${displaySafe(task.name)} in the sandbox's own clone (${displaySafe(task.worktree)}). Your files are untouched until you merge.`,
    `Fetch copies those commits into your repository as ${task.hostRef}.`,
    `Merge then brings them into ${branchName(listing)}: a fast-forward if your branch hasn't moved since the task started, else a merge commit.`,
  ];
  const ahead = task.hostAhead ?? 0;
  if (ahead > 0 && task.commits.length > 0) {
    lines.push(`\n${branchName(listing)} has ${ahead} commit(s) the task doesn't have, so merging needs a merge commit.`);
  }
  return lines.join("\n");
}

export function instanceDescription(inst: Instance): string {
  const parts = [inst.status, inst.mode];
  if (inst.confinement) {
    parts.push(`confinement ${inst.confinement}`);
  }
  return parts.join(" · ");
}

export function instanceTooltip(inst: Instance): string {
  const lines = [
    `${inst.name} (${inst.provider}, ${inst.status})`,
    `Image: ${inst.image}`,
    `Mode: ${modeExplanation(inst.mode)}`,
  ];
  if (inst.profiles.length > 0) {
    lines.push(`Profiles: ${inst.profiles.join(", ")}`);
  }
  if (inst.confinement) {
    lines.push(`Network confinement: ${inst.confinement}`);
  }
  if (inst.mounts.length === 0) {
    lines.push("Mounts: none");
  }
  for (const m of inst.mounts) {
    lines.push(`Mount: ${m.host_path} → ${m.guest_path} (${m.writable ? "WRITABLE" : "read-only"})`);
  }
  if (inst.agents) {
    lines.push(inst.agents.length > 0 ? `Agents allowed: only ${inst.agents.join(", ")}` : "Agents allowed: none");
  }
  if (inst.modelProviders.length > 0) {
    lines.push(`Models from: ${inst.modelProviders.join(", ")} (Refresh Models to fetch the list again)`);
  }
  if (inst.secrets.length > 0) {
    lines.push(`Secrets: ${inst.secrets.join(", ")} (Set Secret… to give or change one)`);
  }
  return lines.map((l) => displaySafe(l, 500)).join("\n");
}

export function modeExplanation(mode: Instance["mode"]): string {
  switch (mode) {
    case "review":
      return "review: the project is read-only; the agent commits to its own clone";
    case "live":
      return "live: the sandbox can write to a host directory";
    case "isolated":
      return "isolated: no host directory is writable or under review";
  }
}

function sourceLabel(source: string): string {
  if (source.startsWith("agent:")) {
    return `added by agent ${source.slice(6)}`;
  }
  if (source.startsWith("preset:")) {
    return `added by preset ${source.slice(7)}`;
  }
  return "from the profile or --allow";
}

/**
 * The plan as text for a confirmation dialog: what the sandbox may reach
 * and see, with every allowlist entry grouped by what added it.
 */
export function formatPlan(plan: CreatePlan): string {
  const out: string[] = [];
  out.push(`Image: ${plan.image} (${plan.provider})`);
  if (plan.profiles.length > 0) {
    out.push(`Profiles: ${plan.profiles.join(", ")}`);
  }
  out.push(`Mode: ${modeExplanation(plan.mode)}`);
  out.push("");
  if (plan.network.unrestricted) {
    out.push("Network: UNRESTRICTED. No egress control at all.");
  } else if (plan.network.allow.length === 0) {
    out.push("Network: nothing on the internet is reachable.");
  } else {
    out.push("Network: only these hosts are reachable.");
    const groups = new Map<string, string[]>();
    for (const r of plan.network.allow) {
      const host =
        (r.ports && r.ports.length > 0 ? `${r.domain}:${r.ports.join(",")}` : r.domain) + (r.lan ? " (may reach the LAN)" : "");
      const g = groups.get(r.source) ?? [];
      g.push(host);
      groups.set(r.source, g);
    }
    for (const [source, hosts] of groups) {
      out.push(`  ${sourceLabel(source)}: ${hosts.join(", ")}`);
    }
  }
  if (!plan.network.unrestricted) {
    out.push(plan.network.denyLAN ? "Local network: blocked." : "Local network: REACHABLE.");
    if (plan.network.deny.length > 0) {
      out.push(`Denied whatever adds them: ${plan.network.deny.length} host(s), e.g. ${plan.network.deny.slice(0, 3).join(", ")}.`);
    }
    for (const d of plan.network.dropped) {
      out.push(`  Left out ${d.domain} (${sourceLabel(d.source)}): denied by ${d.deniedBy}.`);
    }
  }
  if (plan.agents) {
    out.push(plan.agents.length > 0 ? `Agents allowed: only ${plan.agents.join(", ")}.` : "Agents allowed: none.");
  }
  for (const p of plan.network.ports) {
    out.push(`Published port: host ${p.host} → sandbox ${p.guest}/${p.protocol}`);
  }
  out.push("");
  if (plan.mounts.length === 0) {
    out.push("Host directories: none.");
  }
  for (const m of plan.mounts) {
    const access = m.writable ? "WRITABLE" : m.review ? "read-only, for review" : "read-only";
    out.push(`Host directory: ${m.hostPath} → ${m.guestPath} (${access})`);
  }
  if (plan.packages.length > 0) {
    out.push(`Packages installed: ${plan.packages.join(" ")}`);
  }
  if (plan.agent) {
    out.push(`Agent installed: ${plan.agent}`);
  }
  if (plan.files.length > 0 || plan.secrets.length > 0 || plan.modelProviders.length > 0) {
    out.push("");
  }
  for (const m of plan.modelProviders) {
    out.push(`Models: ${m.name} at ${m.baseUrl}, configured for the agent once its key is set.`);
  }
  for (const f of plan.files) {
    out.push(`File put into the sandbox: ~/${f.path} (mode ${f.mode}, ${f.size} bytes)`);
  }
  for (const s of plan.secrets) {
    out.push(`Secret asked for next: ${s.name}${s.description ? ` (${s.description})` : ""}`);
  }
  return out.join("\n");
}

/** A sandbox name for a folder: agentctl's name rules, from its basename. */
export function suggestName(folder: string): string {
  const base = folder.split(/[\\/]/).filter((s) => s !== "").pop() ?? "sandbox";
  let name = base
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, "-")
    .replace(/^[^a-z0-9]+/, "")
    .slice(0, 63)
    .replace(/[-._]+$/, "");
  if (name === "") {
    name = "sandbox";
  }
  return name;
}

/**
 * A configuration value as the user set it in user (or machine) settings,
 * ignoring workspace and folder values: a cloned repository's
 * .vscode/settings.json must not choose the binary agentctl runs as, or
 * the command an agent terminal starts.
 */
export function userScopeValue<T>(inspected: { defaultValue?: T; globalValue?: T } | undefined, fallback: T): T {
  if (!inspected) {
    return fallback;
  }
  if (inspected.globalValue !== undefined) {
    return inspected.globalValue;
  }
  return inspected.defaultValue !== undefined ? inspected.defaultValue : fallback;
}

export interface NetworkChange {
  add: string[];
  /** Servers on the local network, reached by name (--allow-lan-host). */
  addLANHosts?: string[];
  addPresets: string[];
  revoke: string[];
  openLAN: boolean;
  closeLAN: boolean;
}

/** A network change, as text for the confirmation dialog. */
export function formatNetworkChange(ch: NetworkChange): string {
  const out: string[] = [];
  if (ch.add.length > 0) {
    out.push(`Allow: ${ch.add.map((e) => displaySafe(e)).join(", ")}`);
  }
  for (const h of ch.addLANHosts ?? []) {
    out.push(`Allow LAN server by name: ${displaySafe(h)} (whatever LAN address the name resolves to, on that port)`);
  }
  for (const p of ch.addPresets) {
    out.push(`Allow preset: ${displaySafe(p)}`);
  }
  if (ch.revoke.length > 0) {
    out.push(`Revoke: ${ch.revoke.map((e) => displaySafe(e)).join(", ")}`);
  }
  if (ch.openLAN) {
    out.push("Open the WHOLE local network: every private address, every port.");
  }
  if (ch.closeLAN) {
    out.push("Block the local network again.");
  }
  out.push("", "The sandbox keeps running; the change applies from its next connection.");
  return out.join("\n");
}
