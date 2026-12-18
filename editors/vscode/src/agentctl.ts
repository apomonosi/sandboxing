// The agentctl client: every call is an argv passed to execFile, never a
// shell command line, and every positional argument that came from a
// sandbox (a task name, a file path) goes after "--", so a file the agent
// named "--allow-protected" stays a file name. Nothing here imports
// vscode, so it runs under plain Node in the unit tests.

import { execFile } from "node:child_process";
import {
  ChangesListing,
  CreatePlan,
  Instance,
  NetworkPolicyDoc,
  NetworkRule,
  Preset,
  SecretListing,
  parseSecretListing,
  ModelsSync,
  parseModelsSync,
  VersionInfo,
  ImageSuggestions,
  parseChangesListing,
  parseImageSuggestions,
  parseCreatePlan,
  parseInstance,
  parseInstances,
  parseNetworkDoc,
  parsePresets,
  parseProfileNames,
  parseVersion,
  GuestListing,
  GuestSearch,
  GuestStat,
  parseGuestListing,
  parseGuestSearch,
  parseGuestStat,
} from "./types";

/** The agentctl --output json schema this extension reads. */
export const SUPPORTED_JSON_SCHEMA = 1;

/**
 * The features of `agentctl version` this extension uses, with what
 * stops working without each. An agentctl that lacks one is older than
 * the extension.
 */
export const REQUIRED_FEATURES: Readonly<Record<string, string>> = {
  network: "Edit Network Access",
  "allow-lan-host": "LAN servers by name",
  "image-suggest": "the image list in New Sandbox",
  secrets: "Set Secret and the secrets a profile asks for",
  "models-sync": "Refresh Models",
  files: "the Sandbox Files view",
  "files-home": "sending review notes to the agent",
  "exec-notify-file": "alerts when an agent needs you",
};

/** The features this extension uses that v lacks. */
export function missingFeatures(v: VersionInfo): string[] {
  return Object.keys(REQUIRED_FEATURES).filter((f) => !v.features.includes(f));
}

/** What to tell you when agentctl lacks features, or undefined if it has them all. */
export function outdatedMessage(v: VersionInfo): string | undefined {
  const missing = missingFeatures(v);
  if (missing.length === 0) {
    return undefined;
  }
  const build = v.commit ? `${v.version}, commit ${v.commit}` : v.version;
  const lost = missing.map((f) => REQUIRED_FEATURES[f]).join("; ");
  return `agentctl (${build}) is older than this extension, so these won't work: ${lost}. Update agentctl, then reload the window.`;
}

export interface AgentctlOptions {
  /** The binary: a name on PATH or an absolute path. */
  bin: string;
  /** Passed as --provider when set. */
  provider?: string;
  /** Kill a call that runs longer than this. Default 10 minutes. */
  timeoutMs?: number;
}

export class AgentctlError extends Error {
  constructor(
    message: string,
    readonly args: readonly string[],
    readonly code: number | null,
    readonly stderr: string,
  ) {
    super(message);
    this.name = "AgentctlError";
  }
}

export interface RunResult {
  stdout: string;
  stderr: string;
}

/** Where `changes show` reads a file from. */
export type ShowFrom = "base" | "tip" | "worktree";

export interface CreateRequest {
  name: string;
  image: string;
  /** The project directory on the host. */
  project?: string;
  /** review: project mounted read-only for review; live: writable; isolated: no project. */
  mode: "review" | "live" | "isolated";
  agent?: string;
  profiles?: string[];
  /** Egress allow entries, in --allow's forms (host[:ports], IP[:ports], URL). */
  allow?: string[];
  /** Built-in allow presets (apt, pypi, ...). */
  allowPresets?: string[];
  /** --allow-lan: the whole local network, on every port. */
  allowLAN?: boolean;
  /** --allow-lan-host: a server on the local network reached by name, host:port. */
  allowLANHosts?: string[];
  /**
   * Host directories besides the project: "profile" keeps the profile's
   * own mounts; a list (possibly empty) is exactly these. Default: none.
   */
  mounts?: MountRequest[] | "profile";
}

/** A host directory to mount. guest defaults to the same path. */
export interface MountRequest {
  host: string;
  guest?: string;
  writable: boolean;
}

/** --mount's form: host[:guest]:w|ro. */
export function mountFlag(m: MountRequest): string {
  return `${m.host}${m.guest ? `:${m.guest}` : ""}:${m.writable ? "w" : "ro"}`;
}

