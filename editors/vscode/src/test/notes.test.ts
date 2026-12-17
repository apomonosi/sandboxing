import { test } from "node:test";
import * as assert from "node:assert/strict";
import { noteTarget, notesFile, notesMarkdown, notesPrompt } from "../notes";

const listings = [{ sandbox: "demo", tasks: [{ name: "fix-docs", worktree: "/home/u/proj.agentctl/fix-docs" }] }];

test("note targets", () => {
  const review = (from: string) => ({
    scheme: "agentctl-review",
    authority: "",
    path: "/a/b.go",
    query: new URLSearchParams({ sandbox: "demo", task: "fix-docs", path: "a/b.go", from }).toString(),
  });
  assert.deepEqual(noteTarget(review("tip"), "agentctl-review", "agentctl-sandbox", listings), { sandbox: "demo", task: "fix-docs", path: "a/b.go", side: "tip" });
  assert.equal(noteTarget(review("worktree"), "agentctl-review", "agentctl-sandbox", listings)?.side, "worktree");
  assert.equal(noteTarget(review("base"), "agentctl-review", "agentctl-sandbox", listings), undefined);

  const sb = (authority: string, path: string) => ({ scheme: "agentctl-sandbox", authority, path, query: "" });
  assert.deepEqual(noteTarget(sb("demo", "/home/u/proj.agentctl/fix-docs/docs/x.md"), "agentctl-review", "agentctl-sandbox", listings), {
    sandbox: "demo",
    task: "fix-docs",
    path: "docs/x.md",
    side: "worktree",
  });
  assert.equal(noteTarget(sb("demo", "/home/u/proj.agentctl/fix-docs-2/x"), "agentctl-review", "agentctl-sandbox", listings), undefined);
  assert.equal(noteTarget(sb("demo", "/home/u/.bashrc"), "agentctl-review", "agentctl-sandbox", listings), undefined);
  assert.equal(noteTarget(sb("other", "/home/u/proj.agentctl/fix-docs/x"), "agentctl-review", "agentctl-sandbox", listings), undefined);
  assert.equal(noteTarget({ scheme: "file", authority: "", path: "/x", query: "" }, "agentctl-review", "agentctl-sandbox", listings), undefined);
});

test("notes file and prompt", () => {
  assert.equal(notesFile("fix-docs"), "~/.agentctl/review-notes-fix-docs.md");
  assert.equal(notesFile("a/../b c"), "~/.agentctl/review-notes-a_.._b_c.md");
  assert.ok(!notesPrompt("t", 2).includes("\n"));
  assert.match(notesPrompt("t", 1), /a review note/);
});

test("notes markdown", () => {
  const md = notesMarkdown("fix-docs", [
    { path: "z.go", startLine: 3, endLine: 3, side: "worktree", text: "rename this" },
    { path: "a.go", startLine: 10, endLine: 12, side: "tip", quote: "x := `y`\u202e", text: "  handle the error  " },
  ]);
  assert.match(md, /^# Review notes on task fix-docs\n/);
  assert.ok(md.indexOf("## a.go:10-12 (committed)") < md.indexOf("## z.go:3 (working tree)"));
  assert.ok(md.includes("```\nx := 'y'?\n```\n\nhandle the error\n"));
});
