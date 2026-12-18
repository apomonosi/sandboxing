import { strict as assert } from "node:assert";
import { test } from "node:test";
import { filesRoots, guestErrorKind, joinGuest, smartCase, sortEntries } from "../guestfs";
import { ChangesListing, GuestEntry, Instance, parseGuestListing, parseGuestSearch, parseGuestStat } from "../types";

test("joinGuest", () => {
  assert.equal(joinGuest("/", "etc"), "/etc");
  assert.equal(joinGuest("/home/u", "a b"), "/home/u/a b");
  assert.equal(joinGuest("/home/u/", "x"), "/home/u/x");
});

test("sortEntries: folders first, then by name ignoring case", () => {
  const e = (name: string, type: GuestEntry["type"]): GuestEntry => ({ name, type, size: 0, mtime: 0 });
  const got = sortEntries([e("b.txt", "file"), e("Zeta", "dir"), e("A.txt", "file"), e("alpha", "link-dir"), e(".hidden", "file")]);
  assert.deepEqual(
    got.map((x) => x.name),
    ["alpha", "Zeta", ".hidden", "A.txt", "b.txt"],
  );
});

test("guestErrorKind", () => {
  assert.equal(guestErrorKind("in the sandbox: /x doesn't exist"), "notFound");
  assert.equal(guestErrorKind("in the sandbox: /x isn't a folder you can open"), "notDir");
  assert.equal(guestErrorKind("in the sandbox: /x isn't a file"), "isDir");
  assert.equal(guestErrorKind("in the sandbox: /x already exists"), "exists");
  assert.equal(guestErrorKind(`demo isn't running; start it first`), "notRunning");
  assert.equal(guestErrorKind("something else"), undefined);
});

test("smartCase", () => {
  assert.equal(smartCase("needle"), true);
  assert.equal(smartCase("Needle"), false);
});

test("filesRoots: task worktrees, host folders but the review mount, and home; running sandboxes only", () => {
  const inst = (name: string, status: string, mounts: Instance["mounts"]): Instance => ({
    name,
    provider: "incus",
    status,
    image: "i",
    profiles: [],
    ips: [],
    mounts,
    mode: "review",
    secrets: [],
    modelProviders: [],
  });
  const listing = { sandbox: "a", tasks: [{ name: "default", worktree: "/home/u/p.agentctl/default" }] } as unknown as ChangesListing;
  const roots = filesRoots(
    [
      inst("a", "running", [
        { host_path: "/home/u/p", guest_path: "/mnt/agentctl/review", writable: false },
        { host_path: "/home/u/ws", guest_path: "/workspace", writable: true },
        { host_path: "/opt/apps", guest_path: "/opt/apps", writable: false },
      ]),
      inst("b", "stopped", []),
    ],
    [listing],
    "/mnt/agentctl/review",
  );
  assert.deepEqual([...roots.keys()], ["a"]);
  assert.deepEqual(
    roots.get("a")!.map((r) => [r.label, r.path]),
    [
      ["Task: default", "/home/u/p.agentctl/default"],
      ["/workspace", "/workspace"],
      ["/opt/apps", "/opt/apps"],
      ["Home", "~"],
    ],
  );
});

test("files parsers refuse what the sandbox shouldn't be able to say", () => {
  const ls = (entries: unknown[], path = "/w") => ({ schemaVersion: 1, sandbox: "a", path, entries });
  const entry = (name: string, type = "file") => ({ name, type, size: 0, mtime: 0 });
  assert.equal(parseGuestListing(ls([entry("ok")])).entries.length, 1);
  for (const bad of ["", ".", "..", "a/b", "a\0b"]) {
    assert.throws(() => parseGuestListing(ls([entry(bad)])), /file name/, JSON.stringify(bad));
  }
  assert.throws(() => parseGuestListing(ls([entry("x", "socket")])));
  assert.throws(() => parseGuestListing(ls([], "relative")), /absolute/);
  assert.throws(() => parseGuestListing({ ...ls([]), schemaVersion: 2 }));

  assert.equal(parseGuestStat({ schemaVersion: 1, sandbox: "a", path: "/x", exists: false, size: 0, mtime: 0 }).type, undefined);

  const grep = (path: string, line = 1) => ({ schemaVersion: 1, sandbox: "a", path: "/w", pattern: "p", truncated: false, matches: [{ path, line, text: "t" }] });
  assert.equal(parseGuestSearch(grep("src/a.go")).matches[0].path, "src/a.go");
  for (const bad of ["/etc/passwd", "../x", "a/../../b", ""]) {
    assert.throws(() => parseGuestSearch(grep(bad)), /inside the folder/, bad);
  }
  assert.throws(() => parseGuestSearch(grep("a", 0)), /line number/);
});
