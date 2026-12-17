import { strict as assert } from "node:assert";
import * as fs from "node:fs";
import * as os from "node:os";
import * as path from "node:path";
import { test } from "node:test";
import { folderProblem, gitRepoOf, isRunnable } from "../folders";

test("folderProblem", () => {
  const root = fs.mkdtempSync(path.join(os.tmpdir(), "folders-"));
  const project = path.join(root, "proj");
  const repoData = path.join(project, "data");
  const scratch = path.join(root, "scratch");
  const otherRepo = path.join(root, "other");
  for (const d of [repoData, scratch, path.join(otherRepo, ".git"), path.join(otherRepo, "out")]) {
    fs.mkdirSync(d, { recursive: true });
  }
  fs.mkdirSync(path.join(project, ".git"));

  assert.equal(folderProblem(scratch, project, true), undefined);
  assert.match(folderProblem(project, project, false) ?? "", /overlaps the project/);
  assert.match(folderProblem(repoData, project, false) ?? "", /overlaps the project/);
  assert.match(folderProblem(root, project, false) ?? "", /overlaps the project/);
  assert.match(folderProblem(path.join(otherRepo, "out"), project, true) ?? "", /in the git repository/);
  assert.equal(folderProblem(path.join(otherRepo, "out"), project, false), undefined);
  assert.match(folderProblem("rel/dir", project, false) ?? "", /absolute/);
  assert.equal(gitRepoOf(path.join(otherRepo, "out")), otherRepo);
});

test("isRunnable", () => {
  assert.ok(isRunnable("/s/state.PVSM"));
  assert.ok(isRunnable("/s/post.py"));
  assert.ok(!isRunnable("/s/flow.vtu"));
  assert.ok(!isRunnable("/s/case.cgns"));
});
