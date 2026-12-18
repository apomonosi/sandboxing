# Review, fetch and merge

There are two repositories: **yours**, and the **sandbox's clone**. The
agent only touches the clone. Commits travel one way, when you ask.

```text
 your repository                         the sandbox's clone
 main ── A ── B ─────────── start ────▶  agent/task ── B ── C ── D

 refs/agentctl/<sandbox>/<task> ◀─ fetch ─  (C, D)

 main ── A ── B ── C ── D   ◀─ merge (in your repository)
```

Each task shows where it is, with a **Next:** row that does the next step:

| Icon | State | Next |
|---|---|---|
| branch | no commits yet | give the agent work |
| ☁ blue | commits in the sandbox only | **Fetch**: copies them into your repository, files untouched |
| ⇄ green | fetched | **Merge**: fast-forwards your branch |
| ⇄ orange | fetched, *your branch moved on* | **Merge** with a merge commit |
| ✓ green | merged | start a new task, or keep going |

**Review All Changes** opens every changed file side by side. Files show
the badges you know from Source Control (M, A, D, U); a shield marks a
*protected path* (git hooks, CI, editor settings), which needs a second
look before it reaches your machine.

The status bar shows what's waiting: `2 to fetch  1 to merge`.
