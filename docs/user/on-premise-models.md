# On-Premise Models

Some code must not leave your organisation: it may only be read by models
you run yourself, behind an endpoint such as LiteLLM or vLLM. agentctl
supports that with three things a profile can say:

- **Which agents may be installed** (`agents.allowed`): the harnesses that
  talk to your endpoint, such as pi and opencode. `create --agent=claude`
  is refused, and so is choosing Claude in the VS Code wizard.
- **Which hosts may never be reached** (`network.denyPresets: [cloud-ai]`
  and `network.deny`): the cloud model APIs. An `--allow` entry or a later
  `agentctl network allow` for one is refused; an agent's or a preset's
  rule for one is left out, and the plan says so.
- **Which model endpoint the harnesses use** (`modelProviders`):
  agentctl asks the endpoint for its models, from inside the sandbox with
  your key, and writes each harness's own configuration for them.

The network rule is the guarantee: a sandbox is default-deny, and a denied
host can't be added to it by anyone using agentctl. The agent rule is
about not making the mistake in the first place.

## A profile

```yaml
apiVersion: agentctl.dev/v1
kind: Profile
metadata:
  name: onprem-llm
  description: On-premise models only.
spec:
  agents:
    allowed: [pi, opencode]
  network:
    denyLAN: true
    denyPresets: [cloud-ai]
    allow:
      - domain: llm.corp.example
        ports: [443]
        lan: true            # if the endpoint is on your LAN
  modelProviders:
    - id: corp               # the provider's name in each harness
      name: Corp LLM
      baseUrl: https://llm.corp.example/v1
      apiKeySecret: LLM_API_KEY
      discover: litellm      # litellm | openai | none
      exclude: ["*embed*"]
      harness:
        opencode:
          config:
            share: disabled
            enabled_providers: [corp]
```

`agentctl create test --image=<image> --profile=onprem-llm --agent=pi --plan`
shows what it gives: the allowed agents, the denied hosts, what was left
out (pi's default provider, `api.anthropic.com`), and the model endpoint.

## How the models get there

1. The profile declares the provider's key as a secret. You give it once
   per sandbox, with `agentctl secret set <sandbox> LLM_API_KEY` or in the
   VS Code wizard's password box. It's written into the sandbox only.
2. Once the key is set (and at the first start, and whenever you run
   `agentctl models sync <sandbox>` or *Refresh Models* in VS Code),
   agentctl asks the endpoint for its models from inside the sandbox:
   `discover: litellm` reads LiteLLM's `/model/info` (ids, context sizes,
   reasoning support), `discover: openai` reads `/models` (ids only).
   `include`/`exclude` filter the ids; `models:` adds models or overrides
   what was discovered.
3. agentctl writes each harness's configuration, keeping anything else in
   the file:

    | Harness  | File                               | Key read with |
    |----------|------------------------------------|---------------|
    | pi       | `~/.pi/agent/models.json`           | `"apiKey": "!cat ~/.agentctl/secrets/<KEY>"` |
    | opencode | `~/.config/opencode/opencode.json` | `"apiKey": "{file:~/.agentctl/secrets/<KEY>}"` |
    | any      | `~/.agentctl/models.json`          | `apiKeyFile` |

    Only harnesses the profile allows are written. A file agentctl can't
    read back as plain JSON (opencode allows comments) is left alone, and
    the sync says so. `~/.agentctl/models.json` is agentctl's own,
    harness-neutral list (base URL, key file, models with their sizes) for
    any other tool or script.

When the endpoint's models change, run `agentctl models sync` again; no
profile has to change.

## Settings agentctl doesn't derive

Each harness has settings of its own that the endpoint can't describe,
such as how a model's thinking is switched on. They go in the profile
under `harness.<name>`:

- `config`: merged into the file's top level (opencode's `share`,
  `enabled_providers`, `autoupdate`).
- `provider`: merged into the provider's entry (pi's `compat`).
- `model`: merged into every model's entry (pi's `thinkingLevelMap`).

`models[].harness.<name>` sets them for one model. An admin can also keep
them with the model in LiteLLM's own configuration, where agentctl picks
them up:

```yaml
# LiteLLM config.yaml
model_list:
  - model_name: dsv41-flash-128k
    model_info:
      agentctl:
        name: DeepSeek-V4.1-Flash 128K
        pi:
          thinkingLevelMap: {off: null, low: low, high: xhigh}
```

## What it does not cover

- **The endpoint decides what's behind it.** LiteLLM can route a model
  name to a cloud provider. If code must stay on site, the endpoint must
  only serve on-site models to these keys; `include` only filters what
  agentctl writes.
- **Addresses, not names.** Denied hosts are matched by name. An `--allow`
  entry given as the IP address of a cloud API isn't recognised as one.
- **Your own machine.** The restriction is on the sandbox. An AI extension
  in your editor reads your files on the host, outside agentctl.
- **Agents installed by hand.** `agents.allowed` governs `--agent`; an
  agent installed inside the sandbox some other way still can't reach a
  denied host.
- **Harness installers.** opencode installs from `opencode.ai`, which also
  serves its hosted models; `enabled_providers` in opencode's
  configuration keeps it to yours.
