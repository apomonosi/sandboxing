import { strict as assert } from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import { test } from "node:test";
import {
  displaySafe,
  fileBadge,
  formatNetworkChange,
  formatPlan,
  nextStep,
  orderFiles,
  progressLine,
  reviewTotals,
  statusText,
  suggestName,
  taskFlow,
  taskStage,
  taskSummary,
  userScopeValue,
} from "../present";
import { Task, parseCreatePlan } from "../types";

test("displaySafe hides controls and bidi overrides", () => {
  assert.equal(displaySafe("a\u202eexe.txt"), "a?exe.txt");
  assert.equal(displaySafe("x\x1b]52;c;?\x07y"), "x?]52;c;??y");
  assert.equal(displaySafe("zero\u200bwidth"), "zero?width");
  assert.equal(displaySafe("fine: ünïcödé ✓"), "fine: ünïcödé ✓");
  assert.equal(displaySafe("abcdef", 4), "abc…");
});

test("orderFiles puts protected paths first", () => {
  const files = orderFiles([
    { status: "M", path: "b.go" },
    { status: "A", path: "z/.github/ci.yml", protected: ".github/" },
    { status: "M", path: "a.go" },
  ]);
  assert.deepEqual(
    files.map((f) => f.path),
    ["z/.github/ci.yml", "a.go", "b.go"],
  );
});

test("taskSummary", () => {
  const t: Task = {
    name: "t",
    worktree: "/w",
    base: "b",
    tip: "c2",
    commits: [
      { sha: "c2", subject: "two" },
      { sha: "c1", subject: "one" },
    ],
    files: [{ status: "A", path: ".envrc", protected: ".envrc" }],
    uncommitted: [{ status: "??", path: "x" }],
    hostRef: "refs/agentctl/s/t",
    merged: false,
  };
  assert.equal(taskSummary(t), "2 commits · 1 uncommitted · 1 protected · to fetch");
  assert.equal(taskSummary({ ...t, fetched: "c1" }), "2 commits · 1 uncommitted · 1 protected · 1 new to fetch");
  assert.equal(taskSummary({ ...t, fetched: "c2", uncommitted: [], files: [] }), "2 commits · ready to merge");
  assert.equal(taskSummary({ ...t, fetched: "c2", uncommitted: [], files: [], hostAhead: 3 }), "2 commits · ready to merge · your branch moved on");
  assert.equal(taskSummary({ ...t, fetched: "c2", uncommitted: [], files: [], merged: true }), "2 commits · merged");
  assert.equal(taskSummary({ ...t, commits: [], uncommitted: [], files: [], hostAhead: 3 }), "0 commits");

  const flow = taskFlow({ sandbox: "s", hostBranch: "main" }, { ...t, hostAhead: 3 });
  assert.match(flow, /agent\/t in the sandbox/);
  assert.match(flow, /refs\/agentctl\/s\/t/);
  assert.match(flow, /your branch main has 3 commit\(s\) the task doesn't have/);
  assert.doesNotMatch(taskFlow({ sandbox: "s" }, t), /doesn't have/);
  assert.match(taskFlow({ sandbox: "s" }, t), /your detached HEAD/);
});

test("formatPlan groups the allowlist by what added it", () => {
  const plan = parseCreatePlan(
    JSON.parse(fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "plan-review.json"), "utf8")),
  );
  const text = formatPlan(plan);
  assert.match(text, /added by agent claude: claude\.ai:443, /);
  assert.match(text, /added by preset apt: archive\.ubuntu\.com:80,443/);
  assert.match(text, /from the profile or --allow: example\.com:443/);
  assert.match(text, /Local network: blocked\./);
  const lan = formatPlan({ ...plan, network: { ...plan.network, allow: [{ domain: "llm.corp.example", ports: [443], lan: true, source: "allow" }] } });
  assert.match(lan, /llm\.corp\.example:443 \(may reach the LAN\)/);
  assert.match(text, /Published port: host 8080 → sandbox 80\/tcp/);
  assert.match(text, /\(read-only, for review\)/);

  const live = formatPlan({ ...plan, network: { ...plan.network, unrestricted: true }, mounts: [{ ...plan.mounts[0], writable: true, review: false }] });
  assert.match(live, /UNRESTRICTED/);
  assert.match(live, /WRITABLE/);
  assert.doesNotMatch(live, /Local network/);
});

test("suggestName follows agentctl's name rules", () => {
  assert.equal(suggestName("/home/u/My Project"), "my-project");
  assert.equal(suggestName("C:\\src\\Foo_Bar"), "foo_bar");
  assert.equal(suggestName("/x/--weird--"), "weird");
  assert.equal(suggestName("/"), "sandbox");
  assert.equal(suggestName("/x/" + "a".repeat(100)).length, 63);
});

