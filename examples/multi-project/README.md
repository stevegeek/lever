# multi-project

Three workers under one manager. The manager's boot prompt tells it to dispatch work to `svc-a`, `svc-b` and
`svc-c` in parallel, wait for all three and sum up the results. Each worker sees only its own directory.

```
multi-project/
├── lever.yaml          # the config (not mounted)
├── manager.md          # the manager's boot prompt (not mounted)
└── workspace/          # the mounted tree
    └── workers/
        ├── svc-a/
        ├── svc-b/
        └── svc-c/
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

Tell the manager what each worker should do.
