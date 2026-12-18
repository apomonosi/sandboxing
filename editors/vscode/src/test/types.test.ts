import { strict as assert } from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import { test } from "node:test";
import { missingFeatures } from "../agentctl";
import {
  SchemaError,
  parseChangesListing,
  parseImageSuggestions,
  parseCreatePlan,
  parseInstance,
  parseInstances,
  parseNetworkDoc,
  parsePresets,
  parseProfileNames,
  parseModelsSync,
  parseSecretListing,
  parseVersion, parseGuestListing, parseGuestSearch, parseGuestStat } from "../types";

const FIXTURES = path.join(__dirname, "..", "..", "src", "test", "fixtures");

function load(dir: string, file: string): unknown {
  return JSON.parse(fs.readFileSync(path.join(dir, file), "utf8"));
}

const parsers: Record<string, (v: unknown) => unknown> = {
  "version.json": parseVersion,
  "list.json": parseInstances,
  "status.json": (v) => parseInstance(v),
  "plan-review.json": parseCreatePlan,
  "plan-live.json": parseCreatePlan,
  "changes.json": parseChangesListing,
  "changes-empty.json": parseChangesListing,
  "images.json": parseImageSuggestions,
  "presets.json": parsePresets,
  "profiles.json": parseProfileNames,
  "network.json": parseNetworkDoc,
  "network-change.json": parseNetworkDoc,
  "plan-files.json": parseCreatePlan,
  "secrets.json": parseSecretListing,
  "status-secrets.json": (v) => parseInstance(v),
  "plan-onprem.json": parseCreatePlan,
  "models-sync.json": parseModelsSync,
  "files-ls.json": parseGuestListing,
  "files-stat.json": parseGuestStat,
  "files-grep.json": parseGuestSearch,
  "status-onprem.json": (v) => parseInstance(v),
};

// The documents agentctl itself printed: the checked-in copies, and in
// CI a fresh set from this commit's Go code (AGENTCTL_JSON_CONTRACT_DIR,
// written by internal/cli's TestJSONContract).
const dirs = [FIXTURES];
if (process.env.AGENTCTL_JSON_CONTRACT_DIR) {
  dirs.push(process.env.AGENTCTL_JSON_CONTRACT_DIR);
}

// Every feature the extension checks for is one agentctl announces: a
// name added on one side only fails here, not on a user's machine.
for (const dir of dirs) {
  test(`version.json from ${dir === FIXTURES ? "fixtures" : "the CLI"} has every feature the extension uses`, () => {
    const v = parseVersion(load(dir, "version.json"));
    assert.deepEqual(missingFeatures(v), []);
  });
}

for (const dir of dirs) {
  for (const [file, parse] of Object.entries(parsers)) {
    test(`parses ${file} from ${dir === FIXTURES ? "fixtures" : "the CLI"}`, () => {
      parse(load(dir, file));
    });
  }
}

test("list fixture: modes and review project", () => {
  const list = parseInstances(load(FIXTURES, "list.json"));
  assert.deepEqual(
    list.map((i) => [i.name, i.mode, i.status]),
    [
      ["demo", "review", "running"],
      ["other", "live", "stopped"],
    ],
  );
  assert.equal(list[0].reviewProject, "/tmp/T/003/proj");
  assert.deepEqual(list[0].profiles, []);
  assert.deepEqual(list[1].ips, []);
});

test("changes fixture: protected file and task state", () => {
  const c = parseChangesListing(load(FIXTURES, "changes.json"));
  assert.equal(c.tasks.length, 2);
  const [def, second] = c.tasks;
  assert.equal(def.commits.length, 1);
  assert.equal(def.files.find((f) => f.path === ".vscode/settings.json")?.protected, ".vscode/");
  assert.equal(def.fetched, undefined);
  assert.equal(def.hostAhead, 0);
  assert.equal(c.hostBranch, "main");
  assert.equal(second.commits.length, 0);
});

test("plan fixture: sources", () => {
  const p = parseCreatePlan(load(FIXTURES, "plan-review.json"));
  const sources = new Set(p.network.allow.map((r) => r.source));
  assert.ok(sources.has("agent:claude"));
  assert.ok(sources.has("preset:apt"));
  assert.ok(sources.has("allow"));
  assert.equal(p.mounts[0].review, true);
});

