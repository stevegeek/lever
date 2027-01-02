# hello-worker

The smallest instance: a manager and one worker. The manager's boot prompt tells it to dispatch a small task
to `worker`, wait for its completion and report. It is the worked example of
[getting started](../../docs-site/_guides/getting-started.md).

```
hello-worker/
├── lever.yaml          # the config (not mounted)
├── manager.md          # the manager's boot prompt (not mounted)
└── workspace/          # the mounted tree
    └── workers/worker/ # the worker's workspace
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

The result is in `workspace/workers/worker/HELLO`.