const MAX_BUFFER = 64 * 1024 * 1024;

/** Names agentctl accepts for a review sandbox or a task. */
const NAME_RE = /^[a-z0-9][a-z0-9._-]{0,62}$/;

export function validName(name: string): boolean {
  return NAME_RE.test(name);
}

export class Agentctl {
  constructor(private readonly opts: AgentctlOptions) {}

  /** The argv agentctl gets for args, with the global flags in front. */
  argv(args: readonly string[]): string[] {
    const pre: string[] = [];
    if (this.opts.provider) {
      pre.push(`--provider=${this.opts.provider}`);
    }
    return [...pre, ...args];
  }

  get bin(): string {
    return this.opts.bin;
  }

  /**
   * Runs agentctl with args. input, when given, is its stdin: how a
   * secret reaches agentctl, never through argv. stdin is closed either
   * way, so a command that would prompt fails instead of waiting.
   */
  async run(args: readonly string[], input?: string | Uint8Array): Promise<RunResult> {
    const { stdout, stderr } = await this.exec(args, input);
    return { stdout: stdout.toString("utf8"), stderr };
  }

  /** Runs agentctl and returns its stdout as bytes: for file content. */
  async runBytes(args: readonly string[]): Promise<Buffer> {
    return (await this.exec(args)).stdout;
  }

  private exec(args: readonly string[], input?: string | Uint8Array): Promise<{ stdout: Buffer; stderr: string }> {
    const argv = this.argv(args);
    return new Promise((resolve, reject) => {
      const child = execFile(
        this.opts.bin,
        argv,
        {
          shell: false,
          windowsHide: true,
          maxBuffer: MAX_BUFFER,
          timeout: this.opts.timeoutMs ?? 10 * 60 * 1000,
          encoding: "buffer",
        },
        (err, stdout, stderrBytes) => {
          const stderr = stderrBytes.toString("utf8");
          if (err) {
            const code = typeof err.code === "number" ? err.code : null;
            const enoent = (err as NodeJS.ErrnoException).code === "ENOENT";
            const msg = enoent
              ? `agentctl not found (${this.opts.bin}): install it, or set agentctl.path in your user settings`
              : firstLines(stderr) || err.message;
            reject(new AgentctlError(msg, argv, code, stderr));
            return;
          }
          resolve({ stdout, stderr });
        },
      );
      child.stdin?.on("error", () => undefined); // the child may exit without reading it
      child.stdin?.end(input);
    });
  }

  private async json<T>(args: readonly string[], parse: (v: unknown) => T): Promise<T> {
    const { stdout } = await this.run(["--output=json", ...args]);
    let v: unknown;
    try {
      v = JSON.parse(stdout);
    } catch {
      throw new AgentctlError(`agentctl ${args[0]} printed something that isn't JSON`, this.argv(args), 0, stdout.slice(0, 500));
    }
    return parse(v);
  }

  /** Checks that agentctl speaks the JSON schema this extension reads. */
  async version(): Promise<VersionInfo> {
    const v = await this.json(["version"], parseVersion);
    if (v.jsonSchema !== SUPPORTED_JSON_SCHEMA) {
      throw new AgentctlError(
        `agentctl ${v.version} speaks JSON schema ${v.jsonSchema}; this extension reads schema ${SUPPORTED_JSON_SCHEMA}. Update whichever is older.`,
        ["version"],
        0,
        "",
      );
    }
    return v;
  }

  list(): Promise<Instance[]> {
    return this.json(["list"], parseInstances);
  }

  status(name: string): Promise<Instance> {
    return this.json(["status", "--", name], parseInstance);
  }

  start(name: string): Promise<RunResult> {
    return this.run(["start", "--", name]);
  }

  /** Sets a secret in a running sandbox; the value goes over stdin. */
  setSecret(name: string, secret: string, value: string): Promise<RunResult> {
    return this.run(["secret", "set", "--", name, secret], value);
  }

  /** Fetches the sandbox's model endpoints' models and writes the harnesses' configuration. */
  modelsSync(name: string): Promise<ModelsSync> {
    return this.json(["models", "sync", "--", name], parseModelsSync);
  }

  secrets(name: string): Promise<SecretListing> {
    return this.json(["secret", "list", "--", name], parseSecretListing);
  }

