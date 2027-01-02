# assistant-demo — a tiny AI assistant on lever

A lever instance that runs a morning standup (weather + pending todos). It shows
the two brokered tool kinds and how the broker gates each:

| tool | kind | who runs it | how it's gated |
|---|---|---|---|
| `todo` | **first-party** | the **broker** spawns it (`lever-tool-todo`) | capability-aware: the tool itself verifies the `todo/list` token (via captool) |
| `weather` | **external** | **you** run it (`weather-stub`) | the broker fronts + proxies it, strips the token before forwarding; coarse-gated |

…plus **worker dispatch** (the manager delegates the todo lookup to a `todo`
worker) and **per-agent grants** (the manager may only obtain `weather`, the worker
may only obtain `todo` — neither can reach the other's tool).

Everything is deterministic and offline: `weather-stub` returns canned data (no
API key), and the todos are a CSV. Swap either for the real thing later.

## Layout

```
assistant-demo/
├── lever.yaml                     # manager + todo worker + the two brokered tools
├── manager.md                     # the standup boot prompt (host-side, not mounted)
├── tools/
│   ├── lever-tool-todo/           # FIRST-PARTY capability tool (reads the CSV)
│   └── weather-stub/              # EXTERNAL MCP stand-in (canned weather)
└── workspace/                     # the bind-mounted tree
    ├── CLAUDE.md
    ├── data/todos.csv             # your todos
    └── workers/todo/               # the todo worker's workspace
```

## Run it

In this checkout, with `lever` on your PATH and the agent image built
([install](../../docs-site/_guides/getting-started-install.md)). With Lima, set `backend: lima` in `lever.yaml`.

1. **Build the two demo tools.** The broker looks for `lever-tool-todo` in
   `/usr/local/bin:/usr/bin:/bin` only, not on your shell's PATH, and the config does
   not load without it. If you cannot write to `/usr/local/bin`, build it elsewhere and
   set its absolute path in `command:` in `lever.yaml`.

   ```sh
   cd examples/assistant-demo
   go build -o /usr/local/bin/lever-tool-todo ./tools/lever-tool-todo
   go build -o ~/.local/bin/weather-stub ./tools/weather-stub
   ```

2. **Provide a Claude OAuth token** at `~/.config/lever/oauth-token` (0600), as in the
   [first run](../../docs-site/_guides/getting-started-first-run.md).

3. **Scaffold the operator skills** so the agents know the capability flow:

   ```sh
   lever init
   ```

4. **Start the external weather server** (leave it running in its own terminal):

   ```sh
   weather-stub          # serves MCP on 127.0.0.1:3211/mcp
   ```

5. **Bring the instance up and greet it:**

   ```sh
   lever start              # the first boot takes about 10-15 minutes
   ```

   In the manager session, type **`morning`**. The manager will mint a `weather`
   capability and fetch the forecast, dispatch the `todo` worker to read your
   pending todos, and give you a short standup. You can also send it from the
   host without attaching:

   ```sh
   lever msg send "morning" --to assistant-demo
   ```

## What to look at

- **`lever doctor`** — the `tool backends` check dials `weather-stub`'s port (TCP
  only, no MCP round-trip) and confirms `lever-tool-todo` resolves on the
  supervisor PATH; the `operator skills` check confirms `lever init` ran.
- **`.lever-state/broker.log`** — every capability decision. You'll see the
  manager's `weather` mint + call, and the todo worker's `todo/list` mint + call,
  each `allow`ed against its grant, and a `deny` if you ask an agent for the tool
  it wasn't granted.
- **Swap in real tools** — replace `weather-stub` with a real weather MCP (point
  `broker.tools[weather].backend` at it, keep `external: true`), and grow
  `todos.csv` or replace `lever-tool-todo` with your own first-party tool.

## Record a demo cast

Once the demo runs, capture it as an [asciinema](https://asciinema.org) cast with
the bundled harness (needs `asciinema` on PATH and `weather-stub` already
running):

```sh
./record-demo.sh          # writes demo.cast in this directory
asciinema play demo.cast  # preview
```

It records the deterministic setup (`lever version`, `apply --dry-run`,
`lever init`) automatically, then drops you into a live `lever start` so the morning
standup is a real recorded conversation. Detach with `Ctrl-b d` to end the cast.
Upload with `asciinema upload demo.cast`, or render a GIF with
[`agg`](https://github.com/asciinema/agg): `agg demo.cast demo.gif`.