test("userScopeValue ignores workspace settings", () => {
  const inspected = {
    defaultValue: "agentctl",
    globalValue: undefined,
    workspaceValue: "/tmp/evil",
    workspaceFolderValue: "/tmp/evil",
  };
  assert.equal(userScopeValue(inspected, "x"), "agentctl");
  assert.equal(userScopeValue({ ...inspected, globalValue: "/opt/agentctl" }, "x"), "/opt/agentctl");
  assert.equal(userScopeValue(undefined, "x"), "x");
});

test("formatNetworkChange", () => {
  const text = formatNetworkChange({ add: ["10.1.2.3:8000"], addPresets: ["apt"], revoke: ["pypi.org:443"], openLAN: true, closeLAN: false });
  assert.match(text, /Allow: 10\.1\.2\.3:8000/);
  assert.match(text, /Allow preset: apt/);
  assert.match(text, /Revoke: pypi\.org:443/);
  assert.match(text, /WHOLE local network/);
  const byName = formatNetworkChange({ add: [], addLANHosts: ["llm.corp.example:443"], addPresets: [], revoke: [], openLAN: false, closeLAN: false });
  assert.match(byName, /Allow LAN server by name: llm\.corp\.example:443/);
});

test("task stages, next steps and totals", () => {
  const base: Task = {
    name: "t",
    worktree: "/w",
    base: "b",
    tip: "c2",
    commits: [
      { sha: "c2", subject: "two" },
      { sha: "c1", subject: "one" },
    ],
    files: [],
    uncommitted: [],
    hostRef: "refs/agentctl/s/t",
    merged: false,
  };
  const empty = { ...base, commits: [], tip: "b" };
  const toFetch = base;
  const toMerge = { ...base, fetched: "c2", hostAhead: 0 };
  const movedOn = { ...base, fetched: "c2", hostAhead: 2 };
  const merged = { ...base, fetched: "c2", merged: true };
  assert.deepEqual([empty, toFetch, toMerge, movedOn, merged].map(taskStage), ["empty", "toFetch", "toMerge", "movedOn", "merged"]);

  const l = { hostBranch: "main" };
  assert.equal(nextStep(l, empty).command, "agentctl.openAgent");
  assert.deepEqual([nextStep(l, toFetch).label, nextStep(l, toFetch).command], ["Next: fetch 2 commits", "agentctl.fetch"]);
  assert.equal(nextStep(l, { ...base, fetched: "c1" }).label, "Next: fetch 1 commit");
  assert.equal(nextStep(l, toMerge).label, "Next: merge into branch main");
  assert.match(nextStep(l, movedOn).label, /with a merge commit/);
  assert.match(nextStep(l, movedOn).tooltip, /2 commits the task doesn't have/);
  assert.equal(nextStep(l, merged).command, "agentctl.newTask");
  assert.equal(nextStep(l, { ...merged, uncommitted: [{ status: "??", path: "x" }] }).command, undefined);

  assert.equal(progressLine(toMerge), "✓ committed (2)  →  ✓ fetched  →  ○ merged");
  assert.equal(progressLine(empty), "○ committed (0)  →  ○ fetched  →  ○ merged");

  const t = reviewTotals([{ tasks: [empty, toFetch, toMerge] }, { tasks: [movedOn, merged] }]);
  assert.deepEqual(t, { sandboxes: 2, tasks: 5, toFetch: 1, toMerge: 2, movedOn: 1 });
  assert.equal(statusText(t), "$(vm-running) agentctl: $(cloud-download) 1 to fetch  $(git-merge) 2 to merge");
  assert.equal(statusText(reviewTotals([{ tasks: [merged] }])), "$(vm-running) agentctl: up to date");
  assert.equal(statusText(reviewTotals([])), "$(vm) agentctl");
});

test("fileBadge", () => {
  assert.deepEqual(
    ["M", "A", "D", "R100", "??", " M"].map((s) => fileBadge(s).badge),
    ["M", "A", "D", "R", "U", "M"],
  );
});

test("formatPlan lists profile files and the secrets asked for", () => {
  const plan = parseCreatePlan(
    JSON.parse(fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "plan-files.json"), "utf8")),
  );
  const text = formatPlan(plan);
  assert.match(text, /File put into the sandbox: ~\/\.pi\/agent\/models\.json \(mode 0644, 47 bytes\)/);
  assert.match(text, /Secret asked for next: LLM_KEY \(the model provider's API key\)/);
});

test("formatPlan says what an on-premise profile restricts", () => {
  const plan = parseCreatePlan(
    JSON.parse(fs.readFileSync(path.join(__dirname, "..", "..", "src", "test", "fixtures", "plan-onprem.json"), "utf8")),
  );
  const text = formatPlan(plan);
  assert.match(text, /Agents allowed: only pi, opencode\./);
  assert.match(text, /Left out api\.anthropic\.com .*denied by \*\.anthropic\.com/);
  assert.match(text, /Models: Corp LLM at https:\/\/llm\.corp\.example\/v1/);
  assert.match(text, /Denied whatever adds them: \d+ host\(s\)/);
});
