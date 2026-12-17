import { strict as assert } from "node:assert";
import * as fs from "node:fs";
import * as path from "node:path";
import { test } from "node:test";

const root = path.join(__dirname, "..", "..");
const pkg = JSON.parse(fs.readFileSync(path.join(root, "package.json"), "utf8"));
// Every source file but the tests, as one text: what registers commands
// and stores secrets is spread over several modules.
const source = fs
  .readdirSync(path.join(root, "src"))
  .filter((f) => f.endsWith(".ts"))
  .map((f) => fs.readFileSync(path.join(root, "src", f), "utf8"))
  .join("\n");

test("manifest: every command is declared, registered and in the palette's category", () => {
  const declared = new Set<string>(pkg.contributes.commands.map((c: { command: string }) => c.command));
  const registered = new Set([...source.matchAll(/register\("([^"]+)"/g)].map((m) => m[1]));
  assert.deepEqual([...registered].filter((c) => !declared.has(c)), [], "registered but not declared");
  assert.deepEqual([...declared].filter((c) => !registered.has(c)), [], "declared but not registered");
  for (const c of pkg.contributes.commands) {
    assert.equal(c.category, "agentctl", `${c.command} has no agentctl category`);
  }
});

test("manifest: every inline action is also on the right-click menu", () => {
  const items: { command: string; when: string; group: string }[] = pkg.contributes.menus["view/item/context"];
  for (const c of items) {
    assert.ok(pkg.contributes.commands.some((d: { command: string }) => d.command === c.command), `${c.command} in a menu isn't declared`);
  }
  for (const inline of items.filter((i) => i.group.startsWith("inline"))) {
    const sameItem = items.filter((i) => i.command === inline.command && !i.group.startsWith("inline"));
    assert.ok(sameItem.length > 0, `${inline.command} is inline only (${inline.when})`);
  }
});

test("manifest: the walkthrough's media exist", () => {
  for (const w of pkg.contributes.walkthroughs) {
    assert.ok(source.includes(`#${w.id}\``), `the walkthrough command doesn't open ${w.id}`);
    for (const s of w.steps) {
      assert.ok(fs.existsSync(path.join(root, s.media.markdown)), `${s.media.markdown} is missing`);
    }
  }
});

test("manifest: secrets never reach argv or the keychain unasked", () => {
  // The value goes to setSecret, which passes it as stdin; the keychain
  // is written only behind the "Remember" choice.
  assert.ok(/c\.setSecret\(name, decl\.name, value\)/.test(source));
  const stores = [...source.matchAll(/\.store\(/g)];
  assert.equal(stores.length, 1, "one place stores a secret");
  assert.ok(/remember\.id === "yes"\) \{\s*await store\.store/.test(source), "the keychain is written only when asked");
});
