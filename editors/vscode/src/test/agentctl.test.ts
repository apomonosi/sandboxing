import { strict as assert } from "node:assert";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { after, before, beforeEach, test } from "node:test";
import {
  Agentctl,
  AgentctlError,
  REQUIRED_FEATURES,
  SUPPORTED_JSON_SCHEMA,
  missingFeatures,
  outdatedMessage,
  allowEntryProblem,
  lanEntryProblem,
  lanHostProblem,
  ruleEntry,
  splitAllowEntries,
} from "../agentctl";

// A stand-in agentctl: logs its argv, prints $STUB_STDOUT's file, exits
// with $STUB_EXIT.
const STUB = `#!/usr/bin/env node
const fs = require("fs");
fs.appendFileSync(process.env.STUB_LOG, JSON.stringify(process.argv.slice(2)) + "\\n");
if (process.env.STUB_STDIN) fs.writeFileSync(process.env.STUB_STDIN, fs.readFileSync(0));
if (process.env.STUB_STDOUT) process.stdout.write(fs.readFileSync(process.env.STUB_STDOUT));
if (process.env.STUB_STDERR) process.stderr.write(process.env.STUB_STDERR);
process.exit(Number(process.env.STUB_EXIT || 0));
`;

let dir: string;
let bin: string;
let logFile: string;

before(() => {
  dir = fs.mkdtempSync(path.join(os.tmpdir(), "agentctl-ext-"));
  bin = path.join(dir, "agentctl");
  fs.writeFileSync(bin, STUB, { mode: 0o755 });
  logFile = path.join(dir, "log");
  process.env.STUB_LOG = logFile;
});

after(() => fs.rmSync(dir, { recursive: true, force: true }));

beforeEach(() => {
  fs.writeFileSync(logFile, "");
  delete process.env.STUB_STDOUT;
  delete process.env.STUB_STDERR;
  delete process.env.STUB_EXIT;
  delete process.env.STUB_STDIN;
});

function calls(): string[][] {
  return fs
    .readFileSync(logFile, "utf8")
    .split("\n")
    .filter((l) => l !== "")
    .map((l) => JSON.parse(l));
}

function stdout(s: string): void {
  const f = path.join(dir, "stdout");
  fs.writeFileSync(f, s);
  process.env.STUB_STDOUT = f;
}

const skip = process.platform === "win32" ? "the stub is a shebang script" : false;

test("file names from the sandbox stay positional", { skip }, async () => {
  const c = new Agentctl({ bin, provider: "lima" });
  await c.apply("demo", "default", ["--allow-protected", "a b.txt"], false);
  await c.show("demo", "default", "--base", "tip");
  await c.show("demo", "default", "x", "base");
  await c.discard("demo", "t", ["-rf"]);
  assert.deepEqual(calls(), [
    ["--provider=lima", "changes", "apply", "--", "demo", "default", "--allow-protected", "a b.txt"],
    ["--provider=lima", "changes", "show", "--", "demo", "default", "--base"],
    ["--provider=lima", "changes", "show", "--base", "--", "demo", "default", "x"],
    ["--provider=lima", "changes", "discard", "--", "demo", "t", "-rf"],
  ]);
});

test("merge and create flags", { skip }, async () => {
  const c = new Agentctl({ bin });
  await c.merge("demo", "t", { mergeCommit: true, allowProtected: false });
  await c.create({ name: "demo", image: "images:ubuntu/24.04", project: "/p", mode: "review", agent: "claude" });
  await c.create({ name: "l", image: "i", project: "/p", mode: "live" });
  assert.deepEqual(calls(), [
    ["changes", "merge", "--merge-commit", "--", "demo", "t"],
    ["create", "--image=images:ubuntu/24.04", "--mount-none", "--mount-review=/p", "--agent=claude", "--", "demo"],
    ["create", "--image=i", "--mount-only=/p:w", "--", "l"],
  ]);
});

test("createArgs: extra folders and the profile's own", () => {
  const scratch = { host: "/data/scratch", writable: true };
  const cases = { host: "/data/cases", guest: "/cases", writable: false };
  assert.deepEqual(Agentctl.createArgs({ name: "r", image: "i", project: "/p", mode: "review", mounts: [scratch, cases] }), [
    "create",
    "--image=i",
    "--mount-only=/data/scratch:w",
    "--mount-only=/data/cases:/cases:ro",
    "--mount-review=/p",
    "--",
    "r",
  ]);
  assert.deepEqual(Agentctl.createArgs({ name: "r", image: "i", project: "/p", mode: "review", mounts: "profile" }), [
    "create",
    "--image=i",
    "--mount-review=/p",
    "--",
    "r",
  ]);
  assert.deepEqual(Agentctl.createArgs({ name: "l", image: "i", project: "/p", mode: "live", mounts: [scratch] }), [
    "create",
    "--image=i",
    "--mount-only=/p:w",
    "--mount-only=/data/scratch:w",
    "--",
    "l",
  ]);
  assert.deepEqual(Agentctl.createArgs({ name: "x", image: "i", mode: "isolated", mounts: [] }), [
    "create",
    "--image=i",
    "--mount-none",
    "--",
    "x",
  ]);
});

