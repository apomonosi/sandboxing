// agentctl's --output json documents, and parsers that check their shape
// rather than trusting a cast: the strings in them (task names, commit
// subjects, file paths) were written by the sandbox.

export interface VersionInfo {
  version: string;
  jsonSchema: number;
}

export interface Mount {
  host_path: string;
  guest_path: string;
  writable: boolean;
}

export type Mode = "review" | "live" | "isolated";

export interface Instance {
  name: string;
  provider: string;
  status: string;
  image: string;
  profiles: string[];
  ips: string[];
  mounts: Mount[];
  confinement?: string;
  mode: Mode;
  reviewProject?: string;
  /** Secrets its profiles declare, by name; never values. */
  secrets: string[];
  /** When set, the only agents its profiles allow (on-premise sandboxes). */
  agents?: string[];
  /** Ids of the model endpoints configured for it. */
  modelProviders: string[];
}

export interface Commit {
  sha: string;
  subject: string;
}

export interface FileChange {
  status: string;
  path: string;
  protected?: string;
}

export interface Task {
  name: string;
  worktree: string;
  base: string;
  tip?: string;
  commits: Commit[];
  files: FileChange[];
  uncommitted: FileChange[];
  hostRef: string;
  fetched?: string;
  /** Commits on the host's current branch that the task doesn't have.
   *  Above 0, merging can't fast-forward and needs a merge commit. */
  hostAhead?: number;
  /** All of the task's commits are in the host's current branch. */
  merged: boolean;
}

export interface SuggestedImage {
  ref: string;
  label: string;
  description?: string;
  recommended: boolean;
  /** "agentctl" for a common image; the backend's name for one only it listed. */
  source: string;
}

export interface ImageSuggestions {
  schemaVersion: number;
  provider: string;
  images: SuggestedImage[];
  note?: string;
}

export interface ChangesListing {
  schemaVersion: number;
  sandbox: string;
  project: string;
  repo: string;
  /** The host's checked-out branch; absent when HEAD is detached. */
  hostBranch?: string;
  tasks: Task[];
}

export interface PlanRule {
  domain: string;
  ports?: number[];
  /** This name may reach the LAN address it resolves to, on its ports. */
  lan?: boolean;
  source: string;
}

export interface PlanMount {
  hostPath: string;
  guestPath: string;
  writable: boolean;
  review: boolean;
}

export interface CreatePlan {
  schemaVersion: number;
  name: string;
  provider: string;
  image: string;
  profiles: string[];
  agent?: string;
  mode: Mode;
  network: {
    unrestricted: boolean;
    denyLAN: boolean;
    allow: PlanRule[];
    ports: { host: number; guest: number; protocol: string }[];
    /** Hosts the profiles deny, whatever adds them. */
    deny: string[];
    /** Rules an agent or preset would have added that are denied. */
    dropped: { domain: string; source: string; deniedBy: string }[];
  };
  mounts: PlanMount[];
  packages: string[];
  resources: { cpuCores?: number; memory?: string; diskSize?: string };
  /** Files the profiles put into the sandbox's home at the first start. */
  files: { path: string; mode: string; size: number }[];
  /** Secrets the profiles ask for; the wizard asks for each value. */
  secrets: SecretDecl[];
  /** When set, the only agents the profiles allow. */
  agents?: string[];
  modelProviders: { id: string; name: string; baseUrl: string; discover: string; apiKeySecret?: string }[];
}

/** `agentctl models sync`. */
export interface ModelsSync {
  schemaVersion: number;
  sandbox: string;
  providers: { id: string; baseUrl: string; discover: string; discovered: boolean; note?: string; models: string[] }[];
  files: { path: string; harness?: string; written: boolean; note?: string }[];
}

export interface SecretDecl {
  name: string;
  description?: string;
}

/** `agentctl secret list`: never a value. */
export interface SecretListing {
  schemaVersion: number;
  sandbox: string;
  running: boolean;
  secrets: { name: string; description?: string; declared: boolean; set?: boolean }[];
}

export class SchemaError extends Error {
  constructor(what: string) {
    super(`unexpected agentctl output: ${what}`);
    this.name = "SchemaError";
  }
}

type Obj = Record<string, unknown>;

function obj(v: unknown, what: string): Obj {
  if (typeof v !== "object" || v === null || Array.isArray(v)) {
    throw new SchemaError(`${what} isn't an object`);
  }
  return v as Obj;
}

