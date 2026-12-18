# Network access

A sandbox reaches only what you allow. Everything else is blocked,
including your local network.

- **Presets**: `apt`, `pypi`, `npm`, `github` and others, for package
  installs.
- **Hosts**: `host`, `host:443`, `https://url`.
- **A server on your network, by name**: `llm.corp.example:443` may reach
  the LAN address that name resolves to, on that port only.

**Edit Network Access…** on a sandbox changes this while it runs. Every
change is shown before it is applied.
