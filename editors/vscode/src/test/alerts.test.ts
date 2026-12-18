import { test } from "node:test";
import * as assert from "node:assert/strict";
import { NoticeGate, noticeMessage, parseNotices, splitComplete } from "../alerts";

test("notify file lines", () => {
  const text = [
    '{"time":"2026-12-17T10:00:00Z","kind":"osc9","text":"Claude needs your permission"}',
    '{"time":"2026-12-17T10:00:02Z","kind":"bell","text":""}',
    "not json",
    '{"kind":"exec","text":"rm -rf /"}',
    '{"kind":"osc777","text":42}',
    "[]",
    '{"kind":"osc777","text":"a\\u001b[31mb\\u202e"}',
    '{"kind":"osc7501","text":"worker: Waiting for a reply"}',
    "",
  ].join("\n");
  assert.deepEqual(parseNotices(text), [
    { kind: "osc9", text: "Claude needs your permission" },
    { kind: "bell", text: "" },
    { kind: "osc777", text: "a?[31mb?" },
    { kind: "osc7501", text: "worker: Waiting for a reply" },
  ]);
  assert.equal(parseNotices(`{"kind":"osc9","text":"${"x".repeat(500)}"}`)[0].text.length, 200);
});

test("partial lines wait", () => {
  assert.deepEqual(splitComplete('{"a":1}\n{"b"'), ['{"a":1}\n', '{"b"']);
  assert.deepEqual(splitComplete("{"), ["", "{"]);
  assert.deepEqual(splitComplete("x\n"), ["x\n", ""]);
});

test("notice message", () => {
  assert.equal(noticeMessage("fix-docs", "demo", { kind: "bell", text: "" }), "fix-docs in demo needs you");
  assert.equal(noticeMessage("t", "s", { kind: "osc9", text: "done" }), "t in s: done");
});

test("notice gate", () => {
  const g = new NoticeGate(30_000);
  assert.ok(g.allow("a", 0));
  assert.ok(!g.allow("a", 10_000));
  assert.ok(g.allow("b", 10_000));
  assert.ok(g.allow("a", 30_000));
  g.forget("a");
  assert.ok(g.allow("a", 30_001));
});