function str(o: Obj, k: string, what: string): string {
  const v = o[k];
  if (typeof v !== "string") {
    throw new SchemaError(`${what}.${k} isn't a string`);
  }
  return v;
}

function optStr(o: Obj, k: string, what: string): string | undefined {
  return o[k] === undefined || o[k] === null || o[k] === "" ? undefined : str(o, k, what);
}

function num(o: Obj, k: string, what: string): number {
  const v = o[k];
  if (typeof v !== "number" || !Number.isFinite(v)) {
    throw new SchemaError(`${what}.${k} isn't a number`);
  }
  return v;
}

function optNum(o: Obj, k: string, what: string): number | undefined {
  return o[k] === undefined || o[k] === null ? undefined : num(o, k, what);
}

function bool(o: Obj, k: string, what: string): boolean {
  const v = o[k];
  if (v === undefined) {
    return false;
  }
  if (typeof v !== "boolean") {
    throw new SchemaError(`${what}.${k} isn't a boolean`);
  }
  return v;
}

/** An array field; null and missing (Go's nil slice, omitempty) are empty. */
function arr<T>(o: Obj, k: string, what: string, each: (v: unknown, what: string) => T): T[] {
  const v = o[k];
  if (v === undefined || v === null) {
    return [];
  }
  if (!Array.isArray(v)) {
    throw new SchemaError(`${what}.${k} isn't an array`);
  }
  return v.map((x, i) => each(x, `${what}.${k}[${i}]`));
}

function strItem(v: unknown, what: string): string {
  if (typeof v !== "string") {
    throw new SchemaError(`${what} isn't a string`);
  }
  return v;
}

function mode(v: string, what: string): Mode {
  if (v !== "review" && v !== "live" && v !== "isolated") {
    throw new SchemaError(`${what} is ${JSON.stringify(v)}`);
  }
  return v;
}

export function parseVersion(v: unknown): VersionInfo {
  const o = obj(v, "version");
  return { version: str(o, "version", "version"), jsonSchema: num(o, "jsonSchema", "version") };
}

export function parseInstance(v: unknown, what = "instance"): Instance {
  const o = obj(v, what);
  return {
    name: str(o, "name", what),
    provider: str(o, "provider", what),
    status: str(o, "status", what),
    image: str(o, "image", what),
    profiles: arr(o, "profiles", what, strItem),
    ips: arr(o, "ips", what, strItem),
    mounts: arr(o, "mounts", what, (m, w) => {
      const mo = obj(m, w);
      return { host_path: str(mo, "host_path", w), guest_path: str(mo, "guest_path", w), writable: bool(mo, "writable", w) };
    }),
    confinement: optStr(o, "confinement", what),
    mode: mode(str(o, "mode", what), `${what}.mode`),
    reviewProject: optStr(o, "reviewProject", what),
    secrets: arr(o, "secrets", what, strItem),
    agents: optArr(o, "agents", what),
    modelProviders: arr(o, "modelProviders", what, strItem),
  };
}

/** A string list that is absent (no restriction) or present, maybe empty. */
function optArr(o: Obj, k: string, what: string): string[] | undefined {
  return o[k] === undefined || o[k] === null ? undefined : arr(o, k, what, strItem);
}

export function parseModelsSync(v: unknown): ModelsSync {
  const o = obj(v, "sync");
  const schemaVersion = num(o, "schemaVersion", "sync");
  if (schemaVersion !== 1) {
    throw new SchemaError(`models sync schemaVersion ${schemaVersion}`);
  }
  return {
    schemaVersion,
    sandbox: str(o, "sandbox", "sync"),
    providers: arr(o, "providers", "sync", (p, w) => {
      const po = obj(p, w);
      return {
        id: str(po, "id", w),
        baseUrl: str(po, "baseUrl", w),
        discover: str(po, "discover", w),
        discovered: bool(po, "discovered", w),
        note: optStr(po, "note", w),
        models: arr(po, "models", w, strItem),
      };
    }),
    files: arr(o, "files", "sync", (f, w) => {
      const fo = obj(f, w);
      return { path: str(fo, "path", w), harness: optStr(fo, "harness", w), written: bool(fo, "written", w), note: optStr(fo, "note", w) };
    }),
  };
}

function secretDecl(v: unknown, what: string): SecretDecl {
  const o = obj(v, what);
  return { name: str(o, "name", what), description: optStr(o, "description", what) };
}