test("plan asks for JSON and parses it", { skip }, async () => {
  stdout(fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "plan-review.json"), "utf8"));
  const plan = await new Agentctl({ bin }).plan({ name: "demo", image: "i", mode: "isolated" });
  assert.equal(plan.agent, "claude");
  assert.deepEqual(calls(), [["--output=json", "create", "--plan", "--image=i", "--mount-none", "--", "demo"]]);
});

test("setSecret: the value goes over stdin, never argv", { skip }, async () => {
  const got = path.join(dir, "stdin");
  process.env.STUB_STDIN = got;
  await new Agentctl({ bin }).setSecret("demo", "LLM_KEY", "sk-secret");
  assert.deepEqual(calls(), [["secret", "set", "--", "demo", "LLM_KEY"]]);
  assert.equal(fs.readFileSync(got, "utf8"), "sk-secret");
});

test("secrets: lists as JSON", { skip }, async () => {
  stdout(fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "secrets.json"), "utf8"));
  const l = await new Agentctl({ bin }).secrets("keyed");
  assert.equal(l.secrets[0].name, "LLM_KEY");
  assert.deepEqual(calls(), [["--output=json", "secret", "list", "--", "keyed"]]);
});

test("version: refuses an unknown schema", { skip }, async () => {
  stdout(JSON.stringify({ version: "1.2.3", jsonSchema: SUPPORTED_JSON_SCHEMA }));
  assert.equal((await new Agentctl({ bin }).version()).version, "1.2.3");
  stdout(JSON.stringify({ version: "9.0.0", jsonSchema: SUPPORTED_JSON_SCHEMA + 1 }));
  await assert.rejects(new Agentctl({ bin }).version(), /speaks JSON schema 2/);
});

test("errors carry agentctl's message", { skip }, async () => {
  process.env.STUB_EXIT = "1";
  process.env.STUB_STDERR = "agentctl: no such instance\n";
  await assert.rejects(new Agentctl({ bin }).start("x"), (e: unknown) => {
    assert.ok(e instanceof AgentctlError);
    assert.equal(e.message, "agentctl: no such instance");
    assert.equal(e.code, 1);
    return true;
  });
});

test("non-JSON output is an error, not a crash", { skip }, async () => {
  stdout("Last login: today\n[]");
  await assert.rejects(new Agentctl({ bin }).list(), /isn't JSON/);
});

test("a missing binary says how to fix it", async () => {
  await assert.rejects(new Agentctl({ bin: path.join(os.tmpdir(), "no-such-agentctl-binary") }).list(), /agentctl not found/);
});

test("agent terminal argv", () => {
  const c = new Agentctl({ bin: "agentctl" });
  assert.deepEqual(c.agentTerminalArgs("demo", "/home/u/proj.agentctl/default", ["claude", "--continue"]), [
    "exec",
    "--tty",
    "--workdir=/home/u/proj.agentctl/default",
    "demo",
    "--",
    "sh",
    "-lc",
    'exec "$@"',
    "sh",
    "claude",
    "--continue",
  ]);
  assert.deepEqual(c.agentTerminalArgs("demo", "/w", ["pi"], "/s/n.jsonl").slice(0, 5), ["exec", "--tty", "--workdir=/w", "--notify-file=/s/n.jsonl", "demo"]);
  assert.throws(() => c.agentTerminalArgs("demo", "relative/dir", ["claude"]), /absolute/);
  assert.throws(() => c.agentTerminalArgs("demo", "/w", []), /no agent command/);
});

test("network flags", () => {
  assert.deepEqual(
    Agentctl.createArgs({
      name: "demo",
      image: "i",
      project: "/p",
      mode: "review",
      agent: "claude",
      allow: ["inference.corp.example.com:443", "10.1.2.3:8000"],
      allowPresets: ["apt", "pypi"],
      allowLAN: true,
      allowLANHosts: ["llm.corp.example:443"],
    }),
    [
      "create",
      "--image=i",
      "--mount-none",
      "--mount-review=/p",
      "--allow=inference.corp.example.com:443",
      "--allow=10.1.2.3:8000",
      "--allow-preset=apt",
      "--allow-preset=pypi",
      "--allow-lan-host=llm.corp.example:443",
      "--allow-lan",
      "--agent=claude",
      "--",
      "demo",
    ],
  );
});

test("allow entries as typed", () => {
  assert.deepEqual(splitAllowEntries("  a.example.com:80,443\n10.0.0.5:8000  https://x.example.com/simple "), [
    "a.example.com:80,443",
    "10.0.0.5:8000",
    "https://x.example.com/simple",
  ]);
  assert.match(allowEntryProblem("--allow-lan") ?? "", /can't start with/);
  assert.equal(allowEntryProblem("10.0.0.5:8000"), undefined);
});

test("network argv: entries after --", { skip }, async () => {
  stdout(fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "network-change.json"), "utf8"));
  const c = new Agentctl({ bin });
  await c.networkAllow("demo", ["10.1.2.3:8000", "--lan"], ["apt"], false);
  await c.networkAllow("demo", [], [], false, ["llm.corp.example:443"]);
  await c.networkRevoke("demo", ["pypi.org:443"], [], true);
  await c.networkShow("demo");
  assert.deepEqual(calls(), [
    ["--output=json", "network", "allow", "--allow-preset=apt", "--", "demo", "10.1.2.3:8000", "--lan"],
    ["--output=json", "network", "allow", "--allow-lan-host=llm.corp.example:443", "--", "demo"],
    ["--output=json", "network", "revoke", "--lan", "--", "demo", "pypi.org:443"],
    ["--output=json", "network", "show", "--", "demo"],
  ]);
});

