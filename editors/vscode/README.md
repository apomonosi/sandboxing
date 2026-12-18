# agentctl for VS Code

Run coding agents in [agentctl](https://github.com/apomonosi/sandboxing)
VM sandboxes and review what they commit, from VS Code.

See [docs/user/vscode.md](../../docs/user/vscode.md) for what it does, how
to install it, and how it keeps the sandbox's access where agentctl puts it.

## Development

```bash
npm ci
npm test
```

`npm test` compiles and runs the unit tests with Node's test runner. To
check the parsers against JSON from the CLI in this checkout:

```bash
AGENTCTL_JSON_CONTRACT_DIR=/tmp/contract go test ../../internal/cli -run TestJSONContract -count=1
```

```bash
AGENTCTL_JSON_CONTRACT_DIR=/tmp/contract npm test
```

Press F5 in VS Code with this folder open to run it in an Extension
Development Host. The logic is kept in modules that don't import
`vscode` (`agentctl.ts`, `types.ts`, `present.ts`, `alerts.ts`, `notes.ts`,
`guestfs.ts`, `folders.ts`), so the unit tests run under plain Node; the
rest is VS Code wiring: `extension.ts` (activation and commands),
`wizard.ts` (create), `network.ts`, `terminals.ts`, `trees.ts`,
`sandboxfiles.ts`, `reviewnotes.ts`, `settings.ts` and `ui.ts`.