export function parseSecretListing(v: unknown): SecretListing {
  const o = obj(v, "secrets");
  const schemaVersion = num(o, "schemaVersion", "secrets");
  if (schemaVersion !== 1) {
    throw new SchemaError(`secret list schemaVersion ${schemaVersion}`);
  }
  return {
    schemaVersion,
    sandbox: str(o, "sandbox", "secrets"),
    running: bool(o, "running", "secrets"),
    secrets: arr(o, "secrets", "secrets", (x, w) => {
      const so = obj(x, w);
      return {
        ...secretDecl(x, w),
        declared: bool(so, "declared", w),
        set: so.set === undefined || so.set === null ? undefined : bool(so, "set", w),
      };
    }),
  };
}

export function parseInstances(v: unknown): Instance[] {
  if (v === null) {
    return [];
  }
  if (!Array.isArray(v)) {
    throw new SchemaError("list isn't an array");
  }
  return v.map((x, i) => parseInstance(x, `list[${i}]`));
}

function parseFile(v: unknown, what: string): FileChange {
  const o = obj(v, what);
  return { status: str(o, "status", what), path: str(o, "path", what), protected: optStr(o, "protected", what) };
}

function parseTask(v: unknown, what: string): Task {
  const o = obj(v, what);
  return {
    name: str(o, "name", what),
    worktree: str(o, "worktree", what),
    base: str(o, "base", what),
    tip: optStr(o, "tip", what),
    commits: arr(o, "commits", what, (c, w) => {
      const co = obj(c, w);
      return { sha: str(co, "sha", w), subject: str(co, "subject", w) };
    }),
    files: arr(o, "files", what, parseFile),
    uncommitted: arr(o, "uncommitted", what, parseFile),
    hostRef: str(o, "hostRef", what),
    fetched: optStr(o, "fetched", what),
    hostAhead: optNum(o, "hostAhead", what),
    merged: bool(o, "merged", what),
  };
}

export function parseImageSuggestions(v: unknown): ImageSuggestions {
  const o = obj(v, "images");
  const schemaVersion = num(o, "schemaVersion", "images");
  if (schemaVersion !== 1) {
    throw new SchemaError(`image suggest schemaVersion ${schemaVersion}`);
  }
  return {
    schemaVersion,
    provider: str(o, "provider", "images"),
    images: arr(o, "images", "images", (m, w) => {
      const mo = obj(m, w);
      return {
        ref: str(mo, "ref", w),
        label: str(mo, "label", w),
        description: optStr(mo, "description", w),
        recommended: bool(mo, "recommended", w),
        source: str(mo, "source", w),
      };
    }),
    note: optStr(o, "note", "images"),
  };
}

export function parseChangesListing(v: unknown): ChangesListing {
  const o = obj(v, "changes");
  const schemaVersion = num(o, "schemaVersion", "changes");
  if (schemaVersion !== 1) {
    throw new SchemaError(`changes list schemaVersion ${schemaVersion}`);
  }
  return {
    schemaVersion,
    sandbox: str(o, "sandbox", "changes"),
    project: str(o, "project", "changes"),
    repo: str(o, "repo", "changes"),
    hostBranch: optStr(o, "hostBranch", "changes"),
    tasks: arr(o, "tasks", "changes", parseTask),
  };
}