  stop(name: string): Promise<RunResult> {
    return this.run(["stop", "--", name]);
  }

  delete(name: string): Promise<RunResult> {
    return this.run(["delete", "--force", "--", name]);
  }

  /** The create arguments for req, without --plan or --output. */
  static createArgs(req: CreateRequest): string[] {
    const args = ["create", `--image=${req.image}`];
    for (const p of req.profiles ?? []) {
      args.push(`--profile=${p}`);
    }
    // --mount-only replaces the profile's mounts with exactly these;
    // --mount-none drops them. Neither touches the review mount.
    const extra = req.mounts === "profile" ? undefined : (req.mounts ?? []);
    const only = extra?.map(mountFlag) ?? [];
    switch (req.mode) {
      case "review":
        if (!req.project) {
          throw new Error("review mode needs a project");
        }
        break;
      case "live":
        if (!req.project) {
          throw new Error("live mode needs a project");
        }
        if (!extra) {
          throw new Error("live mode names its mounts");
        }
        only.unshift(`${req.project}:w`);
        break;
      case "isolated":
        break;
    }
    if (extra) {
      args.push(...(only.length > 0 ? only.map((m) => `--mount-only=${m}`) : ["--mount-none"]));
    }
    if (req.mode === "review") {
      args.push(`--mount-review=${req.project}`);
    }
    for (const a of req.allow ?? []) {
      args.push(`--allow=${a}`);
    }
    for (const p of req.allowPresets ?? []) {
      args.push(`--allow-preset=${p}`);
    }
    for (const h of req.allowLANHosts ?? []) {
      args.push(`--allow-lan-host=${h}`);
    }
    if (req.allowLAN) {
      args.push("--allow-lan");
    }
    if (req.agent) {
      args.push(`--agent=${req.agent}`);
    }
    args.push("--", req.name);
    return args;
  }

  plan(req: CreateRequest): Promise<CreatePlan> {
    const args = Agentctl.createArgs(req);
    args.splice(1, 0, "--plan");
    return this.json(args, parseCreatePlan);
  }

  create(req: CreateRequest): Promise<RunResult> {
    return this.run(Agentctl.createArgs(req));
  }

  images(): Promise<ImageSuggestions> {
    return this.json(["image", "suggest"], parseImageSuggestions);
  }

  presets(): Promise<Preset[]> {
    return this.json(["profile", "presets"], parsePresets);
  }

  profiles(): Promise<string[]> {
    return this.json(["profile", "list"], parseProfileNames);
  }

  networkShow(name: string): Promise<NetworkPolicyDoc> {
    return this.json(["network", "show", "--", name], parseNetworkDoc);
  }

  networkAllow(name: string, entries: string[], presets: string[], lan: boolean, lanHosts: string[] = []): Promise<NetworkPolicyDoc> {
    return this.json(["network", "allow", ...networkFlags(presets, lan, lanHosts), "--", name, ...entries], parseNetworkDoc);
  }

  networkRevoke(name: string, entries: string[], presets: string[], lan: boolean): Promise<NetworkPolicyDoc> {
    return this.json(["network", "revoke", ...networkFlags(presets, lan), "--", name, ...entries], parseNetworkDoc);
  }

  changes(name: string): Promise<ChangesListing> {
    return this.json(["changes", "list", "--", name], parseChangesListing);
  }

  async show(name: string, task: string, path: string, from: ShowFrom): Promise<string> {
    const flag = from === "base" ? ["--base"] : from === "worktree" ? ["--uncommitted"] : [];
    const { stdout } = await this.run(["changes", "show", ...flag, "--", name, task, path]);
    return stdout;
  }

  /** Lists a folder in a running sandbox; "~" is the sandbox user's home. */
  filesLs(name: string, dir: string): Promise<GuestListing> {
    return this.json(["files", "ls", "--", name, dir], parseGuestListing);
  }

  filesStat(name: string, path: string): Promise<GuestStat> {
    return this.json(["files", "stat", "--", name, path], parseGuestStat);
  }

  filesCat(name: string, path: string): Promise<Buffer> {
    return this.runBytes(["files", "cat", "--", name, path]);
  }

  /** Writes content to a file in the sandbox; with onlyNew, never over one. */
  async filesWrite(name: string, path: string, content: Uint8Array, onlyNew: boolean): Promise<void> {
    await this.run(["files", "write", ...(onlyNew ? ["--new"] : []), "--", name, path], content);
  }

