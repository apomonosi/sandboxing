# Give the agent a task

A **task** is a branch `agent/<task>` with its own worktree in the
sandbox. A task called `default` is created when the sandbox first starts.

- **New Task…** (in the Sandbox Changes view, on a sandbox, or from the
  Command Palette) creates a branch from your current branch and opens the
  agent's terminal in it.
- **Open Agent Terminal** on a task brings its terminal back.

Several tasks can run at once in one sandbox; they don't share files.

Every action is in three places, as elsewhere in VS Code: the icons on
an item, its right-click menu, and the Command Palette (`agentctl: …`),
which acts on what's selected or asks which.