export function parseCreatePlan(v: unknown): CreatePlan {
  const o = obj(v, "plan");
  const schemaVersion = num(o, "schemaVersion", "plan");
  if (schemaVersion !== 1) {
    throw new SchemaError(`create --plan schemaVersion ${schemaVersion}`);
  }
  const net = obj(o.network, "plan.network");
  const res = o.resources === undefined ? {} : obj(o.resources, "plan.resources");
  return {
    schemaVersion,
    name: str(o, "name", "plan"),
    provider: str(o, "provider", "plan"),
    image: str(o, "image", "plan"),
    profiles: arr(o, "profiles", "plan", strItem),
    agent: optStr(o, "agent", "plan"),
    mode: mode(str(o, "mode", "plan"), "plan.mode"),
    network: {
      unrestricted: bool(net, "unrestricted", "plan.network"),
      denyLAN: bool(net, "denyLAN", "plan.network"),
      allow: arr(net, "allow", "plan.network", (r, w) => {
        const ro = obj(r, w);
        return {
          domain: str(ro, "domain", w),
          ports: arr(ro, "ports", w, (p, pw) => {
            if (typeof p !== "number") {
              throw new SchemaError(`${pw} isn't a number`);
            }
            return p;
          }),
          lan: bool(ro, "lan", w),
          source: str(ro, "source", w),
        };
      }),
      ports: arr(net, "ports", "plan.network", (p, w) => {
        const po = obj(p, w);
        return { host: num(po, "host", w), guest: num(po, "guest", w), protocol: str(po, "protocol", w) };
      }),
      deny: arr(net, "deny", "plan.network", strItem),
      dropped: arr(net, "dropped", "plan.network", (d, w) => {
        const dobj = obj(d, w);
        return { domain: str(dobj, "domain", w), source: str(dobj, "source", w), deniedBy: str(dobj, "deniedBy", w) };
      }),
    },
    mounts: arr(o, "mounts", "plan", (m, w) => {
      const mo = obj(m, w);
      return {
        hostPath: str(mo, "hostPath", w),
        guestPath: str(mo, "guestPath", w),
        writable: bool(mo, "writable", w),
        review: bool(mo, "review", w),
      };
    }),
    packages: arr(o, "packages", "plan", strItem),
    resources: {
      cpuCores: typeof res.cpuCores === "number" ? res.cpuCores : undefined,
      memory: typeof res.memory === "string" ? res.memory : undefined,
      diskSize: typeof res.diskSize === "string" ? res.diskSize : undefined,
    },
    files: arr(o, "files", "plan", (f, w) => {
      const fo = obj(f, w);
      return { path: str(fo, "path", w), mode: str(fo, "mode", w), size: num(fo, "size", w) };
    }),
    secrets: arr(o, "secrets", "plan", secretDecl),
    agents: optArr(o, "agents", "plan"),
    modelProviders: arr(o, "modelProviders", "plan", (m, w) => {
      const mo = obj(m, w);
      return {
        id: str(mo, "id", w),
        name: str(mo, "name", w),
        baseUrl: str(mo, "baseUrl", w),
        discover: str(mo, "discover", w),
        apiKeySecret: optStr(mo, "apiKeySecret", w),
      };
    }),
  };
}

export interface Preset {
  name: string;
  description: string;
  allow: { domain: string; ports: number[] }[];
}

export function parsePresets(v: unknown): Preset[] {
  if (!Array.isArray(v)) {
    throw new SchemaError("profile presets isn't an array");
  }
  return v.map((x, i) => {
    const w = `presets[${i}]`;
    const o = obj(x, w);
    return {
      name: str(o, "name", w),
      description: str(o, "description", w),
      allow: arr(o, "allow", w, (r, rw) => {
        const ro = obj(r, rw);
        return {
          domain: str(ro, "domain", rw),
          ports: arr(ro, "ports", rw, (p, pw) => {
            if (typeof p !== "number") {
              throw new SchemaError(`${pw} isn't a number`);
            }
            return p;
          }),
        };
      }),
    };
  });
}

export function parseProfileNames(v: unknown): string[] {
  if (v === null) {
    return [];
  }
  if (!Array.isArray(v)) {
    throw new SchemaError("profile list isn't an array");
  }
  return v.map((x, i) => strItem(x, `profiles[${i}]`));
}

export interface NetworkRule {
  domain: string;
  ports: number[];
  /** This name may reach the LAN address it resolves to, on its ports. */
  lan: boolean;
}

export interface NetworkPolicyDoc {
  schemaVersion: number;
  name: string;
  denyLAN: boolean;
  allow: NetworkRule[];
  ports: { host: number; guest: number; protocol: string }[];
  added: NetworkRule[];
  removed: NetworkRule[];
  applied: boolean;
}

function parseRule(v: unknown, what: string): NetworkRule {
  const o = obj(v, what);
  return {
    domain: str(o, "domain", what),
    ports: arr(o, "ports", what, (p, pw) => {
      if (typeof p !== "number") {
        throw new SchemaError(`${pw} isn't a number`);
      }
      return p;
    }),
    lan: bool(o, "lan", what),
  };
}

export function parseNetworkDoc(v: unknown): NetworkPolicyDoc {
  const o = obj(v, "network");
  const schemaVersion = num(o, "schemaVersion", "network");
  if (schemaVersion !== 1) {
    throw new SchemaError(`network schemaVersion ${schemaVersion}`);
  }
  return {
    schemaVersion,
    name: str(o, "name", "network"),
    denyLAN: bool(o, "denyLAN", "network"),
    allow: arr(o, "allow", "network", parseRule),
    ports: arr(o, "ports", "network", (p, w) => {
      const po = obj(p, w);
      return { host: num(po, "host", w), guest: num(po, "guest", w), protocol: str(po, "protocol", w) };
    }),
    added: arr(o, "added", "network", parseRule),
    removed: arr(o, "removed", "network", parseRule),
    applied: bool(o, "applied", "network"),
  };
}

