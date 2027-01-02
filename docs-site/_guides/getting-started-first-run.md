---
title: "First run"
nav_order: 2.2
parent: Getting started
permalink: /getting-started/first-run/
---
# First run

Part of [getting started](/getting-started/). You have `lever` on your `PATH` and have
[built the agent image](/getting-started/install/#1a-build-the-agent-image).

## 2. Set up the instance

Copy the example out of the checkout, so that your instance is a directory of its own:

```sh
cp -r examples/hello-worker ~/hello-worker
cd ~/hello-worker
```

This is the **instance root**. Run every `lever` command from here: `lever` reads `./lever.yaml` and does
not look in parent directories. Only `workspace/` is mounted into the jail:

```
hello-worker/             # instance root; NOT mounted
├── lever.yaml           # the config
├── manager.md           # the manager's boot prompt
└── workspace/           # tree: what the agents see and edit
    └── workers/
        └── worker/      # all that the worker sees
```

The config and prompt lie outside the mount, so a compromised agent cannot rewrite them.

```yaml
# lever.yaml
name: hello-worker
backend: orbstack
tree: workspace
broker:
  oauth_token_file: ~/.config/lever/oauth-token
manager:
  image: lever.local/lever-claude
  prompt_file: manager.md
  allow_ports: []
workers:
  - name: worker
    dir: workers/worker      # relative to tree
```

**With Lima** (on Linux, or on a Mac without OrbStack), change `backend: orbstack` to `backend: lima`.

**Add your Claude token.** Run `claude setup-token`, then write the token it prints, alone, to the file the
config names:

```sh
mkdir -p ~/.config/lever
(umask 077; cat > ~/.config/lever/oauth-token)    # paste the token, press Enter, then Ctrl-D
```

The file must have mode `0600`; `lever` refuses the config without it. The broker reads it on the
host, and no container ever holds it.

## 3. Preview the plan

```sh
lever apply --dry-run
```

This changes nothing. It checks the config and prints the backend and the steps:

```
  broker-up
  load-image       lever.local/lever-claude:arm64
  mint-manager-bootstrap /…/hello-worker/workspace
  start-manager    hello-worker
```

So `lever start` will start the broker on the host, copy the agent image into the jail, stage the manager's
one-time enrolment ticket, and start the manager. The manager starts the workers itself, when it
needs them.

## 4. Scaffold the operator skills (`lever init`)

```sh
lever init
```

This writes skills that teach your agents how to use tools, send messages and dispatch workers:
`.claude/skills/lever-operator/` at the tree root, `.claude/skills/lever-agent/` in each worker's
directory, and a marked block in the tree's `CLAUDE.md`. Run it again after you upgrade lever or add
a worker; it leaves files you edited alone ([the flags](/reference/cli/#setup-and-diagnosis)).

## 5. Bring it up

```sh
lever start
```

This creates the jail, runs the plan and attaches your terminal to the manager. **The first boot takes
about 10-15 minutes**: it downloads the guest's packages and loads the image. Later starts take a minute or two, or
seconds when the manager already runs ([typical times](/getting-started/requirements/#typical-bring-up-times)).

Detach with `Ctrl-b d`. The manager keeps running; `lever attach` or `lever start` takes you back to the same
conversation. `lever start --no-attach` and `lever apply` bring everything up without attaching.

**If it fails**, run `lever start` again: it goes on from where things are. If it fails again, run
`lever doctor`, which prints a fix for each failing check, and see the
[troubleshooting table](/operations/#troubleshooting-quick-table).

## 6. Watch the worker

The example's boot prompt (`manager.md`) tells the manager to give its worker a small task at once: create
a file `HELLO` with the date. In the manager's session you see it run something like

```sh
lever-manager agent start worker --task "Create a file HELLO containing the current date"
```

`lever-manager` is the manager's own command, in its container. It asks the broker, which checks that the
config declares `worker` and starts it in its own container. When the worker is done, the manager
says so, and the file is on your host:

```sh
cat workspace/workers/worker/HELLO
```

Now ask the manager, in plain words, for something else: "have worker write a haiku to haiku.md". It sends
the running worker a message.

From another terminal on the host, in the instance root:

```sh
lever worker list                                 # each worker's phase and activity
lever attach worker                               # the worker's own session (Ctrl-b d to leave)
lever msg send "also write a limerick" --to worker      # a note, without attaching
lever msg send "how is it going?" --to hello-worker     # the same to the manager
```

A worker's task is fixed when it is created, so a second `agent start` for the same worker is refused (HTTP
409). Send it a message instead, or discard its conversation with `lever worker purge worker --force` and
let the manager start it with a new task; its files stay. For a worker whose slot the manager reuses by
itself, see [recyclable workers](/operations/#worker-slots-the-manager-recycles). The manager's other commands
are in the [CLI reference](/reference/cli/).

## 7. Detach, stop, or destroy

| | detach (`Ctrl-b d`) | `lever stop` | `lever destroy` |
|---|---|---|---|
| What happens | you leave the terminal | the agents are suspended and the jail powers off | the jail is deleted |
| Your files | kept | kept | kept |
| Conversations, and the image in the jail | kept | kept | deleted |
| Broker on the host | runs on | stopped | stopped |
| `lever start` then | re-attaches | powers on and resumes the **same conversation** | builds a new jail and a new manager |

After `lever stop` and `lever start`, workers stay suspended until the manager resumes them
(`lever-manager agent resume worker`) or you do (`lever worker resume worker`).

To keep the manager's conversation across a `destroy`, run `lever conversation backup` before it and
`lever conversation restore` after the next start. To skip the VM boot next time, use `lever stop --keep-vm`
([stopping without powering off](/operations/#stopping-without-powering-off)).

After you edit `lever.yaml`, run `lever reload` for workers and grants, or `lever stop && lever start` for
new tools and the manager's own settings ([changing config](/operations/#changing-config-on-a-running-instance)).

Next: [give your agents tools](/getting-started/mcp-tools/).