test("rejects documents of the wrong shape", () => {
  assert.throws(() => parseInstances({}), SchemaError);
  assert.throws(() => parseInstance({ name: "x", provider: "p", status: "s", image: "i", mode: "yolo" }), SchemaError);
  assert.throws(() => parseInstance({ name: 1 }), SchemaError);
  assert.throws(() => parseChangesListing({ schemaVersion: 2, sandbox: "", project: "", repo: "", tasks: [] }), SchemaError);
  assert.throws(
    () => parseChangesListing({ schemaVersion: 1, sandbox: "", project: "", repo: "", tasks: [{ name: "t", files: "x" }] }),
    SchemaError,
  );
  assert.throws(() => parseVersion({ version: "1", jsonSchema: "1" }), SchemaError);
});

test("presets fixture has apt and pypi", () => {
  const names = parsePresets(load(FIXTURES, "presets.json")).map((p) => p.name);
  assert.ok(names.includes("apt") && names.includes("pypi"), names.join(","));
});

test("network fixtures", () => {
  const show = parseNetworkDoc(load(FIXTURES, "network.json"));
  assert.ok(show.denyLAN);
  assert.ok(show.allow.some((r) => r.domain === "10.1.2.3" && r.ports[0] === 8000 && !r.lan));
  assert.ok(show.allow.some((r) => r.domain === "llm.corp.example" && r.ports[0] === 443 && r.lan));
  const change = parseNetworkDoc(load(FIXTURES, "network-change.json"));
  assert.deepEqual(change.removed, [{ domain: "pypi.org", ports: [443], lan: false }]);
  assert.equal(change.applied, true);
});

test("images fixture: Lima's spelling, checked against its templates", () => {
  const im = parseImageSuggestions(load(FIXTURES, "images.json"));
  assert.equal(im.provider, "lima");
  assert.ok(im.images.every((i) => i.ref.startsWith("template://")));
  assert.equal(im.images.filter((i) => i.recommended).length, 1);
  assert.ok(im.images.some((i) => i.source === "lima"));
});

test("files and secrets fixtures: names, never values or content", () => {
  const plan = parseCreatePlan(load(FIXTURES, "plan-files.json"));
  assert.deepEqual(plan.files, [{ path: ".pi/agent/models.json", mode: "0644", size: 47 }]);
  assert.deepEqual(plan.secrets, [{ name: "LLM_KEY", description: "the model provider's API key" }]);
  assert.deepEqual(parseCreatePlan(load(FIXTURES, "plan-live.json")).secrets, []);
  const list = parseSecretListing(load(FIXTURES, "secrets.json"));
  assert.ok(list.running);
  assert.deepEqual(
    list.secrets.map((s) => [s.name, s.declared, s.set]),
    [
      ["LLM_KEY", true, false],
      ["EXTRA_TOKEN", false, true],
    ],
  );
  assert.deepEqual(parseInstance(load(FIXTURES, "status-secrets.json")).secrets, ["LLM_KEY"]);
  assert.deepEqual(parseInstances(load(FIXTURES, "list.json"))[0].secrets, []);
  // An agentctl from before secrets: no fields, no secrets.
  const old = load(FIXTURES, "plan-review.json") as Record<string, unknown>;
  delete old.files;
  delete old.secrets;
  assert.deepEqual(parseCreatePlan(old).files, []);
});

test("on-premise fixtures: agents, denied hosts, models", () => {
  const plan = parseCreatePlan(load(FIXTURES, "plan-onprem.json"));
  assert.deepEqual(plan.agents, ["pi", "opencode"]);
  assert.ok(plan.network.deny.includes("*.anthropic.com"));
  assert.deepEqual(plan.network.dropped, [{ domain: "api.anthropic.com", source: "agent:pi", deniedBy: "*.anthropic.com" }]);
  assert.ok(!plan.network.allow.some((r) => r.domain === "api.anthropic.com"));
  assert.equal(plan.modelProviders[0].id, "corp");
  assert.equal(plan.secrets[0].name, "LLM_KEY");
  // No restriction: no agents field at all.
  assert.equal(parseCreatePlan(load(FIXTURES, "plan-review.json")).agents, undefined);
  const st = parseInstance(load(FIXTURES, "status-onprem.json"));
  assert.deepEqual(st.agents, ["pi", "opencode"]);
  assert.deepEqual(st.modelProviders, ["corp"]);
  const sync = parseModelsSync(load(FIXTURES, "models-sync.json"));
  assert.deepEqual(sync.providers[0].models, ["small", "big"]);
  assert.deepEqual(
    sync.files.map((f) => [f.harness ?? "", f.written]),
    [
      ["pi", true],
      ["opencode", true],
      ["", true],
    ],
  );
});