/** What a path in a sandbox is: links are told apart by what they point at. */
export type GuestFileType = "file" | "dir" | "link-file" | "link-dir" | "other";

export interface GuestEntry {
  name: string;
  type: GuestFileType;
  size: number;
  /** Seconds since the epoch. */
  mtime: number;
}

export interface GuestListing {
  sandbox: string;
  /** The folder listed, absolute (a ~ asked for comes back resolved). */
  path: string;
  entries: GuestEntry[];
}

export interface GuestStat {
  sandbox: string;
  path: string;
  exists: boolean;
  type?: GuestFileType;
  size: number;
  mtime: number;
}

export interface GuestMatch {
  /** Relative to the folder searched. */
  path: string;
  line: number;
  text: string;
}

export interface GuestSearch {
  sandbox: string;
  path: string;
  pattern: string;
  matches: GuestMatch[];
  truncated: boolean;
}

const GUEST_TYPES: readonly string[] = ["file", "dir", "link-file", "link-dir", "other"];

function guestType(o: Obj, k: string, what: string): GuestFileType {
  const t = str(o, k, what);
  if (!GUEST_TYPES.includes(t)) {
    throw new SchemaError(`${what}.${k} is ${JSON.stringify(t)}`);
  }
  return t as GuestFileType;
}

function absGuestPath(o: Obj, k: string, what: string): string {
  const p = str(o, k, what);
  if (!p.startsWith("/") || p.includes("\0")) {
    throw new SchemaError(`${what}.${k} isn't an absolute path`);
  }
  return p;
}

function filesHeader(v: unknown, what: string): Obj {
  const o = obj(v, what);
  const schemaVersion = num(o, "schemaVersion", what);
  if (schemaVersion !== 1) {
    throw new SchemaError(`${what} schemaVersion ${schemaVersion}`);
  }
  return o;
}

/** One name in a folder: never empty, ".", ".." or holding a "/". */
function entryName(o: Obj, what: string): string {
  const n = str(o, "name", what);
  if (n === "" || n === "." || n === ".." || n.includes("/") || n.includes("\0")) {
    throw new SchemaError(`${what}.name isn't a file name`);
  }
  return n;
}

export function parseGuestListing(v: unknown): GuestListing {
  const o = filesHeader(v, "files ls");
  return {
    sandbox: str(o, "sandbox", "files ls"),
    path: absGuestPath(o, "path", "files ls"),
    entries: arr(o, "entries", "files ls", (e, w) => {
      const eo = obj(e, w);
      return { name: entryName(eo, w), type: guestType(eo, "type", w), size: num(eo, "size", w), mtime: num(eo, "mtime", w) };
    }),
  };
}

export function parseGuestStat(v: unknown): GuestStat {
  const o = filesHeader(v, "files stat");
  const exists = bool(o, "exists", "files stat");
  return {
    sandbox: str(o, "sandbox", "files stat"),
    path: absGuestPath(o, "path", "files stat"),
    exists,
    type: exists ? guestType(o, "type", "files stat") : undefined,
    size: num(o, "size", "files stat"),
    mtime: num(o, "mtime", "files stat"),
  };
}

export function parseGuestSearch(v: unknown): GuestSearch {
  const o = filesHeader(v, "files grep");
  return {
    sandbox: str(o, "sandbox", "files grep"),
    path: absGuestPath(o, "path", "files grep"),
    pattern: str(o, "pattern", "files grep"),
    truncated: bool(o, "truncated", "files grep"),
    matches: arr(o, "matches", "files grep", (m, w) => {
      const mo = obj(m, w);
      const p = str(mo, "path", w);
      if (p === "" || p.startsWith("/") || p.split("/").includes("..") || p.includes("\0")) {
        throw new SchemaError(`${w}.path isn't a path inside the folder`);
      }
      const line = num(mo, "line", w);
      if (!Number.isInteger(line) || line < 1) {
        throw new SchemaError(`${w}.line isn't a line number`);
      }
      return { path: p, line, text: str(mo, "text", w) };
    }),
  };
}