test("lanHostProblem mirrors agentctl's --allow-lan-host checks", () => {
  assert.equal(lanHostProblem("llm.corp.example:443"), undefined);
  assert.equal(lanHostProblem("llm.corp.example:443,8443"), undefined);
  assert.match(lanHostProblem("llm.corp.example") ?? "", /has no port/);
  assert.match(lanHostProblem("*.corp.example:443") ?? "", /wildcard/);
  assert.match(lanHostProblem("https://llm.corp.example") ?? "", /not a URL/);
  assert.match(lanHostProblem("-x:443") ?? "", /can't start with/);
});

test("ruleEntry writes rules back as entries", () => {
  assert.equal(ruleEntry({ domain: "pypi.org", ports: [443], lan: false }), "pypi.org:443");
  assert.equal(ruleEntry({ domain: "example.com", ports: [80, 443], lan: false }), "example.com:80,443");
  assert.equal(ruleEntry({ domain: "example.com", ports: [], lan: false }), "example.com");
  assert.equal(ruleEntry({ domain: "fd00::1", ports: [8000], lan: false }), "[fd00::1]:8000");
});

// The same table internal/profile's TestLANCases runs agentctl's own
// check against.
test("lanEntryProblem agrees with agentctl", () => {
  const cases: { entry: string; refused: boolean }[] = JSON.parse(
    fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "lan-cases.json"), "utf8"),
  );
  for (const c of cases) {
    assert.equal(lanEntryProblem(c.entry, true) !== undefined, c.refused, c.entry);
    assert.equal(lanEntryProblem(c.entry, false), undefined, c.entry);
  }
  assert.match(lanEntryProblem("10.20.30.40", true) ?? "", /add the port\(s\), e\.g\. 10\.20\.30\.40:443/);
});

test("version: an agentctl without the features this extension uses is outdated", () => {
  const all = Object.keys(REQUIRED_FEATURES);
  // One from before features were listed: everything is missing.
  const old = { version: "dev", jsonSchema: 1, commit: "28759ff0a1b2", features: [] };
  assert.deepEqual(missingFeatures(old), all);
  assert.match(outdatedMessage(old) ?? "", /commit 28759ff0a1b2\) is older than this extension.*sending review notes/);
  // One that lacks only ~/ paths in files: review notes is what breaks.
  const noHome = { ...old, features: all.filter((f) => f !== "files-home") };
  assert.deepEqual(missingFeatures(noHome), ["files-home"]);
  assert.match(outdatedMessage(noHome) ?? "", /won't work: sending review notes to the agent\./);
  assert.equal(outdatedMessage({ ...old, features: [...all, "something-newer"] }), undefined);
});

test("hasFeature asks agentctl version", { skip }, async () => {
  stdout(JSON.stringify({ version: "1", jsonSchema: 1, features: ["exec-notify-file"] }));
  const c = new Agentctl({ bin });
  assert.equal(await c.hasFeature("exec-notify-file"), true);
  assert.equal(await c.hasFeature("files-home"), false);
  assert.deepEqual(calls().at(-1), ["--output=json", "version"]);
  process.env.STUB_EXIT = "1";
  assert.equal(await c.hasFeature("exec-notify-file"), false);
});
