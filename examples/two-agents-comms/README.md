# two-agents-comms

Two workers that exchange a value through the manager. The manager's boot prompt tells it to have `producer`
emit a value, pass it to `consumer`, and report when `consumer` has it. The workers share no room, so
neither can message the other directly; a [`rooms:`](../../docs-site/_reference/config.md#rooms) entry would
let them.

```
two-agents-comms/
├── lever.yaml          # the config (not mounted)
├── manager.md          # the manager's boot prompt (not mounted)
└── workspace/          # the mounted tree
    └── workers/
        ├── producer/
        └── consumer/
```

## How to run

Set it up as in [getting started](../../docs-site/_guides/getting-started-first-run.md): the agent image, and
a Claude token in `~/.config/lever/oauth-token` (mode `0600`). With Lima, set `backend: lima` in
`lever.yaml`. Then, in this directory:

```sh
lever init              # scaffold the agents' skills
lever apply --dry-run   # preview the plan
lever start             # bring it up and attach to the manager
```
