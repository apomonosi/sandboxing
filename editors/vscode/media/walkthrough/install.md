# Install agentctl

The extension runs the `agentctl` command for everything it does. Install it
first, then pick the backend that runs the sandbox VMs:

| Your machine | Backend | Images look like |
|---|---|---|
| macOS | Lima | `template://ubuntu-lts` |
| Linux | Incus | `images:ubuntu/24.04` |

```sh
agentctl config set provider=lima    # or incus
agentctl version
```

If `agentctl` isn't on your `PATH`, set **agentctl.path** in your user
settings. The extension reads its settings from user settings only, never
from a workspace's, so a repository can't point it at another program.
