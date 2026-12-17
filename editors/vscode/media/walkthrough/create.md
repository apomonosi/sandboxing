# Open your folder in a sandbox

**Open This Folder in a Sandbox** asks, in order:

1. **Name** of the sandbox.
2. **Mode**:
   - **Review** (recommended): your folder is mounted *read-only*. The agent
     works in its own clone and commits there; you bring commits out.
   - **Live**: the sandbox writes to your folder directly.
   - **Isolated**: no folder at all.
3. **Agent** to install (Claude Code, Codex, …).
4. **Image**: a list of common images, spelled the way your backend
   takes them (Lima templates or Incus images), with your last choice
   on top.
5. **Profile**: *Default* for most work; your organisation may ship its own.
6. **Folders** besides the project: scratch space and test cases. See
   *Scratch and test-case folders*.
7. **Network access**: everything not listed is blocked.

Before anything is created, you see the whole plan: every host the sandbox
may reach, every folder it sees, and whether it can write there.