  filesGrep(name: string, dir: string, text: string, opts: { regex?: boolean; ignoreCase?: boolean } = {}): Promise<GuestSearch> {
    const flags = [...(opts.regex ? ["--regex"] : []), ...(opts.ignoreCase ? ["--ignore-case"] : [])];
    return this.json(["files", "grep", ...flags, "--", name, dir, text], parseGuestSearch);
  }

  taskNew(name: string, task: string): Promise<RunResult> {
    return this.run(["task", "new", "--", name, task]);
  }

  taskDelete(name: string, task: string, force: boolean): Promise<RunResult> {
    return this.run(["task", "delete", ...(force ? ["--force"] : []), "--", name, task]);
  }

  fetch(name: string, task: string): Promise<RunResult> {
    return this.run(["changes", "fetch", "--", name, task]);
  }

  merge(name: string, task: string, o: { mergeCommit: boolean; allowProtected: boolean }): Promise<RunResult> {
    const flags = [...(o.mergeCommit ? ["--merge-commit"] : []), ...(o.allowProtected ? ["--allow-protected"] : [])];
    return this.run(["changes", "merge", ...flags, "--", name, task]);
  }

  apply(name: string, task: string, paths: string[], allowProtected: boolean): Promise<RunResult> {
    return this.run(["changes", "apply", ...(allowProtected ? ["--allow-protected"] : []), "--", name, task, ...paths]);
  }

  discard(name: string, task: string, paths: string[]): Promise<RunResult> {
    return this.run(["changes", "discard", "--", name, task, ...paths]);
  }

  /**
   * The argv of an agent terminal: the agent's command, run with a
   * terminal in the task's worktree. exec takes its own flags before the
   * sandbox name, and everything after "--" is the guest command.
   *
   * The command runs under a login shell, so it finds what an
   * `agentctl shell` finds: agent installers add their directory to PATH
   * in ~/.profile (pi's ~/.pi/agent/bin, a user-local Node), and Incus's
   * exec reads none of it. The command reaches the shell as positional
   * arguments and runs with exec "$@", so nothing is parsed as shell
   * source.
   *
   * notifyFile, when given, is a host file agentctl appends the agent's
   * notifications to (exec --notify-file).
   */
  agentTerminalArgs(name: string, worktree: string, command: readonly string[], notifyFile?: string): string[] {
    if (!worktree.startsWith("/")) {
      throw new Error(`task worktree ${JSON.stringify(worktree)} isn't an absolute guest path`);
    }
    if (command.length === 0) {
      throw new Error("no agent command configured");
    }
    const notify = notifyFile ? [`--notify-file=${notifyFile}`] : [];
    return this.argv(["exec", "--tty", `--workdir=${worktree}`, ...notify, name, "--", ...loginShell, ...command]);
  }

  /** Whether this agentctl announces a feature; false if it can't be asked. */
  async hasFeature(feature: string): Promise<boolean> {
    try {
      return (await this.json(["version"], parseVersion)).features.includes(feature);
    } catch {
      return false;
    }
  }

  shellArgs(name: string): string[] {
    return this.argv(["shell", "--", name]);
  }
}

/** Runs "$@" from a login shell; "sh" is $0. */
const loginShell = ["sh", "-lc", 'exec "$@"', "sh"] as const;

/** The first few lines of agentctl's stderr, for an error message. */
export function firstLines(s: string, n = 6): string {
  const lines = s
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
  return lines.slice(0, n).join("\n");
}

/**
 * Splits what the user typed into allow entries: whitespace separates
 * entries, since a comma is part of one ("host:80,443").
 */
export function splitAllowEntries(text: string): string[] {
  return text.split(/\s+/).filter((e) => e !== "");
}

/** Why an allow entry can't be passed on, or undefined if it can. */
export function allowEntryProblem(entry: string): string | undefined {
  if (entry.startsWith("-")) {
    return `${entry}: an entry can't start with "-"`;
  }
  if (/[\u0000-\u001f\u007f]/.test(entry)) {
    return "control characters aren't allowed";
  }
  return undefined;
}

function networkFlags(presets: string[], lan: boolean, lanHosts: string[] = []): string[] {
  return [
    ...presets.map((p) => `--allow-preset=${p}`),
    ...lanHosts.map((h) => `--allow-lan-host=${h}`),
    ...(lan ? ["--lan"] : []),
  ];
}

/**
 * Why agentctl would refuse an --allow-lan-host entry, or undefined: it
 * must be one host with its port(s), not a wildcard. The same rules as
 * agentctl's lanHostRules and CheckLANLiterals.
 */
export function lanHostProblem(entry: string): string | undefined {
  const problem = allowEntryProblem(entry);
  if (problem) {
    return problem;
  }
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(entry)) {
    return `${displayEntry(entry)}: give host:port, not a URL`;
  }
  const h = entryHost(entry);
  if (!h || !h.hasPorts) {
    return `${displayEntry(entry)} has no port: give host:port (e.g. ${displayEntry(entry)}:443); a LAN host is reachable only on listed ports`;
  }
  if (h.host.startsWith("*.")) {
    return `${displayEntry(entry)} is a wildcard: name the one host on your network`;
  }
  return undefined;
}

function displayEntry(e: string): string {
  return e.replace(/[\p{C}]/gu, "").slice(0, 80);
}

/**
 * An allowlist rule written back as an entry agentctl parses to the same
 * rule: host:ports, with an IPv6 address in brackets.
 */
export function ruleEntry(r: NetworkRule): string {
  if (r.ports.length === 0) {
    return r.domain;
  }
  const host = r.domain.includes(":") && !r.domain.startsWith("[") ? `[${r.domain}]` : r.domain;
  return `${host}:${r.ports.join(",")}`;
}

/** An entry's host and whether it lists ports, as agentctl reads it. */
function entryHost(entry: string): { host: string; hasPorts: boolean } | undefined {
  if (/^[a-z][a-z0-9+.-]*:\/\//i.test(entry)) {
    return undefined; // a URL: its scheme gives it a port
  }
  if (entry.startsWith("[")) {
    const end = entry.indexOf("]");
    if (end < 0) {
      return undefined;
    }
    return { host: entry.slice(1, end), hasPorts: entry.slice(end + 1).startsWith(":") };
  }
  const colons = (entry.match(/:/g) ?? []).length;
  if (colons > 1) {
    return { host: entry, hasPorts: false }; // a bare IPv6 address
  }
  const [host, ports] = entry.split(":");
  return { host, hasPorts: ports !== undefined && ports !== "" };
}

function ipv4(host: string): number[] | undefined {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(host);
  if (!m) {
    return undefined;
  }
  const b = m.slice(1).map(Number);
  return b.every((x) => x <= 255) ? b : undefined;
}

/**
 * Why agentctl would refuse an entry under deny-LAN, or undefined. The
 * same rule as agentctl's own check (profile.CheckLANLiterals), so the
 * problem shows while typing rather than after a round trip: a private
 * address needs its ports, and loopback and link-local addresses are
 * refused outright. Host names aren't checked here: what they resolve to
 * is agentctl's business.
 */
export function lanEntryProblem(entry: string, denyLAN: boolean): string | undefined {
  if (!denyLAN) {
    return undefined;
  }
  const h = entryHost(entry);
  if (!h) {
    return undefined;
  }
  const v4 = ipv4(h.host);
  let loopback = false;
  let linkLocal = false;
  let priv = false;
  if (v4) {
    loopback = v4[0] === 127;
    linkLocal = v4[0] === 169 && v4[1] === 254;
    priv = v4[0] === 10 || (v4[0] === 172 && v4[1] >= 16 && v4[1] <= 31) || (v4[0] === 192 && v4[1] === 168);
  } else if (h.host.includes(":")) {
    const lower = h.host.toLowerCase();
    loopback = lower === "::1";
    linkLocal = /^fe[89ab][0-9a-f]?:/.test(lower);
    priv = /^f[cd][0-9a-f]{0,2}:/.test(lower);
  } else {
    return undefined;
  }
  if (loopback) {
    return `${entry} is a loopback address: it would reach your own machine, and agentctl refuses it`;
  }
  if (linkLocal) {
    return `${entry} is a link-local address, which agentctl refuses while the local network is blocked`;
  }
  if (priv && !h.hasPorts) {
    const example = h.host.includes(":") ? `[${h.host}]:443` : `${h.host}:443`;
    return `${entry} is a local-network address: add the port(s), e.g. ${example}`;
  }
  return undefined;
}
