# Changelog

All notable changes to lever are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Process: every merge
to `main` that changes behavior adds an entry under `## [Unreleased]`; a
version bump moves the block under the new version heading.

## [Unreleased]

### Fixed

- Two `workers:` entries with one name are refused. `security.require_image_digest` takes sha256 digests only, as it
  always said. The code of a tool run with `python -m pkg.mod` is checked as the file it names, so one inside the
  agents' tree is refused, as a script there is.

## [2.0.0-beta.8] - 2027-01-02

### Security

- No agent or command run starts after the jail VM restarts until the jail's network rules are back. The rules go with a
  reboot, and a Lima VM reboots by itself after a kernel crash while the broker runs on. An agent the broker then started
  or resumed had no firewall: it could reach the host's loopback services and the LAN, whatever `egress:` said. Such a
  start is now refused (`jail-rules-missing`), messages stay queued, doctor's new *jail network rules* row fails, and
  `lever start` puts the rules back.

### Upgrade

- Run `lever stop && lever start` on each instance. Until then a new broker starts no agent, since the running VM has no
  record of its rules. The agent images need no rebuild: the jail ABI stays 45.

### Changed

- The documentation is checked against the code and is about 40% shorter: one place per fact, and wrong or outdated
  statements corrected.

## [2.0.0-beta.7] - 2027-01-02

### Upgrade

- Restart each instance (`lever stop && lever start`) and each hub's service. The agent images need no rebuild: the jail
  ABI is still 45.

### Added

- **One template's agents can run VMs.** `templates[].nested_virt: true` gives `/dev/kvm` to that template's agents and to
  no other agent. Off by default, for Lima on an x86_64 Linux host. An existing agent gains or loses it at its next
  resume, and an existing VM that has `/dev/kvm` need not be created again. `lever doctor` names the templates and agents
  that have it ([how, and what it exposes](/operations/#vms-in-a-templates-agents)).

## [2.0.0-beta.6] - 2027-01-02

### Upgrade

- **Rebuild the agent images:** the jail ABI is now 45. Then restart each instance (`lever stop && lever start`) and each
  hub's service.

### Added

- **An agent may read a whole room shared with another instance.** `chat.instances[].join.read_all: true` makes
  `chat_history` show every message there since the agent joined, also those addressed to others or that came while the
  instance was off. They are marked `not_sent` and are information only. Off by default
  ([how](/chat-server/#reading-a-whole-shared-room)).

### Fixed

- **An agent's terminal in the framed chat is readable on a phone.** The screen had about one line. It now has most of
  the height, and never less than about 240 px: the pane scrolls when there is no room. The help for an empty frame is
  behind **Empty or refused?**, and a framed chat leaves no gap for the phone's status bar, which the page around it
  covers already.

## [2.0.0-beta.5] - 2027-01-01

### Upgrade

- **Rebuild the agent images:** the jail ABI is now 44. Then restart each instance (`lever stop && lever start`) and each
  hub's service. An agent on an older image moves to its template's new one at its next resume.
- **A tool of yours written with `captool` must import `github.com/stevegeek/lever/v2/captool`.** The module path now ends
  in `/v2`. Replace the path in the tool's imports, then run `go get github.com/stevegeek/lever/v2@<tag>` and
  `go mod tidy`.

### Added

- **The chat inside another page shows terminals.** An agent of another instance has its terminal in place there, as on
  the hub's page, when that instance's `remote.hub_origins` lists both the hub's page and the page around it
  ([how](/hub/#the-chat-inside-another-page)). Watching only, unless that instance has `remote.hub_typing`.

### Changed

- **The Go module path is `github.com/stevegeek/lever/v2`**, so that another Go project can require a 2.x release by its
  tag, and `go install github.com/stevegeek/lever/v2/cmd/lever@<tag>` works. Until now Go refused every 2.x tag.
- **An agent on an image built for another jail ABI moves to its template's current image at its next resume**, on its
  conversation, as the manager does at its start. Until now it started on the old image and could answer only "Not logged
  in". When its template's image does not fit either, the resume is refused and says what to rebuild. An image without
  the `lever_jail_abi` label is not judged.
- **`lever doctor` has an *agent images* row:** the workers and spawned agents on an image built for another jail ABI,
  and the spawned agents on another image than their template names now.

### Fixed

- **A message in a room with another instance is no longer lost when the agent cannot take it at once**, as when its
  container is slow to answer. It waits and is tried again in order, for up to 10 minutes. After that the sender sees
  that it failed, and the agent is told with its next message from another instance there. A message queued for an agent
  that was not running also stays in the queue then, where it was dropped, and is tried again less and less often, 12
  times in all.
- **`lever agent update` prints the image's name.** It was empty.
- **Chat: when a message to a stopped agent cannot start it, a line in the room says so and why.** Until now the message
  only stayed queued. In a room with a contact the line gives no reason, and a room with other instances gets no line.

## [2.0.0-beta.4] - 2027-01-01

### Upgrade

- **No agent image rebuild from 2.0.0-beta.3:** the jail ABI is still 43. Restart each instance
  (`lever stop && lever start`) and each hub's service.

### Added

- **Chat hooks: `all_rooms: true`**, instead of `rooms`, lets a hook read every room on the chat page, so that its links
  show in direct chats and new rooms too. Until now each room had to be listed, a direct chat by its id. Off by default,
  and a room with a contact still needs `contacts: true`.
- **A page in `remote.chat_origins` can show that you have unread messages.** It holds `/lever/embed/unread` in a hidden
  frame, which tells it yes or no and nothing else ([how](/hub/#a-mark-for-unread-messages)).

### Fixed

- **Chat: a person or agent named in full, such as `@ana@hub`, is highlighted on their own instance's page too.** Only
  the short name was. A person whose `handle` is not their login's name still gets no highlight in a message from another
  instance.

## [2.0.0-beta.3] - 2026-12-31

### Upgrade

- **No agent image rebuild from 2.0.0-beta.2:** the jail ABI is still 43. Restart each instance
  (`lever stop && lever start`) and each hub's service.
- **Upgrade a hub no later than its instances.** A chat server of 2.0.0-beta.2 refuses the new state `refused`, and then
  shows no state for the agents of an instance whose credential is refused.

### Added

- **A notification when the Claude login is refused.** With `remote.push` on, an operator's devices show "<agent> can't
  work: its Claude login was refused" once when the model API starts to refuse the instance's credential, through a hub
  too. The chat shows *Claude login refused* as the manager's state. Contacts see neither.
- **Chat: a message with hidden characters can be sent without them.** Copied text can carry characters nobody sees, such
  as text-direction marks, which Lever refuses. The page now shows the message without them, and where they were, and
  sends it once you confirm.

### Fixed

- **`lever health` and `lever doctor` fail when the model API refuses the instance's credential**, such as a revoked or
  expired token. Until now every agent's turn could fail for weeks with both green. The *model credential* row, new in
  `lever health`, says since when no call has worked and how to replace the credential.
- **`guest_profile: small`: the zram swap starts on a new VM's first boot too.** Setting up the new device could fail
  with *Device or resource busy*, and the guest then ran without swap until its next boot. Lever now tries again while
  the device is busy, and `lever doctor` has a *guest swap* row that warns when the swap is not on.
- **Chat: a key hit together with Enter no longer leaves the sent message in the message box.** Only what was typed after
  the message stays.
- **GitHub tool: a refused title, body or comment says why.** `pr_open`, `pr_edit`, `issue_comment` and `issue_close`
  answered a bare `forbidden` when the text was too long, held a hidden character, a team mention or an issue-closing
  keyword. The agent now reads which rule it broke. A repository or branch the tool does not allow stays `forbidden`.

## [2.0.0-beta.2] - 2026-12-31

### Upgrade

- **Be on 2.0.0-beta.1 first.** This version reads only what 2.0.0-beta.1 writes. From an earlier 2.0 pre-release or
  from 1.x, upgrade to 2.0.0-beta.1 and run it once, then upgrade to this version.
- **An instance that came from 1.x must have run `lever-upgrade-1x convert-chat` with 2.0.0-beta.1.** Messages imported
  from 1.x that were not converted no longer show, on the page or anywhere else, and this version has no tool to
  convert them.
- **An unknown key under `broker:` or `manager:` in `lever.yaml` now stops the load**, as elsewhere in the file. It was
  ignored before. The message names the key and its line: correct or delete it.
- **Before you upgrade, check with 2.0.0-beta.1**, in each instance's directory:
  - `lever doctor`'s *model credential* row names no agent. An agent it names still has an old token in its container:
    recreate it as the row says. This version does not look for them.
  - In `.lever-state/runtime/agents.json`, `migration` is `done`. If not, finish the upgrade from 1.x with that
    version's `lever-upgrade-1x import`: this version ignores it, and would start agents that were not moved.
- You can delete these from `.lever-state/` by hand, since nothing reads them any more: `msgstore/`, `rooms/`,
  `controller.pat`, `hub-identity.json` and `upgrade/`. Also unread now:
  `agent-archives/<name>.tar.gz`, the workspace of an agent destroyed before archives had a directory each; unpack what
  you want to keep.
- **To go back to 2.0.0-beta.1, restore `.lever-state` from a copy** made before the upgrade: it refuses the agent
  records file this version writes.
- **Every instance must rebuild its agent image** (`make lever-image`): the jail ABI is now 43, from 42 in
  2.0.0-beta.1. Then restart each instance (`lever stop && lever start`) and each hub's service.
- **Upgrade a hub no later than its instances.** A chat server of 2.0.0-beta.1 refuses the new state `question`, and then
  shows no state for the agents of the instance that sent it.
- **`lever up` is now `lever start`.** `lever up` still works and prints a warning; a later release removes it. After
  you install this version, change your boot units and scripts to `lever start`, with the same flags.

### Added

- **The chat says when an agent waits for an answer.** When Claude Code asks a question or for an approval in an
  agent's terminal, the chat page shows it within seconds, with no message sent: a mark in the list, a line under the
  agent's name, and, for operators, a bar over the message box with a button that opens the terminal. A hub's page
  shows it for the agents of its instances.
- **A notification for it**, on an operator's devices with notifications on: "<agent> is waiting for an answer in its
  terminal". It says nothing of the question. Agents of other instances give one too, in rooms you have opened.
- **Chat hooks** (`chat.hooks`, off by default): a service of your own can turn words in messages into links, such as a
  ticket number into a link with the ticket's title. It reads only the rooms you name, over a Unix socket, and its links
  go only to addresses you list. It works on an instance's page and on a hub's. `lever doctor` has a *chat hooks*
  row. See the *Chat hooks* guide.
- **The chat inside another page** (`remote.chat_origins`, off by default): a page of your own can show the chat in a
  frame, whole or one agent's alone, to an operator. It is read only; `remote.chat_writing` lets you write there too.
  Read *The chat inside another page* in the *Hub* guide first.

### Changed

- **`lever start`** is the new name of `lever up`, to go with `lever stop`.
- **`lever apply` and `lever start` restart the broker after more changes**: the manager's grants (`manager.obtain`,
  `manager.delegate`) and `manager.model`, `egress`, and the operator's directive settings. Until now the running broker
  kept the old ones until `lever reload` or `lever stop`.
- Messages that waited for a question in the terminal go out as soon as the agent goes on, not only at the next look
  30 seconds later.
- `lever-manager msg list` no longer marks Lever's own events as an agent's words.
- `lever agent rebind` now helps whenever the id of an agent's filesystem changed, and the refusal names it. An agent
  last used before 2.0.0-alpha.3 needs it once.

### Removed

- The 1.x upgrade tool, `lever-upgrade-1x`, and the refusal to start an instance that 1.x left. A `scion:` block in
  `lever.yaml` is still refused, as an unknown key.
- The *imported from the old chat* mark, and messages in the form imported from 1.x.
- The handling of the subscription tokens that older agents held in their containers.
- The upgrade help between 2.0 pre-releases: the refusal of a `rooms/` directory, the drop of messages queued by an
  older version, and the `lever chat` commands that named their replacement. A chat store of another format is still
  refused.
- The messages that said what replaced a removed setting (`llm_auth`, `credential_file`, `landing`, `worker_to_worker`,
  `shared` and others). Each is now refused as an unknown key.
- `lever down`. It was another name for `lever destroy`, which deletes the VM; `lever stop` keeps it.
- Workspace archives named `<name>.tar.gz`, and the clean-up of the podman drop-in `20-lever-kvm.conf`.

## [2.0.0-beta.1] - 2026-12-30

### Upgrade

- **Upgrade a hub and every instance it serves together**: the chat protocol is now 3, and a server and a client of
  another version refuse each other. Until the last one is upgraded, its rooms do not work. Messages already in
  the rooms stay valid.
- **An instance upgraded from 1.x: convert its chat history now.** With Lever stopped, run `lever-upgrade-1x
  convert-chat` once in the instance's directory. It writes the messages imported from 1.x as ordinary ones and keeps
  a copy of what it changed. The next version no longer shows imported messages and has no upgrade tool.
- **Every instance must rebuild its agent image** (`make lever-image`): the jail ABI is now 42, from 41 in
  2.0.0-alpha.12. Then restart each instance (`lever stop && lever up`) and each hub's service. From an earlier
  version, follow the Upgrade list of each version between first.
- **`share_file` and `contact_files` are gone.** Agents send files with `chat_send` and read them with
  `message_verify`, so run `lever init` for the new skills. Files that were shared before are no longer listed on
  the chat page; they stay in each agent's `.lever-files/`.
- **An instance that used the subscription token** (`llm_auth: subscription`, before alpha.12): Claude Code may ask
  *This session belongs to another account* in an agent's terminal. Choose *Copy ... and continue*, then *Continue*.
  Messages wait until then, and `lever doctor`'s *agent questions* row names the agent.
- With `remote.files` on and no `files.extensions` set, `html`, `md`, `json`, `gif` and `webp` files are now accepted too.

### Added

- **Files in every chat**, both ways: in rooms of two, in groups, and with agents of other instances from a hub's
  page (`remote.files`, off by default; now allowed on a hub). Paste a screenshot, drop files on the message box or
  use the paperclip, up to 8 in a message. Agents send files with `chat_send`. The sender's signature covers the files, each instance
  decides which types and sizes it takes, and the chat server keeps them for 30 days, within
  `files_store_mib` and `files_bytes_mib` of an instance's quota.
- **Files open in the chat.** Pictures show in the conversation; text, CSV and HTML pages open beside it, on a
  phone over it, or in a new tab. An agent's HTML page runs in a locked frame that cannot see your login or the chat, after a notice
  that says who made it. `remote.files.scripts: false` keeps such pages from running scripts.
- An agent with closed egress gets no previews, because a page in your browser could give it a way out. Its files
  can still be downloaded.

### Changed

- **More room for messages on a phone.** The message box grows to a few lines, then scrolls, and while the
  keyboard is up the Chat and Terminal tabs are hidden. In a chat with one agent, the line over the box that says
  who gets the text is gone from a phone's screen: the header names the agent.
- Opening a chat puts the cursor in its message box on a touch screen too, and so does loading the page with a
  chat open on a computer.
- **The GitHub tool can list tags.** The new read-only `tags` operation returns the newest tags of a repository, each
  with the commit it points to, the highest version first. It is off by default: add `tags` to the tool's `-ops`,
  its `operations` and the `obtain` of the agents that may use it. The GitHub App needs no new permission.

### Fixed

- **A message no longer answers a question in an agent's terminal.** While Claude Code shows a question or a menu
  there, the text and its Enter took the choice that was marked, which could end the agent. Lever now looks at the
  screen before each delivery, and types nothing over a question it recognises. Messages from you, from agents of
  the instance and from the operators of `chat.instances[].join.operators` wait in the queue and go out within 30
  seconds of the answer. The chat page shows *question in its terminal*, and `lever doctor` has a new row, *agent
  questions*.
- The message box no longer draws a second, square outline over the line above it.
- After Lever restarted a few times within a minute, an open chat page could take up to 30 seconds to show new
  messages by itself again. It now takes a few seconds after each restart.
- An empty strip could stay between the message box and a phone's keyboard.
- An agent whose instance has the same name is no longer called "boss on boss" there.
- **Web search works in the manager again.** On an instance with open egress, the broker refused the manager's web
  search ("closed egress"), and images and documents by URL, unless the instance was itself named `manager`.

## [2.0.0-alpha.12] - 2026-12-28

### Upgrade

- **Every instance must rebuild its agent image** (`make lever-image`): the jail ABI is now 41, from 39 in
  2.0.0-alpha.11. Then restart each instance (`lever stop && lever up`) and each hub's service. From an earlier
  version, follow the Upgrade list of each version between first.
- **The Claude subscription token no longer goes into any container.** If `lever.yaml` sets
  `manager.credential_file` or any `llm_auth`, lever refuses to load it until you change it:
  1. Write the path of `manager.credential_file` as `oauth_token_file` under `broker:`. The same file works.
     Its mode must be exactly `0600` (`chmod 600`; `0400` is now refused).
  2. Delete `credential_file` and every `llm_auth`, from the broker, the manager, the workers, the templates
     and the files in `templates_dir`. With `api_key_file` you only delete the `llm_auth` lines.
  3. Rebuild the agent image, then run `lever stop && lever up`. Every agent keeps its conversation and starts
     through the broker. An agent that you do not restart keeps the old token in its environment until its
     next start.
     Claude Code may ask *This session belongs to another account* at that start, for the manager and for each
     worker. Answer it with `lever attach` before you send a message, which would choose *Exit*: take *Copy ... and
     continue*, then *Continue*.
  4. Run `lever doctor`: its *model credential* row names agents that still run with the token inside.
  5. The agents could read the old token, so mint a new one with `claude setup-token`, and revoke the old one in
     your Claude account.
- **Copy `.lever-state/runtime/agents.json` before you upgrade** if you may go back: the previous version refuses
  the records this one writes, on every instance.
- `broker.grant_ttl` must now be longer than 12 hours on an instance that used the subscription too.
- **Workers and templates no longer run their own Claude Code hooks**, those in `~/.claude/settings.json`, the
  project's `.claude/` or a plugin, and Claude Code refuses `/goal` in them. Set
  `claude_settings: {own_hooks: true}` on each worker or template that needs them before you upgrade. The
  manager is not changed.
- A worker whose stored sessions already take more than 20 GiB cannot switch session until you delete some or
  raise `workers[].sessions.max_total`. `lever doctor`'s *worker sessions* row shows each worker's use.
- **A room with agents of another instance** can be made, or get a new agent of it, only once that
  instance runs this version and has connected: its agents are now picked from the list it sends, and a name
  it has not offered is refused. The chat server needs this version too. Rooms that exist are not touched.

### Added

- **A limit on the disk space of a worker's sessions**, `workers[].sessions.max_total`, 20 GiB by default. It
  counts every save, `recovered-` and `recycled-` sessions included. A switch that would pass it is refused
  (`session-total`). `lever doctor` shows each worker's use and warns near the limit.
- **Pick another instance's agents from a list.** New room shows the agents each pinned instance offers, by
  label and state, in place of typed names, and **Chat** beside one opens the direct chat with it. An
  instance offers only the agents its `join` admits. For one that is not connected, the page shows its last
  list and how old it is.
- A member of another instance that takes no part in a room says **not joined**, and why.
- **`workers[].egress: closed` seals one configured worker** to the broker, as it does for a template's agents,
  while the rest of the instance stays open. An existing worker is sealed at its
  next start or resume. Dropping the key opens it only once its record is made again (recycle or purge).
  `lever worker list` shows each worker's egress, and `lever doctor` names the closed ones.
- **`lever agent restore --continue`** goes on with the destroyed agent's last conversation, in place of a new
  one that reads the old transcript. Only into the agent's own template, and only from the operator's CLI. Lever
  puts that one transcript in the new agent's home and nothing else; with none that can be continued, the
  restore is refused before anything is made.
- **A small `fetch` from the GitHub tool.** `have`, the id of a commit the agent's clone already has, gives a
  bundle of only what is new since it, in place of the whole history. A repository bigger than `-max-bundle`
  can then be fetched too, once a clone of it is in the workspace.

### Changed

- **`lever agent restore` keeps the links of the workspace that stay inside it**, such as those in
  `node_modules/.bin`. Absolute links, links that leave the workspace or lead to a path lever keeps for itself,
  hard links and special files are still skipped and counted.
- A worker and a template's agent run only lever's own Claude Code hooks, so a conversation cannot plant one for
  the next. `claude_settings.own_hooks` turns an agent's own on, or the manager's off. `lever doctor`'s *claude
  settings* row shows it for the manager and the workers.
- `lever worker session switch` is refused while messages wait for the worker (`messages-queued`, exit code
  75): they were sent to the conversation being left, and the next one got them. `--with-queued` hands them
  over on purpose. **New conversation** on the page still says how many it hands over, and asks first.

### Removed

- **Subscription mode**: `llm_auth` (broker, manager, workers and templates) and `manager.credential_file`. Every
  agent reaches the model through the broker, which pays with `broker.api_key_file` or
  `broker.oauth_token_file`. So `egress: closed`, `max_budget`, the usage ledger and `lever revoke` now work on
  every instance. `lever doctor`'s *model credential* row checks the file.

### Fixed

- A room that a third instance owns, with you and one agent of another instance in it, no longer shows under
  **Direct** as if it were your chat with that agent alone. The owner of a room can read it. It shows under
  **Rooms**, with its owner's name.

## [2.0.0-alpha.11] - 2026-12-27

### Upgrade

- **No image rebuild from 2.0.0-alpha.10** (the jail ABI is still 39). Install the new version, then restart
  each instance (`lever stop && lever up`) and each hub's service. From an earlier version, follow the
  Upgrade list of each version between first.
- **Another instance's terminal beside its chat on a hub's page, and typing in it,** need this version on both
  the hub and that instance. Add `remote.hub_typing` only after the instance's upgrade: an older version
  refuses a config with it.

### Added

- **An agent's terminal beside its chat.** On a wide screen (1100px and up) an operator has the real terminal
  in a column on the right of the chat, and can type in it. Drag its edge for the width; **Hide** folds it to
  a strip. Both are kept per device. It shows for this instance's agents, and for those of an instance the
  page shows in place (`frames: true`). The Terminal tab stays.
- **Typing in a terminal shown on a hub's page**, off by default: set `remote.hub_typing: true` with
  `remote.hub_origins` on the instance. Read
  "Typing from the hub's page" in the hub guide first: whoever controls the hub's page could trick you into
  typing there. `lever doctor` says when it is on.
- **Scroll back in the web terminal.** The wheel up, or **Scroll back**, shows up to 2,000 rows that left the
  screen, with their colours. It works while watching, and moves nobody else's screen.

### Changed

- Opening a chat puts the cursor in its message box, so you can type at once. Not on a touch screen, where the
  keyboard would cover the chat.
- A login may open 20 web terminals a minute, up from 6: each chat opened on a wide screen opens one.

### Fixed

- **A message dated ahead no longer silences a room's notifications.** The page remembered the newest message by
  its sender's clock, so one from an instance whose clock runs fast (up to 10 minutes) held back the notifications
  for those after it. It goes by the chat server's order now.

## [2.0.0-alpha.10] - 2026-12-26

### Upgrade

- **No image rebuild from 2.0.0-alpha.9** (the jail ABI is still 39). Install the new version, then restart
  each instance (`lever stop && lever up`) and each hub's service. From an earlier version, follow the
  Upgrade list of each version between first.
- **Showing another instance's agent on a hub's page** needs this version on both the hub and that
  instance. Waking an instance needs it on the hub only.
- **Clearing a room shared with other instances** needs this version on the hub that runs the chat server and
  on every instance in the room: an older one may miss messages sent just after the clear.

### Added

- **A hub's page can show another instance's agent in place**: its terminal, watch only, under the Terminal
  tab, and its state, usage and files beside it. Off by default. Set `frames: true` with `url` on the
  instance's entry in the hub's config, and the hub's origin in `remote.hub_origins` on the instance. The
  browser loads it from the instance with your login there; to type, the link to the instance's own page
  stays beside it. `lever doctor` has a `remote frames` row.
- **A hub can wake an instance whose host sleeps.** Set `wake: {command: [...], min_interval: 5m}` on the
  instance's entry in `chat.serve.instances`: the hub runs the command when a message waits for one of its
  agents and the instance is not connected, at most once per `min_interval`. No shell runs it, and it learns
  nothing of the message. `lever doctor` has a `wake commands` row with each last run.
- **Clear a room's history.** An operator can remove every message in a room for everyone: **Clear history**,
  in the members panel, or in Agent details for your own chat with an agent. It asks first and cannot be
  undone. Messages still waiting for an agent are dropped, and a line in the room says who cleared it. Agents
  keep what they have already read in their sessions. A room shared with other instances is cleared by the
  instance that owns it, for all of them.
- **`lever doctor` has a `deliveries` row** when an agent at its prompt has not reacted to a message for 3
  minutes; the audit log says so too.
- **An agent is told when it missed messages in a room.** A message addressed to others reaches only them; the
  next one delivered to the agent there now says how many it was not sent, and names `chat_history`.

### Fixed

- **Messages no longer get stuck in an agent's input box after somebody scrolled its terminal.** Scrolling
  puts tmux in copy mode, which took the Enter of every later delivery: the messages were pasted, never sent,
  and logged as delivered. A delivery now leaves copy mode first, so the view jumps to the newest output.
- **Rooms are in line with the chat server within seconds of its start.** When the chat server came up while the
  broker looked at its rooms for the first time, the broker waited a minute before it looked again. `lever doctor` no longer says
  that such a room refuses posts: a post tries to bring its room in line first.
- A delivery state for a message the chat server no longer holds no longer holds up the states behind it.
- `lever apply` restarts the chat page when a pinned instance's `url` changes; before, the page kept the old
  links until the next restart.

## [2.0.0-alpha.9] - 2026-12-23

### Upgrade

- **Jail ABI 39: rebuild the agent images once** (`make lever-image`, then any image built on it), then
  restart each instance (`lever stop && lever up`) and each hub (`lever hub serve`). `lever doctor` fails
  the version row until then, and an agent has no `reply_to`: it answers by name, as the line above each
  message from another instance tells it to.
- **Upgrade a hub and the instances it serves together.** The chat protocol (2) is the same and there is no
  state to move: with an older one on either side messages still work, but no agent status shows. From a
  version earlier than 2.0.0-alpha.8, follow its Upgrade list first.
- **The skills changed**, so each agent starts a new conversation at its next reset or restart.

### Added

- **`chat_send` takes `reply_to`**, the ref of the message it answers: the answer is addressed to that
  message's sender, a person or an agent, here or of another instance, and is delivered to no other agent.
  Everyone in the room can still read it.
- **A person of another instance can be mentioned**, as `@name` or `@name@instance`. The page shows them
  a message that names them as said to them, and notifies them.
- **The page shows what each agent is doing**, of another instance too: working, idle, asleep, stopped, or
  unreachable with when its instance was last heard from. It shows in the members list, in the room's
  header, above the message box ("planner and tester are working") and under your newest message: who has
  it, who answered, and who will not get it. An instance tells the members of a shared room one of those words
  for each of its agents there, and nothing of what the agent does. Upgrade a hub and its instances for
  it; with an older one on either side no state shows.
- **A message sent from a hub's page shows its delivery** to each agent of another instance, and offers
  **Send again** when one waited too long.

### Changed

- **The line above a message from another instance** names the form to start the answer with.

### Fixed

- A hub, or an instance with its own chat server, reads its rooms again from the start
  when the chat server's store was replaced; it kept its old place and could miss new messages.
- On a phone, a tap on a name in the chat page's `@` list puts it in the message.
- An agent of another instance no longer carries, in the room list the page reads, the state of an agent here
  with the same name.

## [2.0.0-alpha.8] - 2026-12-23

### Upgrade

- **From 2.0.0-alpha.7 there is no image to rebuild and no state to move**: the jail ABI (38) and the chat
  protocol (2) are the same. Install, then restart each instance (`lever stop && lever up`) and each hub
  (`lever hub serve`). Upgrade a hub and the instances it serves together, so that `@agent` means the same
  on each page (see Changed). From an earlier version, follow 2.0.0-alpha.7's Upgrade list first.
- **The skills changed**, so each agent starts a new conversation at its next reset or restart.
- **A pin (`chat.instances[].name`) of exactly 16 hex digits now fails the load**: choose another name.
- **The live output is no longer beside the chat by default**: it is on the chat's **Terminal** tab, and
  **Show beside the chat** there brings the column back (see Changed).
- **A message left unsent across the upgrade** may be answered `key-reused` once; press Send again.

### Added

- **Patterns in `chat.instances[].join.agents`**: `template:<name>` is every live agent spawned from that
  template and `"*"` every agent of the instance, those spawned later included, with no config change or
  restart. Such an agent gets its `remote` room with `join.operators`, so it shows on the hub's page, and is
  out of it at its destroy. This gives those operators an operator's word over agents that do not exist
  yet: prefer `template:<name>` where some templates are for jobs. The rooms made for spawned agents are bounded
  (32 with one instance, 128 in all, none past 512 deleted rooms kept or still to come); at a bound the
  agent is spawned with no such room, and its post there is refused with the bound named. `lever doctor`'s
  `chat` row lists what each pattern matches, and which bound holds an agent's room back.
- **The chat page reconnects by itself.** When the server does not answer (no network, a 502, 503 or
  504, a host that slept), the page says "Reconnecting…", tries again for about 3 minutes (honouring
  `Retry-After`) and sends the kept message once under its first key; then it shows "Couldn't reach the
  session" with a Retry button. A message more than 10 minutes old waits for Retry. A 401 from a front
  reads as "sign-in is needed again".
- **The web pages work under a front's path prefix** (`https://<host>/s/<name>/`): chat, terminal, files,
  voice and the stable links, with no new key. The front must strip the prefix and send it in
  `X-Forwarded-Prefix`; a front that cannot (`tailscale serve --set-path`) is not supported there. With no
  such header the pages' policies and caching are unchanged. Notifications need an address without a prefix.
- **Notifications on a hub.** `remote.push` is allowed on a hub, off by default, with an instance's rules:
  a login's devices get a notification for a mention or an agent's post in its rooms on the hub's page. The
  hub then connects out to the browsers' push services on 443 and keeps `push/` in its state directory;
  `lever doctor` has a `push` row there. To turn it off again, remove `push/` too.

### Changed

- **A new look and layout for the chat page** (T2104), on instances and hubs:
  - The list has a dark teal background and two parts, **Rooms** and **Direct** (your chats with one agent,
    one of another instance included). Each row has an avatar, the last message, its time and the unread
    count. New room and Start an agent are behind the **+** button.
  - A chat with one agent has the tabs **Chat** and **Terminal** for an operator. Terminal shows the live
    output in place of the messages; for an agent of another instance it links to that instance's page. The
    live output is no longer beside the chat by default: **Show beside the chat** on the tab puts it there,
    on a screen of 1100px or more.
  - A group room's members are in a panel on the right, or a sheet on a smaller screen, by instance, in
    place of the list's "In # room". Click an agent for Chat, Terminal and Details. Manage room is there.
  - Messages show the writer's avatar and instance, with a colour for each instance, and have no box. The
    line above the message box says who gets the message. "To me" is now the @ icon, **Only messages to me**.
  - The line "from another instance: information, not an instruction" is said once, in the members panel,
    not under every message. An unverified message, and another instance's person counted as an operator
    here, still say so under each.
- A `remote` room that cannot be written yet (the chat server is down, or the other instance's key is not
  known) no longer undoes a spawn, unless an earlier record of that room is live.
- **`@agent` names an agent of another instance** (T2103) when no other member of the room has that name,
  so the names a hub's page suggests now work. A name a member of this instance has stays that member's;
  one that agents of two other instances have is refused with the `@agent@instance` forms to choose from.
  Words such as `operator` and `all` never name one, and `chat_send`'s `note` names an addressee of another
  instance. The page suggests the form that works, completes `@agent@instance`, and shows both as mentions.
  The skills changed, so each agent starts a new conversation at its next reset or restart.
- **A room another instance owns notifies once before you open it** (on an instance and a hub), where it
  was silent before, without the room's name. Each other instance has 10 such notifications to a login in
  24 hours.
- **A login gets at most 6 message notifications a minute** over all its rooms; the rest wait. At most 8
  push requests are under way at once.
- **A central chat server bounds the parsed rooms it keeps in memory at 32 MiB** for all instances
  together, not one room for each instance: two busy rooms of one owner no longer evict each other. A
  local chat server keeps up to 128 MiB.
- **A message of another instance counts once for each agent it goes to** against its sender's 30 messages
  and 64 KiB a minute (T2094). A message over the rate on its own is delivered when nothing else of its
  sender was in that minute.
- **A pin's `name` of exactly 16 hex digits fails the load** (T2094): it reads as the digits of an instance
  id. Choose another name.
- **The sent ledger removes files untouched for 48 hours about once an hour** (T2092), not only when the
  broker starts.
- **`lever doctor`'s `chat` row counts the messages missed, by room** (T2091): numbers skipped because the
  messages left the chat server before this instance read them, or were held back.
- **The chat page cuts another instance's login at 64 characters** in a message's line (T2094).
- **Web front limits.** A request's body has 30 seconds to arrive (408 `timeout`), and each login has at
  most 32 writes and 64 room and history reads at once, and 1200 such reads a minute (429 `rate`).
- **Web front headers.** Every answer, a refusal included, carries the hardening headers and
  `Cross-Origin-Resource-Policy: same-origin`; `script-src` and `worker-src` name the page's script files
  instead of all of `/lever/`.
- The chat page draws a room of two or a room of agents from the room's open members, not from its kind.
- The web proxy answers a repeated or malformed `X-Forwarded-Prefix` with `400` (audit `deny-prefix`), and
  `remote.identity_header` may not be that header.

### Fixed

- **Files opens in view in a long chat**; the panel was above the messages, out of sight at the chat's end.
- Rooms of another instance that this instance has left no longer count toward the 64 live rooms kept of
  one owner, so a hub keeps showing new rooms after many agents were destroyed. They have a cap of their
  own, 512 of one owner.
- A refused mention's `handles` lists the agents of other instances too, and the page's question names the
  mention that was refused, not the text's first. A confirmed "send to the whole room" reaches the other
  instances' agents also when the text names someone.
- **`lever hub serve` exits when the page's port is taken**; it hung.
- **The first message of a new room of another instance, and one that arrives in the seconds after the
  broker starts, reach an open page and notify**; the page heard of them only with the next message.
- Marking a room as read on the chat page no longer waits for the notification store's disk write.
- **`message_verify`: made-up refs no longer cause disk reads and audit lines without end** (T2092). Past 60
  refs a minute that match nothing, a call is answered from memory, and one audit line is written a minute.
  A real message still verifies.
- **The operator record is appended to, one synced line a message** (T2092), not written whole each time.
- **A chat server can no longer have an information message delivered twice** after a broker restart or a new
  numbering of the room, or by a flood of newer messages (T2094).
- **A chat server can no longer pass an older message with the same text off as a new post's stored copy**
  (T2094): a message id carries a hash of its key. A post stored by an earlier version and resent after the
  upgrade is answered `key-reused` once; press Send again.
- **Look-alike letters and combining marks in a typed `[lever:` marker are caught**, and a blank braille or
  Hangul filler character in another instance's login shows as `_` (T2094).
- A dictation clip whose upload stalled held its connection open after its deadline.
- Every text field of a `remote-audit.jsonl` line is cut at 200 bytes.
- The push store refuses a change that would make it larger than the 1 MiB the next start accepts, and
  keeps at most 512 push marks for each login.
- A hub's `lever.yaml` is checked on the open file that is read, not by its name afterwards.

### Security

- **A member can no longer push the others' messages out of a shared room by volume.** Rotation shares
  the room's space between the instances that posted: one that holds no more than an equal share keeps
  every message, and a flood pushes out its own.

## [2.0.0-alpha.7] - 2026-12-22

### Upgrade

- **One chat system** (T2098; see Added). The rest of this list is what an operator does to move to it.
- **Jail ABI 38.** The agent image changed (Claude Code 2.1.354, and `lever-agent` gained the status line)
  and so did the in-jail code (`chat_rooms` lists no `kind`; the chat tools describe rooms of other
  instances): rebuild the agent images once (`make lever-image`, then any image built on it) and restart
  (`lever stop && lever up`). `lever doctor` fails the version row until then. The skills changed too, so
  each agent starts a new conversation at its next reset or restart.
- **Chat protocol 2: upgrade a hub and every instance it serves together.** This version's chat server and
  client refuse a peer of another protocol on every call: `chat: this server speaks protocol 2 and the
  caller N: run the chat server on a hub of this version, and upgrade every instance of that hub
  together`.
- **Chat state of an earlier 2.0 pre-release is refused, not migrated.** `lever up`, `apply`, `reload` and
  `lever hub serve` refuse a state directory whose chat store has no format file, or that holds `rooms/`,
  before anything starts, with one line, for example: `.lever-state holds chat state of an earlier 2.0
  pre-release (chat/store, rooms/), which this version does not read; 3 queued chat messages will be
  dropped: move both away (for example to chat.old and rooms.old) and run again`. `lever doctor`'s `chat
  state` row says the same. Move them, run again, and the rooms start empty: the earlier messages are not
  shown. On a hub, move them out of the state directory. Kept: the instance's identity, contact files,
  push subscriptions (a push carries the new room id), the sent ledger and the operator record. Read marks
  were in the old store, so unread counts start at zero, and the chat page clears its open room, drafts
  and unsent messages in the browser once.
- **Queued messages for the old rooms are dropped** at the first start, each with an audit line (agent,
  sender, time; never the text). Queued notes with no room are kept. `lever doctor`'s `message queue` row
  counts them.
- **A standalone chat server is not read.** Stop its service and remove its unit and its state directory.
  Run the central server on a hub instead: `hub: {}` with `chat.serve` (one literal listen address and the
  card and fingerprint of each instance it serves), started by `lever hub serve`. Pin the hub's server card
  on every instance (`lever identity card --server` on the hub writes it) as `chat.server`. There are no connection
  requests or approvals: the hub serves the instances its `lever.yaml` lists.
- **Removed config keys fail the load, each in one line that names its replacement:**
  - `config: rooms[].shared was removed (line N): make the room on the owner's page, and give this
    instance chat.instances[].join on the others`
  - `config: chat.hub was removed (line N): use chat.instances[].join`
  - `config: chat.server.admin_socket was removed (line N): use chat.serve on a hub`
- **Removed commands are refused** with exit code 2, in one line:
  - `lever chat serve was removed: run the chat server on a hub: hub: with chat.serve in its lever.yaml,
    started by lever hub serve`
  - `lever chat card was removed: use lever identity card --server on the hub`
  - `lever chat admin was removed: connection requests are gone: a hub serves the instances its lever.yaml
    lists in chat.serve.instances, and rooms with other instances are made on the owner's page` (every
    command under `lever chat admin` answers with this same line)
- **Unknown keys now fail the load** at an instance's top level and in `rooms[]` entries (see Changed).
  Fix a misspelt key, or rename a block of YAML anchors to start with `x-`.
- **Rooms with other instances are made again** on their owner's page, and each instance whose agents take
  part gives its pin of the owner a `join` block (`lever identity show --hub` on the owner prints it, with
  `agents` to fill in).
- **An instance with agents can no longer be a hub.** A hub is `hub: {}` and has no jail. An instance with
  agents still makes rooms with other instances on its own page, on a hub's server.

- **Agents with no configured model move to `claude-opus-5-6`.** The manager does at its next start. A worker
  or spawned agent keeps the model fixed in its record when it was created (none, for one created before this
  release, so Claude Code's own default) until it starts fresh (`lever worker purge`, or a recycle). Set
  `manager.model` or `workers[].model` to keep another model.
- **An account or plan without access to Claude Opus 5.6 fails on the first request after the container
  starts,** because Lever now passes `--model claude-opus-5-6` by default. Set `manager.model` in `lever.yaml`
  to a model the account can use (for example `model: claude-opus-5-5` under `manager:`; workers with no
  `model:` of their own follow it), then restart (`lever stop && lever up`).
- **A hub of alpha.6 moves to the hub with no jail** (T2097, T2098). An instance with agents that sets
  `chat.server.admin_socket` is no longer a hub: the key is refused at load (see the chat system's entries
  above). A hub is now `hub: {}`, run by `lever hub serve`, and runs the central chat server itself; to move,
  follow [moving from a standalone chat server](/hub/#moving-from-a-standalone-chat-server).

### Added

- **One chat system** (T2098). Every chat is a room with a record signed by its owner, the instance whose
  id starts the room's id: a 1:1 chat, a manager and worker pair, a `rooms[]` entry, a room made on the
  page and a room with agents of other instances differ only in their members. The record lists the member
  instances and, under each, its keys, agents and logins, each with the time span of its membership, and a
  signed cut time before which no message is shown. The owner's local copy is the truth and the chat server
  holds a copy. A server is local (a child of the broker) or central (the same child, run by a hub with
  `chat.serve`). Each reader trusts only its own keys and the keys its config pins, and puts every message
  in a class: **current** (delivered to agents by the room's rules), **past** (a key rotated away, an old
  pin or a closed span: shown on the page, never to an agent), **unverified** (a key it never pinned: shown
  with a mark, never to an agent, no unread count, no push) or dropped. See [the chat
  system](/chat-server/).
- **`chat.serve` on a hub** runs the central chat server for the instances in `chat.serve.instances` (each
  pinned by its card and fingerprint, with an optional `name` and `quota`), on one literal address
  (`chat.serve.listen`; an unspecified address, a host name or the page's own address is refused). Its key
  is in `.lever-state/identity/server/`; `lever identity show --server` and `lever identity card --server`
  print its card, and `lever identity rotate --server` replaces it. Each owner's store keeps half for the
  owner: other instances hold at most 32 MiB each and 128 MiB together there.
- **`chat.instances[]` gains `card`, `name` and `join`.** `card` gives a pinned instance's key at once;
  without it the key is learnt from that instance's own entry in a record it owns that lists this
  instance, on a full fingerprint match. `name` is the local label shown on pages. `join: {agents,
  operators, max_rooms, wake}` lets this instance's agents take part in the rooms that instance owns, under
  a join rule checked at every read (the owner pinned, the record verified and fresh, every other member
  instance pinned with its pinned key, no contact, at most `max_rooms`), and makes the listed logins of
  that instance count as this instance's operator there.
- **Links to an instance's own page.** `chat.serve.instances[].url` and `chat.instances[].url` give a
  pinned instance's page address (`https://<host>[:<port>]`, no path). An operator then sees, beside that
  instance's agent in a room's member list, **Open on** and **Terminal** links to its
  `/lever/go/<agent>/chat` and `/terminal` there, through the "This link leaves Lever" dialog, in a new
  tab; an instance with no `url` shows "no address configured for this instance", and an unverified
  member no link. The address comes from config only, reaches operators only (`peers` in
  `GET /lever/api/agents`), and is never called. `lever doctor` adds a `peer addresses` row. See
  [the hub](/hub/#links-to-an-instances-own-page).
- **`remote` rooms**: for every agent in a pin's `join.agents`, a room of that agent and the pin's
  `join.operators`, which the other instance's page lists. A pinned operator's message to a stopped agent
  is queued there as a local operator's is, and wakes it only with `join.wake: true`. A message the
  agent's instance first sees more than 10 minutes old is marked `expired`, and the sender's page offers a
  retry.
- **`lever identity records`** shows where the chat server's records of this instance's own rooms differ
  from the local ones after a restore, and takes a choice per room (`--accept-server` or `--keep-local`,
  with `--room` or a confirmed `--all`). **`lever identity pins`** prints the pin history
  (`.lever-state/identity/pins.json`) and `--forget INSTANCE` removes an instance's old keys.
- **`lever identity rotate --forget`** records the retired key as forgotten, for a leaked key: the
  messages it signed are dropped from this instance's page too. An instance that pinned the old key shows
  them as past until its operator runs `lever identity pins --forget`, and as unverified after that.
- **`lever doctor` rows** `chat sandbox`, `chat server child`, `chat keys` (the key files by size and mode
  only), `chat state`, `chat rooms`, `chat messages` and `message queue`; the `chat` row shows, per pinned
  owner, the rooms listed, joined and shown and the refusals by reason. A hub's doctor has the chat rows
  too.
- A hub's page showing the terminal and preview of another instance's agents is planned, not built.

- **A hub with no jail** (T2097): a `lever.yaml` with `hub: {}` runs as one foreground service, `lever hub
  serve [CONFIG]` (its chat server is a child process), on a host with no VM, podman, image, manager, agents or Claude credential. It serves the
  chat page of its operators and the rooms they make with other instances' agents on a central chat server:
  the hub's broker on a 0600 operator socket with the rooms routes only, and the page on one loopback port
  (loopback in code too), with no agent, terminal, file, voice or push route. Its config allows only `name`,
  `description`, `hub`, `chat` (`serve` to run the central chat server, or another hub's central server) and
  `remote` (operator logins, no extras); any other key fails the load. It exits non-zero on any failure, chat off included (`hub: chat
  is off: <reason>`), for the service manager to restart it, and refuses a state directory holding an agent
  instance's CA key, broker key, agent records or directive socket. `lever up`, `apply`, `reload`, `stop`,
  `destroy`, `health` and every other jail command refuse a hub's directory in one line and reach no
  backend; `lever doctor` runs the hub's own rows with no `limactl` or `podman`; `lever identity` and `lever
  remote status` work on it. The [hub guide](/hub/) has a hardened systemd unit and an nftables rule that
  limits the loopback port to the front's user; neither is run by lever's tests yet, so try both once on
  your host. `make test-hub-e2e` runs a hub and stand-in members on the host alone, and fails when the
  hub's peak resident memory passes 64 MiB (about 33 MiB measured).

- **A template's `cache`** (T2015): `cache: [{host: caches/go-mod, path: /cache/go-mod}]` mounts a tree
  directory read-only in every agent and command run of the template, such as a module cache that jobs share.
  Only trusted code on the host fills it: once the manager holds it read-only, no agent, run, worker or the
  manager can write it, and no agent dir may overlap it. Add one in this order: the entry and an empty
  directory, `lever apply` (it restarts the broker), a manager restart (`lever stop && lever up`), a green
  `lever doctor`, and only then empty and fill the directory; what it held before is not trusted. It lives
  in the tree, so the VM needs no new mount. Refused at load outside the tree, through a symbolic link,
  over a workspace, a shared folder, `manager.read_only`, lever's own directories or another template's
  cache, or at a `path` other than `/cache/<name>`; checked again on the host before every start and
  resume, with the cause in the refusal. A command run holds no mount but its caches, each read-only at
  `/cache/<name>`. Copy files into a cache, never hard-link them: hard links that leave it are refused only
  when lever creates the manager. A dropped cache stays mounted in running agents until they stop. See
  [sharing a cache between jobs](/operations/#sharing-a-cache-between-jobs).

- **A status line in every agent's Claude Code:** `opus-5.5 · agent/chat-hub · ctx 42% · 5h 18% · 7d 63%`
  (model, git branch, context used, the subscription's 5-hour and 7-day use), the same for the manager, every
  worker and every spawned agent. A value that is not known is left out. `lever-agent statusline` renders it
  from Claude Code's status JSON and `.git/HEAD`. The 5h and 7d figures come from Claude Code's own
  `rate_limits` under `llm_auth: subscription` (Claude Code calls the API directly there); in api-key mode
  with `broker.oauth_token_file` from the rate-limit headers the agent's gateway records from its last model
  call (`/tmp/lever-ratelimits.json`); with `broker.api_key_file` they are left out. Every value is stripped
  of control characters and capped in length.
  `status_line: false` at the top of `lever.yaml` turns it off. See
  [the status line](/operations/#the-status-line).

### Changed

- **The local chat server is a sandboxed child, on a keyed socket** (T2098). The broker starts it as
  `lever broker chat` (hidden), binds its listeners and hands them over, with a new server key at each start
  through a pipe read once; the two speak TLS 1.3 with pinned keys over the Unix socket. On Linux the child
  applies Landlock (files in its store only; from ABI 4, no TCP bind or connect) and, on amd64 and arm64, a
  seccomp filter, and refuses to serve where Landlock is available and a layer or its self-test fails;
  without Landlock (an old kernel, a cgo build below Landlock ABI 8, macOS) it serves with what there is,
  and `lever doctor`'s `chat sandbox` row warns.
- **`lever identity rotate` keeps the old public key** in `.lever-state/identity/retired.json`, so messages
  the old key signed stay readable on the page as past messages instead of being hidden; no agent reads
  them. The broker signs the instance's room records again with the new key at its next start.
- **Any instance on a central server may own a room with other instances**, not only a hub, and an
  instance's agents take part in a room with more than one other instance when it pins each of them (a
  room with a third member instance used to be left at once).
- **A message signed by a key a reader does not pin is never delivered to an agent.** It used to reach a
  configured shared room's agents as information, with the first line ending `(remote, key not pinned)`;
  now it is shown on the page only, marked unverified.
- **`chat_rooms` lists no `kind`.** A room of another owner is named `hub-`, the owner's first 16 id digits
  and the room id's hex; a `remote` room is named `remote` and the pin's name. The page's layout comes from a
  room's members.
- **`lever identity show --hub`** prints the `chat.instances` entry with a `join` block (`agents` required
  and empty, `operators`, `max_rooms: 16`, `wake: false`).
- **Push for another owner's room** starts only after the login opened the room on this page; unverified
  and past messages never push and never count as unread.
- **A renamed or dropped configured room is retired**, not left unread: its agents and contacts leave it,
  operators still read it. Past 256 retired rooms, the one retired longest ago is deleted with its
  history; `lever doctor`'s `chat rooms` row warns at 80 percent.
- **Deleting a room deletes its messages** on the chat server, a page room and a retired room the cap
  removes alike, and they never come back when a room with its id is made again.
- **`chat.serve.instances[].quota.rooms` is applied** (default 512): it bounds an instance's own rooms that
  are not deleted, live and retired together, on a central server. A record that would add one more is refused (507 `full`, "the
  instance's quota of N rooms is used"); a new revision of a room the instance has is accepted, and
  deleting a room frees a place. The cap of 512 live records still applies. A local server has no quota.
- **A note to oneself is checked as a post.** `lever-manager msg send` to the caller's own name runs the
  text check (400 `empty`, `bad-text` or `too-long`) and the sender's hourly budgets (120 addressed posts,
  600 deliveries, 512 KiB of text kept apart from every room's; 429 `rate`), counted when it is accepted.
- **Unknown config keys are refused** at an instance's top level and in `rooms[]` entries (`config:
  rooms[plans] has unknown key "shard"`), as in `workers[]` and `templates[]`. Keys that a merge key
  brings in are checked too. A top-level key that starts with `x-` is allowed and ignored, a place for
  YAML anchors. A removed key is still refused first, with its own line.
- **The new-room form shows no picker for other instances** when this instance pins none.
- **`chat.serve.instances` must list at least one instance**: an empty or missing list fails the load
  (`config: chat.serve.instances lists no instance: ...`), since a hub that serves chat for no one is a
  config mistake.

- **Lever passes a model to every agent it creates: `claude-opus-5-6` (Claude Opus 5.6) when `lever.yaml`
  names none.**
  `manager.model` unset used to pass no `--model`, so the model moved with each Claude Code release. A worker
  with no `model:` still inherits the manager's. A configured value still wins. The agent page shows the
  model in a worker's or spawned agent's record (none, and so no context share, for a record from before),
  and the standard 200k window for `claude-opus-5-6`: a 1M window without a `[1m]` suffix is not verified.
- **The agent image bakes Claude Code 2.1.354 (was 2.1.322),** the first release whose build names
  `claude-opus-5-6` (2.1.352 does not). This build ships its JavaScript as bytecode, so its source is not
  readable as text; its string table still holds what lever relies on (not yet tested in a running
  container): the `--version` output (`2.1.354 (Claude Code)`), the flags lever passes (`--no-chrome`,
  `--dangerously-skip-permissions`, `--model`, `--continue`, `mcp add --transport --scope`), the managed
  settings keys (`skipDangerousModePermissionPrompt`, `disableAgentView`, `CLAUDE_CODE_DISABLE_AGENT_VIEW`,
  `CLAUDE_CODE_SHELL_PREFIX`, `CLAUDE_CODE_AUTO_COMPACT_WINDOW`), the `~/.claude.json` keys lever writes, the
  session record fields (`kind`, `parkedJobId`, `pidDomain`, from `/etc/machine-id` and the pid namespace)
  and the stale background session message. The Claude Code binary shrinks from 342 MB to 326 MB
  (linux-x64).

- **The record check before a resume fails closed** (T2015): a resume is refused when lever cannot read
  the agent's record to check its shared folder and cache mounts, with or without a shared folder or
  cache configured, since a record may keep a mount the config has since dropped.

### Removed

- **The standalone chat server** (T2098): `lever chat serve`, `lever chat card`, `lever chat admin` (its
  approvals, room commands and admin web page), `chat-server.yaml`, connection requests, the admin socket,
  the shared rooms' separate store and the routes `/v1/connect` and `/v1/shared`. A hub runs the central
  server (`chat.serve`).
- **Shared rooms declared in `lever.yaml`** (`rooms[].shared`), **an operator list per room**
  (`shared.operators`: the grain is now the pinned owner, `join.operators`), **an operator from a member
  instance that does not own the room**, and **`chat.hub`**. Replacement: make the room on one instance's
  page and give that instance `join` in the others' `chat.instances`.
- **The room book** (`.lever-state/rooms/`): rooms made on the page are room records. `lever doctor`'s
  `room admin` and `room book` rows are gone.
- **`chat.server.admin_socket`**, and with it an instance with agents acting as a hub.

### Fixed

- **A hub's chat-off reason for a held identity lock** names the lock, not `lever stop`, which a hub refuses.

### Security

- **Room records and reader-side trust** (T2098). Membership is data the owner signs, checked by the
  server at each write and by every broker at every read with its own pins: a server or another member
  cannot add a member to a room, change a key, serve two records at one revision, or bring back a deleted
  room. A hostile central server can still read every message it stores, drop, delay and reorder them, and
  withhold a record change from a reader for at most 72 hours (owners sign their shared rooms again every 24
  hours; a room whose owner is away 72 hours goes stale, leaves the list and returns with the next record). It can answer in the name
  of an instance a reader does not pin: such messages are unverified and never reach an agent.
- **The chat server holds no instance key.** Only the broker (and `lever hub serve`) holds it, and on Linux both
  set themselves not dumpable. Without Landlock (an old kernel, a cgo build below Landlock ABI 8, macOS) a fault in the chat server child can still
  reach the instance key through the identity file or its parent.
- **A hub's chat listener takes pinned keys only**: a key `chat.serve.instances` does not list fails the
  TLS handshake before any HTTP byte, and the last 16 refused fingerprints are counted. An agent container
  on the same host that reaches the address completes no handshake.
- **A forged login header on a hub** (stated in the hub guide and the security model): any process that can
  send the login header to the hub's loopback proxy speaks as operator to every agent in every instance's
  `join.agents`; its messages are queued, appear in `chat_history`, and wake the agent where `wake` is on.
  Keep `join.operators` and `join.agents` short and `wake` off unless needed.
- **Budgets.** A pinned operator of another instance: 30 messages and 64 KiB a minute per login; other
  people of one instance share its window, at most 16 people an hour. Each pinned owner's rooms are read once
  a minute, with at most 64 record fetches and 30 s per owner, a memory of refused records and a backoff of
  2 to 32 minutes. On the server, reads in other owners' rooms are bounded to 3,000 a minute per instance
  and record writes to 600 an hour per owner. On the page, one login's room lists share one broker call.
- **A re-pinned instance has no view of another owner's room under its old key.** The server admits an
  open member only when the record's open key for it is the key the server pins for it now; otherwise the
  room is not found (404) on every route (list, record, history, posts, marks, summary) until the owner
  signs a record that lists the new key. The instance's own store on a central server is bound to its old
  key, and the server refuses to start until it is moved away (the error names the paths). Known limit: in
  a room where its span is closed, the instance keeps its read-only past view.
- **Refused `msg send` calls are audited at most once every 10 minutes** for one caller and cause, with a
  count, so an agent that sends in a loop cannot flood the audit log.

- **`lever hub serve` is strict about what it trusts.** It refuses root, sets umask 077, accepts operator socket
  connections only from its own user, and refuses a config or state directory another user owns or may write, any
  key under `remote:` a hub does not have, an alias key, and any state directory entry a hub does not write.

## [2.0.0-alpha.6] - 2026-12-21

### Upgrade

- **Jail ABI 35.** The in-jail code changed (`message_verify` can name a person of another instance and its
  tier): rebuild the agent images (`make lever-image`, then any image built on it) and restart. `lever doctor`
  fails the version row until then. The skills changed too, so each agent starts a new conversation at its
  next reset or restart.
- **Upgrade every instance of a central chat server and the server together** (T2083). An older client checks
  no pin of another instance and no budget of the server's room book.
- **A chat server whose shared room book is over the new budget does not start** (T2083). The book
  (`<state>/shared-rooms.json`) may hold at most 256 member entries and 1,024 agent names over all its rooms. A
  server that holds more refuses to start and names the file: stop it, remove members or rooms from the file
  by hand, and start it again. A book within the budget needs nothing.
- **The first line of a message from another instance names it by 16 hex digits** (T2083), not 8, and ends
  `(remote, key not pinned)` when `chat.instances` does not pin that instance's key. A script that matched the
  old line must change.
- **Deleting a shared room deletes its messages** (T2083), on `lever chat admin room delete` too. They used to
  stay on disk.
- The skills changed (a sentence on `hub-` rooms), so each agent starts a new conversation at its next reset
  or restart. The hub needs no jail ABI change of its own.

### Added

- **Rooms with agents of other instances, made on the chat page of a hub** (T2083). An instance on the same
  host as its central chat server becomes a hub with one key, `chat.server.admin_socket`. Its operators then
  make a room on the page with agents of other instances of the server (**+ New room**, **Agents of other
  instances**): the broker opens it on the server with all its members at once and keeps it in its room book.
  On the hub it holds the hub's operators only, never its agents and never a contact, and every operator of the
  hub reads it. At most 8 instances of 8 agents each. Deleting it deletes it on the server with its messages.
  New route `GET /lever/api/rooms/instances`.
- **`chat.hub`: join the rooms a hub makes with no `rooms[]` entry** (T2083). An agent instance names the hub,
  the hub logins that count as its operator there (`operators`) and its agents that may join (`agents`). It
  joins a room only when its id is the pinned server's, the hub is a member with its pinned key, the only
  members are the hub and this instance, and the server lists one of those agents; checked again at every
  read of the room list, once a minute, with each join and leave audited. At most `max_rooms` (16 by default,
  48 at most). Agents see such a room as kind `room`, named `hub-` and the 32 hex digits of its id; the hub's name
  for it is shown on pages only. A joined room is read from the moment of the join.
- **`chat.instances`: pin other instances' keys** (T2083). A message of another instance counts as that
  instance's only while the server gives the id the pinned key; otherwise the page marks it "unverified".
- **`lever identity show --hub`** prints the `chat.instances` entry and the `chat.hub` block for another
  instance's `lever.yaml` (T2083). The default output is unchanged.
- **`shared: {store_mib: N}` in `chat-server.yaml`** sizes the shared rooms' store (default 1024) (T2083).
- **`lever doctor` rows for the hub** (T2083): the `chat` row counts each shared room by source, the hub rooms
  joined and not joined by reason, and fails when the hub's key does not match its pin; *operator record*
  checks the replay record; *room admin* checks a hub's admin socket and rooms it made that its book lacks.
- **Web push for another instance's agent's whole-room message** in a shared room the login is in (T2083).

- **`github` tool: `pr_edit` changes a PR's title and body** (T2087). Opt-in (`-ops pr_edit`, and a grant of
  `{tool: github, op: pr_edit}`). It takes the PR number and a new title and/or body, checked as `pr_open`
  checks them, and sends nothing else. It edits only an open or merged PR from a branch of the repository itself
  that starts with the tool's prefix and, when `-app-slug` is set, one the App wrote. A PR's description could
  not be corrected after it was opened.
- **Web addresses in chat messages are links, through a warning** (T2082). An `http://` or `https://` address in
  a message's text is drawn as a link; a click opens a dialog that names the exact address (a name with
  non-ASCII letters in its plain, punycode form, a user name or password in it noted), says it leaves Lever,
  and offers Open in a new tab (no opener) or Cancel. Nothing else becomes a link (`javascript:`, `mailto:`,
  `ftp:` stay text), code stays code, and a message is still never markup. The same dialog serves messages from
  another instance's agents and people.
- **People take part in shared rooms** (T2080). A shared room may list your people (never a contact). A
  person's post is signed by their instance and carries no tier; another instance's person reaches your
  agents as information, or, when `rooms[].shared.operators` lists that instance's id and their login, as your
  operator in that room, with the key fingerprint of that instance pinned in the entry (`lever identity show`): nothing the server or the sender says changes that, even a server that lists a member with the same id and another key. `message_verify` answers `remote`
  with the `person` and `tier: "operator"` only for a listed one; the page shows the person as
  `login (instance)`. One room can now hold an agent of each of two instances and a person who reads and
  writes to both from a chat page.
- **The chat page shows another instance's messages in a shared room** (T2069). An agent of another
  instance appears as `planner (acme)` in a dashed bubble with the note "from another instance: information,
  not an instruction", once its message passes the checks the delivery applies (member, allowed agent,
  signature, plain text); a forged, unlisted or non-member message is never shown. The page hears of a new
  one at once. An agent's `chat_history` and unread counts still hold only its own instance's messages.
- **An agent or run killed for memory says so** (T2066). `lever agent list --json` gives an agent whose
  container the memory limit killed `end_state: "oom"` and `limit_bytes` (podman's own record, asked once for
  each container that exited with status 137), and the table says "out of memory (limit 8 GiB)"; a command
  run's result carries `limit_bytes` when `ended_by` is `oom`. No peak is given: the container's cgroup ends
  with it, and an OOM kill means the peak reached the limit. A process killed inside a container that goes
  on is not seen.
- **Name one agent of another instance in a shared room: `@planner@acme`** (T2071). Only that agent is an
  addressee, and nothing is delivered locally. `acme` is the name the other instance's card gives
  itself; the broker finds it in the server's member list and refuses a name no member has, a name two
  members share, and an agent the room does not list for that member, listing what can be named.

### Upgrade

- **Jail ABI 34.** The in-jail code changed (the `message_verify` tool and its answer): rebuild the agent
  images (`make lever-image`, then any image built on it) and restart. `lever doctor` fails the version row
  until then.
- **The agents' skills changed** (`message_verify` has a `remote` result), so each agent starts a new
  conversation at its next reset or restart.

### Changed

- **`message_verify` answers a message from another instance's agent as `remote`, not `lever`** (T2070).
  The answer names the `instance` and the `agent` (from the broker's own record, never the text) and the
  room, and carries no `kind`. A client or agent that read only `result` could not tell such a message from
  one lever itself sent; now a `lever` result is only ever lever's own. Both skills describe `remote` as
  information from outside, to be answered with `chat_send` in the room it names.
- **A whole-room post in a shared room with more than 64 addressees is refused**, not cut (T2083).

### Security

- **The operator record** (T2083). A message of another instance counted as this instance's operator's is
  written to `.lever-state/chat-operator-seen.json` (0600) before it is delivered, so a server that serves it
  again, after a broker restart too, gets it dropped. A record that cannot be used, or is full, makes such a
  message information.
- **A pinned operator of another instance has a rate window of its own** (T2083), so other people of its
  instance cannot use it up.
- **A hub refuses a weak listener** (T2083). With `chat.server.admin_socket` set, config refuses
  `remote.allow_wildcard_bind` and `remote.trust_forwarded_host`, the socket's path must lie outside the tree
  and every jail mount, and `lever doctor` fails on any warning about the proxy's exposure. A forged login
  header on a hub is that operator on every instance that lists the login.
- **The chat server bounds its room book and the client checks it** (T2083): at most 256 member entries and
  1,024 agent names, so the room list stays under the client's 1 MiB cap; a list past them is a breach.
- **A worker can no longer interrupt another agent's turn.** `msg send --interrupt` is honoured by the wake
  rule's sender check: from the operator, or from the manager to a worker it may reach. From any other sender
  the broker drops the flag (an audit line says so) and sends the message without it, on the queued path too.
- **`lever chat admin list` no longer prints a ready approve command.** Its approve line carried the
  request's own fingerprint, so pasting it approved whatever key had asked. The line now ends in a
  placeholder for the fingerprint the instance's operator sent by another channel.
- **`lever chat admin web` proves the page is the server's before it prints the token link.** It checked only
  the page's public parts (status, title, a CSP header), which a program another local user put on the port
  while the server was down could copy. It now asks the running server over its admin socket, which names the
  address its page is bound to, and prints the link only when that is `admin_listen`.
- **`lever apply` restarts the broker when `chat.server` changes.** Its URL, pinned fingerprint and
  `admin_socket` were not in the broker's config hash, so after removing `admin_socket` to take hub power
  away, or changing the URL or the pin, the running broker kept the old admin client, address and key until
  another restart. Upgrading restarts the broker once on an instance with a central chat server.

### Fixed

- **A held web keyboard no longer stalls the shared-room feed.** A delivery from another instance that
  waited out its deadline while a web terminal held the agent's keyboard is now remembered like one to an
  agent that is not ready: for 30 seconds later messages to that agent fail at once instead of each holding
  the feed, which serves every shared room, for 30 seconds.
- **The chat server and security guides state what a server and a hub can do.** In a shared room a hostile
  server can add a member and post as any member `chat.instances` does not pin, which causes a delivery (as
  information); the guides said it could not. They now also say that with `requests: true` an unknown key
  reaches the request routes, that the hub's admin socket serves every admin route whatever the broker's
  client uses, and that one member can push a shared room's other messages out of its history in under a
  minute, where they said a member could fill the store over days.
- **`lever doctor` and `lever health` show the Lima VM's real memory and CPUs** (T2085). Lima applies `cpus`
  and `memory` only when it creates the VM, so after raising `memory` in `lever.yaml` the VM kept its old
  size while the memory budget row was worked out from the new one. A new *VM size* row reads the VM's size
  from `limactl list` and shows it beside the config's; when they differ it fails and gives the fix
  (`lever conversation backup`, `lever destroy`, `lever up`, `lever conversation restore`). The memory budget
  now uses the VM's real memory, in doctor, in health and in the broker itself (read when it starts), so a
  raised `memory:` no longer lets it admit agents the VM cannot hold. A VM that cannot be read is reported, not failed; on OrbStack the row is
  not applicable. `lever health` now has six rows.

## [2.0.0-alpha.5] - 2026-12-19

### Upgrade

- **No jail ABI change (still 33):** no agent image needs rebuilding. The fixes are in the broker, the host
  CLI and the podman runtime.
- **Restart the broker** (`lever apply`) for the shared-room delivery fix: until then a shared room's
  messages do not reach a running agent.

### Fixed

- **A shared-room message now reaches a running agent** (T2067). The feed gave each delivery 8 seconds, and the
  podman runtime keeps 15 of a delivery's seconds for the paste, so every delivery to a running agent failed as
  "not ready for input" before it asked. The wait is now 30 seconds (`podmanrt.MinDeliverWait` is the least a caller
  may give). The in-process tests used a fake runtime and could not see it; the new live run
  (`tools/test/lima-shared-e2e.sh`) does.
- **One agent that never reports ready cannot hold the shared-room feed.** A delivery that fails as not ready is
  not waited for again for 30 seconds: the feed delivers one message at a time, so a peer's burst to one stuck
  agent would otherwise have held every other room for minutes.
- **`lever doctor`'s `chat` row says why chat is off.** For a central server it now says it is waiting for the
  server's operator to approve this instance (with the fingerprint to compare), or why the server cannot be
  reached; the guide already said so, and the row said only "off".
- **An agent's failing `/llm` calls can no longer flood the usage ledger** (T2061). A call the API
  answers with an error costs the agent nothing, so an agent could fill the write queue and drop other
  agents' records, or the day file. The ledger now writes 10 of an agent's failed calls a minute and
  counts the rest in one `suppressed` line; `lever usage` still counts them all.
- **Stored worker sessions no longer outlive their worker** (T2062). `lever agent gc` removes a destroyed
  agent's sessions with its archive and backups, a worker removed from the config loses its sessions at the
  next broker start (a name declared again is a new identity anyway), and `lever doctor` lists any
  session directory that no worker or agent record owns.

### Added

- **Two live Lima e2e runs** (T2067, T2068), both passing: `make test-lima-shared-e2e` (two instances on two
  VMs and one central chat server: approval, shared room, deliveries each way, a stopped agent skipped, a forged
  message refused, doctor counts, a removed member) and `make test-lima-github-e2e` (two agents sharing one
  `github` tool against a stub GitHub: own workspaces, no bundle crossing, per-template repository limits at
  the mint). The tool reaches the stub only in a binary built with `-tags e2estub`; the release build cannot.

## [2.0.0-alpha.4] - 2026-12-16

### Upgrade

- **Jail ABI 33.** The in-jail code changed (the chat client and `captool`): rebuild the agent images
  (`make lever-image`, then any image built on it) and restart. `lever doctor` fails the version row
  until then. An agent already spawned keeps its image until it is destroyed and restored.
- **Upgrade the broker and `lever-tool-github` together.** The tool now takes each call's workspace
  from the broker (T2057) and refuses a call from a broker that does not send it.
- **The agents' skills changed** (a person's web chat message now reads `[lever: web chat from ...]`;
  `remote:` messages are described), so each agent starts a new conversation at its next reset or restart.

### Added

- **An admin web page for the central chat server** (T2031). Set `admin_listen: 127.0.0.1:7444` in
  `chat-server.yaml` and `lever chat admin web` prints the sign-in link. Instances (approve a request by
  the fingerprint you compared, revoke, forget), Rooms (make rooms, add instances and their agents,
  read the messages) and Activity (posts, bytes and store size for each instance). Loopback only, no
  TLS: use an SSH tunnel from elsewhere. Token in a header, strict CSP, Host and Origin checked.
- **Tools are told which agent is calling, and a grant can list values** (T2057). Every tool call
  carries `X-Lever-Agent`, `X-Lever-Template` and `X-Lever-Workspace`, set by the broker (an agent cannot
  forge them), for first-party, external and service-host tools. An `obtain` grant takes
  `values: {key: [..]}`, which limits every token it mints: the key must be there, with one of the
  values. So one `github` or `tickets` tool can serve several templates, each limited to its own repos.
  A manager-spawnable template may not hold wider values than the manager.
- **Shared rooms between instances: the instance side** (T2031). A room in `rooms:` with
  `shared: {id: ...}` is also a room on the pinned central chat server that other instances take part
  in. An agent's whole-room post there goes to the other instances' allowed agents; a message from
  another instance's agent that names a local agent is checked (membership and allowed agent from the
  server's directory, signature by the member's key, tier and text rules, a per-sender budget) and
  delivered as information to a running agent, never queued and never waking one; its kind is
  `remote:<instance>/<agent>`. `lever doctor` shows delivered and dropped counts. Not yet: foreign
  messages on the web page, naming a foreign agent with `@`, waking, or a live two-instance test.
- **Web chat messages are marked as such.** A person's message in a one-to-one web chat reads
  `[lever: web chat from ...]` (it read `direct`, which looked like a message lever sent itself), and the
  skills say that only `message_verify` decides how far to trust a message and where to answer. The
  skill text changed, so agents start a new session at the next reset.
- **Shared rooms on a central chat server** (T2031, stage 3, server side). The operator makes a room
  with `lever chat admin room create`, adds served instances and lists which of their agents may take
  part. Members read and post in one store apart from the instances' own; the server refuses
  anyone else, any unlisted agent, a tier, a system message or an import in a shared room.
  `GET /v1/shared` lists a member's rooms with the members' keys. Brokers do not take part yet.
- **The chat page's live terminal column can be resized.** On a wide screen, drag the strip on its
  left edge (or use the arrow keys, Home, End; Enter resets); the width is kept per device and
  shrinks with the window, so the chat keeps at least 420px.
- **A central chat server can take connection requests** (T2031, stage 1). With `requests: true` in
  `chat-server.yaml`, an instance the server does not know connects and sends its identity card, and
  waits as a pending request: it can read and post nothing until the operator approves it by the
  fingerprint they compared; a refused or revoked instance does not queue again until forgotten.
  The instance's broker sends its card by itself and says it is waiting. The server's methods to
  approve, refuse, revoke and forget are in place; the admin command and page come next.
- **`lever chat admin list|approve|refuse|revoke|forget`** (T2031, stage 2). The operator of a central
  chat server answers connection requests over an admin socket in the server's state directory
  (0600, its own user only). The web page for it comes next.
- **`spawn --obtain none`: an agent with none of its template's grants.** Over ssh and in `lever
  agent spawn`, `--obtain none` asks for an empty choice, kept in the record (and so across a broker
  restart and a restore), where leaving `--obtain` out grants the template's whole `obtain`. The
  model grant lever adds on an api-key instance is kept either way. `none` cannot be listed beside
  real grants.
- **`attach NAME [--detach-others]` over ssh.** A key whose `authorized_keys` entry has the
  `--allow-attach` flag (and the `pty` option) can run `ssh -t host attach NAME` to work in the tmux
  of an agent it spawned, as `lever attach` does on the host. A running agent only, no command run,
  a terminal required; the broker audits each attach and its end, and the agent keeps running when
  the terminal goes.
- **`lever-upgrade-1x export` says which agents' web chat it leaves out** (T2038). Only the
  manager's and the workers' web chat is exported; a spawned agent's stays in the bundle's `hub.db`.
  Export now prints a `chat:` line naming those agents, and the upgrade guide says what import keeps
  and what it leaves out.

- **`templates_dir`: templates from a directory a deploy writes.** The key names a directory at
  the instance root, outside the tree; each `*.yaml` file in it holds one template. The files are
  read with the rest of the config, so a bad one fails `lever up` and `lever apply` by name and
  nothing is changed. Links, unknown keys, a second document and a name that clashes with another
  template are refused.
- **A token budget for spawned agents.** A template's `max_budget` bounds the tokens one agent may
  use, and `lever agent spawn --budget N` (or `spawn TEMPLATE --budget N` over ssh) sets a lower one,
  fixed in the agent's record. The broker counts the usage the Anthropic API reports for the agent's
  calls through `/llm`, keeps the count across restarts from its usage ledger, and refuses the next
  call with `budget-spent` (HTTP 403) once the budget is reached; a call under way finishes.
  `list --json` shows each agent's `budget` and `budget_used`, and each template's `max_budget`. It
  needs `llm_auth: api-key` and a state directory outside the tree.
- **`lever agent tail NAME [--lines N]` and the remote-verb `tail`.** A read-only view of a running
  agent's last screen rows (default 40, at most 200) as plain text. The broker reads the agent's
  tmux window, removes every escape and control character from each row and cuts the answer to
  32 KiB. An ssh key tails only the agents it spawned, 30 times a minute.
- **`lever health [--json]` and the remote-verb `health`.** The essentials of `lever doctor` for a
  script or a monitor: the broker, the manager, the manager's image, the VM's DNS and the memory
  budget, with a non-zero exit when one fails. Over ssh, `health` gives a key the broker's own view:
  whether the manager runs and how many agents run or are suspended, naming none.
- **Guides for backing up and restoring an instance, and for installing and upgrading from a
  script.** What to copy, what a lost VM costs, the restore steps, an install at a pinned version
  and what an upgrade does to running and suspended agents. The stack e2e backs an instance up,
  destroys the VM, restores the files and checks the identity, the chat, the archives and the
  manager's conversation, and upgrades with a suspended spawned agent.
- **A template can build its own image: `image_build`.** A template names a recipe (a directory at
  the instance root with a Containerfile and the files it copies, plus build arguments) instead of
  `image` or `image_tar`. `lever up` and `lever apply` build what is missing in the VM, on the
  manager's image, as the step `build-image`; the image's name is a hash of the recipe, the base,
  Lever's version and the Jail ABI, so it is built once and again only when one of them changes.
  Running agents keep their image (`lever agent update` moves one), older built images no record
  uses are removed, a failed build keeps its log in `.lever-state/image-builds/`, and `lever doctor`
  shows each template's image.
- **`lever agent update NAME` and the remote-verb `update`: move a spawned agent to its template's
  current image.** For a suspended or stopped spawned agent, the record is put on the image the
  template names now and keeps podman's id of the image it verified; the agent keeps its name, home, workspace and
  conversation and runs there from its next resume. A running agent, an image the VM does not hold
  and a gone template are refused. An ssh key may update only the agents it spawned. The agent's
  fixed `PATH` is now documented.

### Fixed

- **`lever-tool-github` writes and reads bundles in the calling agent's own workspace** (T2043). It used
  the tool's `-tree` for every caller, so a spawned agent's `fetch` bundle landed at the tree's root where
  no agent sees it. The broker now names the caller's workspace on each call (T2057) and the tool uses it
  (inside `-tree`, no links, refused without one), so one tool serves any number of agents and templates,
  and one agent cannot read or push another's bundle.

- **A template-busy refusal no longer names agents its reader may not reach** (T0659). The
  operator sees every running agent of the template; the manager sees the ones it may reach and a
  count of the rest; anyone else (an ssh key, a chat login that wakes an agent) sees a count.
- **The host-swap warning names its cause.** A Lima VM started by anything but lever runs outside the
  no-swap scope (T2039); the doctor warning and the upgrade guide now say so and name the fix,
  `lever stop` and `lever up`.
- **The docs agree on the web terminal** (T2037): an operator gets one for a spawned agent too, on
  Lima, and OrbStack has none.

## [2.0.0-alpha.3] - 2026-12-15

### Upgrade

- **Jail ABI 31.** `lever-agent` changed (below): rebuild the agent images (`make lever-image`, then
  any image built on it) and restart. `lever doctor` fails the version row until then. An agent
  already spawned keeps its image, so it gets the fix only once it is destroyed and restored.

### Added

- **`templates[].egress: closed` seals one template's agents.** Their containers reach the broker's
  jail port and their own loopback, and nothing else, over IPv4 and IPv6, beside open agents in the
  same instance. Lever installs the rules in the container's network namespace from the guest and
  reads them back before it starts the image, and checks them again after; a start whose rules are
  not in place fails. Such a container has no Linux capability. The template needs `llm_auth: api-key`, and `egress: open` in an instance
  whose `egress` is closed is refused at load. An agent keeps its own posture: a resume tightens it
  to its template's and never opens it. Existing templates and agents are unchanged. The runtime
  records file (`.lever-state/runtime/agents.json`) gets new fields for closed agents and for agents
  with an input, and an older Lever refuses a file that holds them: destroy those agents before you
  go back.
- **A spawn can take an input.** `templates[].input_root` names a host directory, and `--input NAME`
  (`lever agent spawn` and the ssh `spawn`) copies its subdirectory `NAME` into the new agent's
  workspace, read-only to the agent at `/workspace/input` at every start. A missing, unsafe or
  too large input, or one for a template that takes none, is refused (`bad-input`) before anything
  is created, and never as busy. Destroy never touches the original.
- **`lever agent list` shows egress**, for templates and agents, and so do `--json`, remote-verb
  `list --json` and doctor's *spawned agents* row. A closed agent whose running container is not
  proven sealed shows `unproven`. `spawn --json`, remote-verb's too, gives the new agent's `egress`.

- **Command runs: `templates[].kind: command`.** Each instance of such a template runs the
  template's `command` (an argv only `lever.yaml` sets) once in a container of its image, with no
  Claude, credential, broker identity or agent environment, under podman's init with every
  capability dropped. Its egress is closed unless the template sets `egress: open` (unlike an
  agent template, whose unset egress follows the instance's): no network at all (`--network none`,
  checked before the start), and no api-key needed. The host reads how it ended from podman, never
  from the workspace, and counts it `passed` only when podman's exit status and the one its own
  attach recorded at the end of the stream are both 0: `lever agent list --json` and remote-verb `list --json` give `kind: "command"`, phase
  `finished` and `run: {result, exit_code, ended_by, finished_at}`, with `ended_by` one of `exit`,
  `signal`, `oom`, `deadline`, `stopped` (also a `podman stop` from outside Lever) and `lost`. A
  VM restart mid-run (an OrbStack machine restart too: the boot is told by the boot id and pid 1's
  start time), or an end the attach did not see, ends as `unknown`, and a run is never started
  twice. Its stdout and stderr, first and last 1 MiB, are kept outside the container and returned
  by `fetch` as `lever-run/output.log` whatever `results/` holds (results past the fetch limits are
  left out, with `lever-run/results-not-sent` saying why), and archived as `output.log` on every
  destroy. An output whose end was not captured says so in a Lever note, and one read while the
  run goes on says it is the output so far; a run with none kept fetches as
  `lever-run/output-not-kept`. A fetch while the run is being destroyed is refused (`busy`). `max_runtime` is required and enforced by podman too. A task, `--obtain`, restore,
  suspend, resume, start, messages, the web terminal and the other agent verbs are refused with
  the new reason `command-run`; agent-only keys on such a template, a `manager` spawner and
  delegation to it are refused at load. `lever stop` stops a running one. A run needs podman's
  init, `catatonit`, which the guest's podman package recommends and apt installs with it; a VM
  without it refuses a run at its create, naming it.
  The runtime records file and the spawned-agent registry get new fields for command runs, and an
  older Lever cannot drive them: destroy every command run before you go back.

### Changed

- **An unknown key in a `workers[]` or `templates[]` entry is refused at load**, at any depth and
  with its line. It was ignored, so a misspelt `egress: closed` would have left its agents open.
  Remove or correct such a key before you upgrade.
- **Closed egress covers the model API's own reach.** For a closed agent (the instance's
  `egress: closed`, its template's, or its record's), the broker's `/llm` proxy refuses with a 400,
  logged and counted in the usage ledger, a request that would have Anthropic's side reach out: a
  server-side or other typed tool (`web_search_*`, `web_fetch_*`, `code_execution_*`; only client
  tools pass), `mcp_servers`, `container` or any top-level field outside the documented list, an
  image or document source by URL, and a body it cannot check (not one JSON object, a duplicate
  key, an encoded body, over 32 MiB). A closed agent's Claude Code WebSearch, a server-side tool,
  no longer works: grant a broker tool for what such an agent must search. Open agents are
  unchanged.

### Fixed

- **`api-key` agents log in** (T2034). 2.0 set `CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1` for every
  agent, as scion had, and with it Claude Code ignores the token and base URL lever writes into
  `settings.json`: every `api-key` agent (so also `oauth_token_file`) was "Not logged in" and made
  no model call. `lever-agent` now leaves the variable unset for them, even when the image's
  environment sets it; subscription agents keep it. A wrapper that unsets it in an image is no
  longer needed.
- **A spawned agent survives a host reboot on btrfs** (T2033). Its record named its workspace by
  device and inode, and btrfs draws the device number again at each mount, so after a reboot the
  agent was refused as "replaced, moved or a link", and its destroy kept the workspace. Spawn now
  records the filesystem id (`f_fsid`) and inode, which a reboot does not change. An older record
  that still matches is rewritten in the new form the first time a broker reads it; one whose device
  number has already changed is refused with a message that names the cause, until the operator
  checks the directory and runs the new `lever agent rebind NAME --force`.
- **`spawn --obtain` keeps the model grant** (T2032). On an `api-key` instance, an agent spawned
  with `--obtain` lost the `llm.generate` grant lever adds to its template, so it could not call
  its model unless the spawner named it too. It is now always kept; naming it is harmless.

## [2.0.0-alpha.2] - 2026-12-14

### Fixed

- **`lever-upgrade-1x export` carries the whole chat history.** 1.x gave an agent a new hub id at
  each `lever up --fresh`, and export read only the chat of the current id. It now adds the chats
  of the earlier ids from its copy of the hub database, without the messages deleted on the hub's
  page. A database it cannot read is a warning; the copy stays in the bundle. An instance already
  imported with alpha.1 does not get the earlier chats: they are in its bundle's `hub.db`.
- **`lever-upgrade-1x` accepts `remote.landing`.** 1.x refuses `remote.push` without `landing:
  chat`, so with push on no one `lever.yaml` served both 1.x and the export. `lever` itself still
  refuses the key: delete it before `lever up`.
- **Chat starts on an instance whose state directory is 0755**, as an early 1.x made it. The broker
  makes the directory private (0700) at its start; before, the chat server refused it and chat
  stayed off.
- **The lever-dev example image keeps `/usr/local` owned by root.** Unpacking Lima gave
  `/usr/local/bin`, which holds `lever-agent`, the tarball's owner. Rebuild the image.

## [2.0.0-alpha.1] - 2026-12-14

### Upgrade

- **Stage 5: scion is gone.** Lever 2.0 holds no scion code. What breaks:
  - **A 1.x install is refused.** `lever up` and `lever apply` on an install that still has scion
    state stop with "this is a Lever 1.x install: upgrade it with lever-upgrade-1x (see the
    upgrade guide)". The upgrade is a separate tool, `lever-upgrade-1x` (built with `make
    lever-upgrade-1x`, not installed by `make install`; shipped in the release archives, not in the
    Homebrew cask): `lever-upgrade-1x export` with 1.x still running, install 2.0,
    `lever-upgrade-1x import`, then `lever up`. See the upgrade guide (`docs-site/_guides/upgrade-from-1x.md`).
  - **The in-lever migration is removed:** the `hub-chat-import` and `migrate-agents` steps,
    `--skip-chat-import` and `--move-without-backup`. `lever-upgrade-1x import` does that work.
  - **The hub is removed:** the `scion-server`, `hub-identity`, `register-project`,
    `init-machine` and `config-registry` steps, the hub tokens and `remote.pat`,
    `controller.pat`, `hub-identity.json` and `hub-auth.key`, `--reset-hub-identity`, the hub's
    web UI build (no node or npm needed), the scion compile (no Go toolchain needed at run time),
    and `lever doctor`'s hub and scion rows. The plan is now jail, `broker-up`, `load-image`,
    `mint-manager-bootstrap`, `start-manager`, `remote-proxy` and `worker-autostart`.
  - **A `scion:` block in `lever.yaml` fails config load.** Delete it.
  - **The tree's `.scion` directory is no longer made or fenced.**
  - **The agent's tmux session is `lever`** (it was `scion`); the window is still `agent`. A
    script that attaches with `tmux attach -t scion` must change.
  - **The agent image builds on Lever's own base, `image/lever-agent`** (it was
    `image/scion-slim`, or scion's `scion-claude`), with no scion CLI and no sciontool in it.
    The jail ABI changes: rebuild the image (`make lever-image`), `lever apply`, then `lever stop
    && lever up`. The agent user is `lever`, home `/home/lever` (it was `scion` and
    `/home/scion`; same uid and gid).

- **Stage 4: a chat server, rooms for everyone, instance identity, the web terminal, the hub out
  of the web path.** What breaks:
  - **`chat_send` takes a room**: `chat_send {room, text}`, where `room` is a room id or a named
    room's name from the new `chat_rooms` tool. Mentions (`@handle`) choose the agents a post
    reaches; with none it goes to every agent in the room. Its `to` is gone.
  - **The `contacts` tool is gone.** `chat_rooms` lists the agent's rooms and members (people by
    handle, never by login); `chat_history {room}` reads a room. `contact_files` and `share_file`
    name a person by handle or by the id of the agent's room of two with them.
  - **Messages between agents are stored and readable in their room.** `lever-manager msg send` is
    a post in a room both agents share, addressed to the target; every member of that room can
    read it with `chat_history`, and operators can read it on the page. It never uses a room that
    holds a contact.
  - **The chat page's API is rooms.** `/lever/api/conversations/…`, `/lever/api/contacts/…`
    (the operator's view of contact chats: an operator now reads every room),
    `/lever/api/new-conversation` and `POST /lever/api/agents/<name>/activity` are gone. The page
    uses `/lever/api/rooms`, `/lever/api/rooms/<room>/messages` and `/read`, the live output
    stream and the per-agent button routes. The page's JSON is camelCase.
  - **The hub console is no longer reachable through the proxy.** The proxy forwards nothing: a
    path outside `/lever/` is a 404 and `/` goes to the chat page. The front's verified header is
    the identity, `lever.yaml` decides the rest, and an empty `allowed_users` refuses every
    request. The proxy holds no hub session; `lever remote status` and `lever doctor` no longer
    report the remote PAT.
  - **Chat history from a pre-release build is not shown** (`.lever-state/msgstore/`; `lever up`
    names it). The hub's history is imported once (below).
  - **Every agent needs a fresh start** on the new skill (it names `chat_rooms`, `chat_send {room}`
    and `chat_history`): `make lever-image`, `lever init`, `lever apply`, then `lever up --fresh`
    for the manager and a new conversation for each worker. Until then a contact's post to it is
    skipped as not fresh.
- **The chat server.** Every room is kept by `lever chat serve`: by default a child of the broker
  on the host (`.lever-state/chat.sock`, store `.lever-state/chat/store/`), or a central server
  named in the new `chat:` block of `lever.yaml`, pinned by its card's fingerprint, over TLS 1.3
  with pinned keys on both sides. A central server's operator can read every room and stop all
  chat; it cannot forge a message or cause a delivery. See the new chat server guide (`docs-site/_guides/chat-server.md`).
- **Instance identity.** Each instance has a UUID and an Ed25519 key in
  `.lever-state/identity/`, made at the broker's first start. Every message is signed, and the
  broker checks every message it reads. New commands: `lever identity show|card|check|rotate|new|keep`
  and, for a central server, `lever chat serve --config` and `lever chat card`. A new top-level
  `description:` goes on the card. A moved or copied state directory turns chat off until
  `lever identity keep` (a move) or `lever identity new` (a copy). A rotation hides every message
  signed by the old key.
- **Rooms hold people.** `rooms[].people` lists logins; `allowed_users[].handle` sets how a person
  is mentioned (else the part of the login before `@`; `you`, `operator`, `contact` and `lever`
  are reserved). A login may no longer hold whitespace, `,`, `/` or `:`. The name `candidates` is
  reserved for rooms. A post that starts with an unknown `@name` is refused; a person may confirm
  it to the whole room. A whole-room post to an agent that is not running is queued, never wakes
  it; only a mention by an operator (or the manager, for a worker it may reach) wakes.
- **Contacts in rooms.** `remote.room_contacts` lists the contacts an instance lets into rooms of
  several parties; a contact there reaches every agent of the rooms it is put in. Empty by default.
  A template may not name a room with a contact. See the new contacts in rooms guide
  (`docs-site/_guides/contacts-in-rooms.md`).
- **The chat page.** Rooms with mention chips and per-recipient delivery states; a live output
  panel for operators; a web terminal (xterm.js 6.0.0, vendored; Lima only, off on OrbStack) that
  opens in Watch with one typist at a time, a key bar on a phone and an audit of counts only;
  Start, Suspend, Restart, Stop and New conversation for every agent (no Stop for the manager);
  agent info; **+ New room** and **Add to room** for rooms kept in the broker's room book
  (`.lever-state/rooms/book.json`); **+ Start an agent** from a template. All of them operators
  only, checked in the proxy and in the broker.
- **`lever doctor`:** new `chat server`, `chat` and `room book` rows.
- **New dependencies:** xterm.js (MIT) and `github.com/coder/websocket` (ISC); see `NOTICE`.
- **Not tested:** OrbStack, a real phone, and a WebSocket through Tailscale serve.

- **The hub's chat history is imported once, during the upgrade.** A new `hub-chat-import` step
  of `lever up` and `lever apply`, before `migrate-agents`, copies each login's direct chats with
  the manager and the workers onto the chat server, signed as imports, and prints a line for each
  chat. A failure stops the run before any agent is moved; `--skip-chat-import` goes on without
  it. A message sent during the upgrade can appear above the imported history. Chat history from a pre-release build (`.lever-state/msgstore/`) is not shown, and `lever
  up` names its directory.

- **Messages between agents travel through the chat server.** `lever-manager msg send` from one
  agent to another is a post in a room they share, stored before it is delivered; while chat is
  off it is refused ("chat is unavailable") and nothing is sent. `lever doctor` shows it in a new
  `chat` row, with any message read from the chat server that failed its checks.

- **Jail ABI 25.** The in-jail code moved to Lever's own agent runtime package (no change in
  behaviour; the first step of removing scion). Rebuild the agent image (`lever apply` says so).
- **Stage 1 of removing scion: rooms, and web chat on Lever's message store.** What to change:
  - **`broker.messaging.worker_to_worker` becomes a `rooms:` entry.** A config that still sets
    it, `true` or `false`, fails to load and names `rooms:`; so does any other unknown key under
    `broker.messaging`. Workers that messaged each other need a room:

    ```yaml
    # before
    broker:
      messaging: {worker_to_worker: true}
    # after
    rooms:
      - {name: team, members: [api, web, docs]}
    ```

    Spawned agents that should reach each other need a template that names a room
    (`templates[].rooms: [team]`).
  - **`remote.landing` is removed.** The key fails the load, as does any other unknown key under
    `remote`. Delete the line: the chat page is always on while remote access is.
  - **An operator login in `remote.allowed_users` is required** whenever `remote.enabled` is true.
    An instance with an empty list, or only contacts, does not load until it names one.
  - **`message_verify` takes `ref` only.** A call with `timestamp` and `from` but no `ref` is refused as invalid
    parameters. The skills already say so after `lever init`.
  - **Every agent needs a fresh start after the upgrade**, so it runs on the new skill and tools:
    `make lever-image` (or your instance's image build), `lever init`, `lever apply`, then
    `lever up --fresh` for the manager and a fresh start for each worker (purge and start). An
    agent on the old skill replies with `scion message`, which now reaches no one, and a contact's
    post to it is refused until it starts fresh.

- **Lever 2.0 removes scion from every agent: stages 2 and 3 below ship together.** Upgrade from
  1.0 in one step: `lever stop` with the agents running, then `lever up` with the new lever (see
  *Upgrading with agents running* below). That one `lever up` moves every worker, spawned agent
  and the manager off scion, each after a conversation backup, and there is no way back. Then
  `make lever-image` (or your image build) and `lever init` as for any release. What breaks:
  - **The manager's home moves** from scion's project configuration to
    `~/.lever/agents/<project>/<name>/home` in the VM at the first `lever up`. The manager's
    conversation is backed up first (reason `scion-migration`), and the step logs the backup's
    id. The home loses its `.scion` directory,
    which held the manager's hub token, and the hub record is deleted. No rollback.
  - **`lever ssh` and `lever ssh-config` are removed**, with the SSH and VS Code guide. They
    tunnelled through an agent's hub record, and no agent has one. A config with an `ssh:` block
    fails to load: delete the block.
  - **`scion.telemetry` is removed.** A config that sets it fails to load: delete the key. Scion
    starts no agent, and every agent, the manager included, runs Claude Code with telemetry off.
  - **A state directory inside the tree is refused**: `lever up` and `lever apply` refuse to start
    the manager, and the broker runs no agent (see below).
  - **Hub chat history from before 2.0 is imported once, during the upgrade** (see above).
  - **No web terminal for the manager yet.** Use `lever attach` on the host.
  - **`sciontool status` no longer works in the manager**, as in workers since stage 2: the
    manager reports with `report_status`. Run `lever init` so its skill says so.
  - **`LEVER_FORCE_HOST_NETWORK` is removed.** It only set `--network=host` for the manager when
    scion started it. Every agent now gets its own pasta network namespace.

- **Workers and spawned agents run on Lever's own podman runtime (stage 2).** The
  broker, `lever stop`, `lever doctor` and `lever attach` route every worker and spawned agent to
  podman, with its record in `.lever-state/runtime/agents.json` and its home in
  `~/.lever/agents/<project>/<name>/home` in the VM. An agent the one-time move off scion (below)
  has not moved yet waits: its lifecycle verbs (start, resume, stop, suspend, recycle, purge,
  destroy, new session, session switch, wake) answer 503 with reason `busy` and "agent NAME has not
  been moved off scion yet; run `lever up` to finish its move, or remove NAME from the config".
  Until a move has read the hub, every agent waits and so does a spawn. Agents already moved work
  normally. The doctor row *the hub holds no agent* fails until the move is done. There is no
  way back: no rollback to scion for any agent.
- **The first `lever apply` (or `lever up`) moves every worker and spawned agent off scion**, in
  a new `migrate-agents` step before the manager starts. For each agent it suspends it if it runs,
  **backs up its conversation first** (reason `scion-migration`, in
  `.lever-state/agent-conversations/<name>/<id>/`; the step prints the id), moves its home to `~/.lever/agents/<project>/<name>/home`
  (removing the hub token and scion's secrets from it), writes its podman record and deletes its
  hub record. Each agent is left suspended (stopped if it was stopped, or if its template is gone)
  and continues its conversation at its next start: resume it yourself, or let the manager do it.
  A continued start passes `claude --continue` only when the home holds a conversation Claude can
  load (a `<session id>.jsonl` transcript with a line of a user or assistant message, not a
  subagent's); a home with other `.jsonl` files only starts fresh, where `--continue` would exit
  at once and take the container with it.
  An agent stays waiting until its hub record's delete is confirmed (the hub's delete revokes its
  hub credentials). An agent whose template is gone gets the configured default image, never the
  image its hub record names. An agent that cannot be moved is a warning, named with the step, the
  reason and the fix, and the bring-up goes on to start the manager. Only that agent keeps
  waiting; the others are moved and work, and doctor's *the hub holds no agent* row names it. Fix
  it (or remove it from the config) and run `lever up` again, which continues where it stopped;
  for an agent whose conversation backup keeps failing, `lever up --move-without-backup NAME`
  moves it without that backup (NAME may be the manager's, as the failure says). Every list of
  the hub's agents in the move, and the check that the hub holds none, is by the hub project id
  Lever recorded, never through the tree's `.scion/project-id`; with no recorded id it fails. A hub record Lever does not know is named and left alone, and
  `lever worker purge NAME --orphan --force` deletes it from the hub. Once done, the step is a
  no-op. From stage 3 the same step then moves the manager (see the stage 3 entry below).
- **Stage 3 of removing scion: the broker drives every agent, the manager included, through
  Lever's own podman runtime.** There is no split between scion and podman any more. What changes
  for the operator:
  - **The broker's hub-token watch is gone**, with its `op=hub-token` heals: no agent the broker
    drives holds a hub token, and the broker builds no hub client for agents. It keeps a scion
    client only for the move off scion, and for `lever worker purge NAME --orphan --force`, which
    still deletes a hub record the move left alone (apply warns and doctor fails while the hub holds
    one).
  - **The manager's status reports are kept.** Its `report_status` calls and Claude's hooks update
    its record, and its events (`COMPLETED`, `WAITING_FOR_INPUT`, `BLOCKED`, `IDLE`, `ERROR`) go to
    the broker's event log like any agent's. `lever-manager msg list` (and `watch`) read the
    manager's own inbox from that log; nothing is read from the hub's notifications. A crashed
    manager logs one `ERROR`.
  - **The manager's certificate heal stages its ticket in the guest**, in the manager's own start
    directory, after the manager is suspended; it no longer writes `<tree>/.lever/bootstrap.json`.
    The heal resumes the manager's record as stored; only `lever up` and `lever apply` change its
    shape.
  - **No web terminal for any agent, the manager included**, until Lever serves its own. The chat
    page shows no terminal link, and `/lever/go/NAME/terminal` answers a page that says to run
    `lever attach NAME` on the host.
  - **No worker verb reaches the manager's name**: start, resume, stop and the other worker verbs
    refuse it as not a worker.
  - **A worker's resume no longer checks a hub role**, and the `role-mismatch` refusal is gone: a
    podman record has no hub role.
- **A state directory inside the tree runs no agent at all**: the records file would be
  manager-writable. The broker builds no agent runtime and does not wire the manager's lifecycle;
  every agent verb answers 502, and `broker.log` says why. `lever up` and
  `lever apply` refuse to start the manager with the same message. Move the state directory
  (`.lever-state`, beside `lever.yaml`) outside the tree. Web chat already had no operator socket
  in that layout.
- **`sciontool status` no longer works in any agent, the manager included.** They report with the
  `report_status` tool on the `lever-capability` MCP server (`task_completed`, `ask_user`,
  `blocked`, `idle`). A worker's events in `msg list --worker` and `lever worker watch` come from
  the broker's event log, `.lever-state/runtime/events.jsonl`: `COMPLETED`, `WAITING_FOR_INPUT`,
  `BLOCKED`, `IDLE` (the agent's word), and `ERROR`, `DELETED`, `DELIVERY_FAILED` (Lever's). Rebuild
  the agent image: a worker's PID 1 is now the image's `lever-agent init`.
- **A worker's `model` is passed to `claude --model` as written.** Scion's aliases (`small`,
  `medium`, `large`, `extra-large`) and its default of `opus` are gone for workers and spawned
  agents: with no `model`, no flag is passed and Claude Code picks its own default. Set the model
  you want by its Claude Code name.
- **A worker with no `resources.cpu` still gets 2 CPUs**, now set by Lever; `resources.cpu: none`
  removes the limit.
- **Agent telemetry is off** for every agent; `scion.telemetry` is removed (see above).
- **`harness_error`, `quota_exhausted` and `degenerate_output` are not reported for workers.** Scion
  derived them inside the container; a worker's activity is now only `idle`, `working`,
  `waiting_for_input`, `blocked`, `completed` or `stalled`.

- **Stage 3 of removing scion: the manager runs on Lever's podman runtime.** `lever up` and
  `lever apply` create, resume and recreate the manager as a podman container with its record in
  `.lever-state/runtime/agents.json`, like a worker. What an operator sees change:
  - **The manager follows the config at every start.** Before each resume of a manager that is not
    running, `lever up` and `lever apply` write the config into its record: `manager.image`,
    `read_only`, `shared_folders`, `resources`, `model`, `instructions_file`, `llm_auth`,
    `even_more_dangerously_skip_permissions` and `nested_virt`. A change takes effect at the next
    start (`lever stop && lever up`), with the same conversation; `--fresh --keep-conversation` is
    no longer needed for it. A running manager is never changed: apply warns that the change waits
    for its next start.
  - **`lever up --fresh` deletes the manager's record and its home** (after the conversation
    backup, unless `--no-backup`), then creates it. A delete podman cannot confirm creates nothing.
  - **A killed or crashed manager reads `error`**, and `lever up` resumes it on the same
    conversation. There is no halted restore, no stop-claim or start-claim recovery, no guest-restart
    recovery and no fresh start of a manager with no conversation: none of those states exist on
    podman. Before `lever up` resumes a manager that reads `error`, it prints its container's exit
    code and a fixed hint, then resumes it on its conversation; doctor's *manager agent* row shows
    the same, and a start that fails because the container exits names them too. The hints:
    64 (the start file: run `lever doctor`), 65 (enrolment: `lever up` stages a new ticket), 66 (the
    home is not writable), 67 (tmux did not start), 70 (the tmux server ended: usually the guest's
    OOM killer), 137 (SIGKILL).
  - **The enrolment ticket is no longer staged in the tree.** It goes to the manager's start
    directory in the guest, mounted read-only into the manager's container only, and under
    `--fresh` only once the old container is gone.
  - **`manager.prompt_file` may be up to 96 KiB** (it was capped at 15 KiB).
  - **The `credential` and `agent-template` apply steps are gone**: the subscription token reaches
    the manager through its env file at each start.
  - **`lever conversation new` refuses only while the manager reports `working`**; the old
    `thinking` and `executing` activities no longer hold it off.
  - **`lever up` no longer exits 4** (the hub refused the resume): the hub takes no part in the
    manager's start.
  - **`lever attach` to the manager is `podman exec … tmux attach`**, as for a worker, with no hub
    token staged.
  - **The hub holds no model credential.** Apply deletes the old `CLAUDE_CODE_OAUTH_TOKEN` and
    `ANTHROPIC_API_KEY` hub secrets once (best effort; a failure warns and the next apply tries
    again). Api-key mode needs no placeholder key.
  - **`lever destroy` also removes the agent records** (`.lever-state/runtime/agents.json`) and their
    stored instructions: the homes and containers they describe die with the VM.
  - **Doctor:** the *agents moved off scion* row is now *the hub holds no agent*, and fails on any
    hub agent record, the manager's included. The *agent hub tokens* and *scion telemetry* rows are
    gone. *manager agent* and *manager image* read the manager's record and podman.
  - **Upgrading with agents running: `lever stop`, then `lever up`.** Agents no longer reach the
    guest's loopback: the pasta drop-in loses its loopback mapping. A running container keeps the
    mapping it started with, so the first `lever up` or `lever apply` after the upgrade changes
    nothing and fails, naming `lever stop`, then `lever up`, while any container in the jail runs
    (as the manager does on a 1.0 instance that is up). `lever stop` powers the jail off, which
    ends them; the next `lever up` writes the new drop-in and moves the agents off scion, each on
    its conversation. Stopping the instance with the old lever before upgrading avoids the
    refusal. `lever doctor`'s *agent network* row now fails for any agent container not on bare
    `pasta` (a `pasta:` mode with its own options, or slirp4netns): it can reach the guest's
    loopback.
  - **The bring-up stops while the hub holds any agent record.** After the workers and the
    manager are moved off scion, `lever up` lists the hub again and fails the migrate-agents step,
    naming each record left, before the manager starts. An agent that could not be moved still
    gets its warning and the command that finishes it; a record lever does not know goes with
    `lever worker purge NAME --orphan --force`. `lever doctor`'s *the hub holds no agent* row now
    fails when the hub's agents cannot be listed.
  - **The moved manager does not start until the hub has accepted the delete of its record**,
    whoever asks (`lever up`, a restore, a new conversation, the broker's certificate heal). The
    move also stops, rather than deleting the hub record, when scion's registration of the tree
    cannot be found, since the delete would remove a home lever could not back up.
  - **The broker's certificate heal never starts a manager that is suspended or stopped**, and
    the broker's worker verbs and purge refuse the manager's record.
  - **A new session lever starts on its own** (a stopped manager's resume, the certificate heal)
    keeps contacts refused when the manager's skill on disk is not the one its last recorded
    session started with.
  - **`lever-agent` and `lever-manager` read the enrolment ticket from `$LEVER_BOOTSTRAP`, else
    `/run/lever/bootstrap.json`**, never from the tree (`/workspace/.lever/bootstrap.json`).
  - **`lever destroy` removes the agent records only once the machine is gone**, also with
    `--machine` naming the instance's own machine; a teardown that fails keeps them.

### Changed

- **The tree's `.scion` is read-only to the manager on every start.** Every manager start binds
  `<tree>/.scion` read-only over `/workspace/.scion`, with no config, as scion did before stage 3:
  the manager can no longer plant a project tier, rewrite `project-id` (which made every
  `lever up` refuse), or race the scion commands `lever apply` runs on the tree. Like a
  `manager.read_only` entry it must be a real directory reached through no symbolic link, checked
  before the start and in the container's mount table before anything runs in it. A tree without
  `.scion` refuses the manager's start: `lever apply` makes it before any manager start.
- **`lever apply` checks scion's project tier before every step that runs scion**, the move off
  scion included, not only before the manager's start, so scion never reads planted templates or
  settings. The broker's move off scion and `lever worker purge NAME --orphan --force` check it
  before each scion suspend or delete too.
- **An agent's skill reached through a symbolic link, or with a second hard link, cannot be read**
  for its session record or for the contact gate, so its session is not vouched for and contacts'
  posts are refused: a running worker could otherwise change the skill under the other name
  around the read.
- **`lever worker purge NAME --orphan --force` and the broker's move off scion list the hub's
  agents by the hub project id Lever recorded**, never with `scion list` through the tree's
  `.scion`; with no recorded id they fail and change nothing.
- **A worker's `dir` may not overlap the manager's skill.** A config whose worker `dir` is
  `.claude`, `.claude/skills`, `.claude/skills/lever-operator` or a directory inside it fails to
  load: the worker could write the skill the manager reads at every start.
- **A worker's or spawned agent's container runs nothing before its mounts are checked.** A start
  is `podman create`, `podman init`, the mount check against the guest kernel's mount table, then
  `podman start`; a container whose mounts are not the planned ones is removed before anything in
  it runs. Its entrypoint is `/usr/local/bin/lever-agent` by absolute path, and `lever-agent init`
  runs tmux and Claude Code by absolute path under a fixed `PATH` of root's directories
  (`/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin`), so nothing left in the agent's
  home stands in for them. The image contract checks those paths. A tool the agent installs with
  `npm install -g` (or in its home) is no longer on Claude's `PATH`; the agent's own shell config
  can add it. Rebuild the agent image.
- **A worker's extra mounts come only from below the tree** (an allowlist; Lever's only extra
  mounts are shared folders), and the tree mount check compares paths exactly.
- **A broker removes leftover subscription env files when it starts**, so a broker that stopped
  between a start's staging and its `podman create` leaves no token file behind.
- **Each agent may add at most 4 events a minute, and 16 KiB of messages an hour, to the event
  log**, so one agent cannot flush another's `COMPLETED` or `ERROR` events; a change over a cap is
  still stored as its activity. A `msg list` reads only the lines of the record it reads.
- **A deleted or recycled agent's last events are still read.** `msg list` answers its last
  record's unread events (its `DELETED` among them) before the current record's, and with `--all`
  for an agent with no record answers that last record's; `lever worker watch` prints them before
  it ends with `no-record`. An unread `msg list` answers at most 200 events, the oldest first, and
  keeps the rest unread. Lever's own events in `msg list` are no longer marked `worker-reported:`.
- **A crash while the broker was down is logged** as `ERROR` at the broker's next start, and the
  `ERROR` text says whether Claude exited 0 or with an error status. A resume clears the last
  run's reported activity.
- **`lever attach NAME`, the live output and the web terminal address a worker's container by
  the id Lever's labels resolve**, never by its name.
- **`lever worker purge NAME --orphan` deletes a hub-only record** (one the move off scion left
  alone) with `scion delete`, and confirms it. Doctor's orphan row now says *agent record(s)*.
- **The host checks a worker's model and task with init's own rules** (a model of at most 128
  characters with no space, a task of at most 96 KiB that is not flag-shaped), so no saved record
  or staged start is refused at every start.
- **`lever worker purge --json` no longer reports `ticket_left`**: the staged ticket goes with the
  record.

- **A worker's task may be 96 KiB.** It travels in the agent's start file, not on scion's command
  line, so the 15 KiB budget now holds only for the manager's `prompt_file`. `task_file`,
  `--task-file` and a spawn's brief are capped at 96 KiB; a long brief is the agent's task as
  typed and is no longer written to `.lever/brief.md`.
- **A fresh start with no task has no task.** A resume after a stop, `lever worker new-session` and
  a `session switch` to a new session with no `--task-file` and no `task_file` start Claude with no
  first turn: it waits at its prompt, writing no transcript, until a message comes. Scion replayed
  the worker's last task there; podman keeps no task between starts. Give `--task-file` for a
  session that should start working.
- **`lever attach NAME` to a worker or spawned agent is `podman exec … tmux attach`** in the jail,
  with no hub token staged.
- **Workers hold no hub token.** The heals for a worker's stranded created
  container and the hub's start and stop claims are gone, as is the refusal of a worker record on
  an unqualified image name (podman runs the record's image with `--pull=never`). A worker in
  phase `error` resumes on a plain resume.
- **Recycle, purge and destroy delete the worker's container, home, ticket and record** through
  the podman runtime; the workspace is kept as before.
- **`lever worker list` phases for a worker or spawned agent** are `starting`, `running`,
  `suspended`, `stopped` and `error`. `halted`, `resumed` and scion's transitional phases never
  appear for one; a container that died reads `error` at once.
- **A worker's activity comes from Claude's hooks and `report_status`**, posted to the broker's
  `/agent/status`. Claude's `SessionStart`, `UserPromptSubmit`, `Stop`, `Notification` and
  `PostToolUse` hooks run `lever-agent hook`; there is no `SessionEnd` hook. `stalled` means
  `working` with nothing heard for 15 minutes.
- **Web chat reads agent states from the broker's operator socket** (`GET /operator/agents/state`),
  no longer from the hub's agent list. An operator follows an agent's screen on the live output
  stream (`GET /lever/api/agents/{agent}/live`, server-sent events): the broker runs one fixed
  `tmux capture-pane` in the agent's container, one capture at a time for every watched agent,
  every 2 s while the text changes and every 5 s after 10 s without a change. A capture over
  256 KiB is refused, not cut, and every capture is cleaned before display. A login watches at
  most 4 agents, the instance 8. The old pane route and the page's activity panel are gone.
- **Rooms decide who may message whom.** Two agents may `lever-manager msg send` to each other
  only if one room holds both. A worker always shares a room with the manager, and so does an
  agent the manager spawned while its template lists `manager` in `spawners`. Any other pair needs
  a top-level `rooms:` entry (`name`, `members`: declared workers or the manager), or a template
  that names the room in its new `rooms:` key, which puts every agent of the template in it,
  whoever spawned it. Rooms come only from `lever.yaml` and the broker's spawn records, and a
  change to a room, a template's rooms or `remote.allowed_users` restarts the broker. Spawned
  agents no longer reach "the agents of the same spawner" without a room.
- **An agent the operator or an ssh key spawned can no longer message the manager** (it shares no
  room with it), as the manager already could not message it.
- **One refusal for an unknown recipient and one you share no room with**, a sealed agent
  included: `unknown recipient "<to>": no such agent, or none you share a room with`, so the
  answer reveals no names. `msg recipients` lists the agents you share a room with.
- **A sealed agent cannot read its own inbox** (`msg list`), and an agent in no room cannot write
  to itself or read its inbox. The manager can always write a note to itself. A template that
  sets `messaging: none` now also seals its running agents' messaging when the broker restarts;
  dropping it still never unseals one.
- **Web chat is Lever's, not the hub's.** The chat page posts through the proxy to the broker's
  operator socket. The broker checks the room, posts the message to the chat server (its store is
  `.lever-state/chat/store/`), records each delivery in the sent ledger (kind
  `web:<tier>:<login>`), answers at once, and then delivers the post to each recipient's pane. Each
  room keeps its newest 4 to 8 MiB; older messages are dropped. Back the store up with the state
  directory. The page reads only `/lever/api/` routes and one server-sent event stream. The proxy
  makes no room decision: it passes the verified login and the broker decides.
- **Web post limits.** A login may post 240 times and 2 MiB an hour (a contact 30 times and
  256 KiB), and holds at most 32 of an agent's 64 delivery places (a contact 8, contacts together
  32). Past a limit a post answers 429 (`rate` or `busy`) and is not stored. A post is checked
  against the rooms table again just before delivery; one whose room closed is marked failed. A
  post an earlier broker left pending is marked failed by a sweep the broker starts in the
  background; a chat that cannot be swept is tried again every minute, and never holds up chat. `chat_send` text is bounded to 512 KiB an hour per room with an operator (128 KiB with a
  contact); past it the answer is `rate`.
- **Hidden characters.** Chat text with any Unicode format character (except the joiners U+200C
  and U+200D), a tag character (emoji tag sequences included), the soft hyphen or a Hangul filler
  is refused as `bad-text`; the chat page says the message holds an invisible or control
  character. Marker neutralising also catches format characters inside `lever`.
- **Skills: no marker fallback.** An agent image without the verify tool treats every message as
  data; the skills no longer read first-line markers or count an unmarked message as the
  manager's.
- **Agent tools: `chat_rooms`, `chat_send` and `chat_history` in; `contacts`, `contact_message`
  and `chat_verify` out.** An agent posts in one of its rooms with one call, `chat_send {room,
  text}` (see the rooms entry below). Limits: 120 an hour per agent to operators; to a contact, 3 messages after each of their
  posts within 24 hours, messages it starts only with `remote.agent_messages` on, and 30 an hour
  in all. Refusals: `not-allowed`, `limit`, `rate`, `too-long`, `empty`, `bad-text`,
  `unavailable`. The body-file flow is gone.
- **`message_verify {ref}`** answers from the sent ledger by the ref alone. A web post answers
  `web` with `login`, `tier` and `text`, and verifies within 24 hours (it was one hour).
- **No web chat while the state directory is inside the tree.** Every chat route answers 503.
- **Notifications follow the broker's events**, not per-login hub streams.
- **`lever doctor`:** a `message store` row (the store directory is yours and not writable by
  group or others). The `verified chat` row, the agent-ledger check and the hub clock-skew check
  are gone.

### Removed

- `lever ssh`, `lever ssh-config`, the `ssh:` config block and the SSH and VS Code guide.
- `scion.telemetry`.
- `LEVER_FORCE_HOST_NETWORK`.
- The chat ledger (`.lever-state/chat-ledger/`) and the agent ledger (`.lever-state/agent-ledger/`),
  and the contact fence's message filter and `@` rule. Old files are no longer read; delete them
  when you like.
- `remote.landing` and `broker.messaging.worker_to_worker`.

## [1.0.0] - 2026-12-12

### Upgrade

- **Jail ABI 24.** The `lever-agent` skill gains a block for sealed agents, and the scion client
  passes `--message-mode`. Rebuild the agent image (`lever apply` says so).

### Added

- **`messaging: none` on a template seals its agents.** The broker refuses every message from one
  and to one: the manager's, a peer's whatever `worker_to_worker` says, and its own to the manager.
  Only the operator's host note goes through. Lever also creates each one in scion's message mode
  `owner`, so the hub refuses `scion message` between it and any other agent: the agent's own hub
  token cannot go around the broker. The web page cannot chat with a sealed agent (only lever and
  the project's owners may post to an `owner` agent). The seal is fixed at spawn, in the agent's
  record and in scion's, and its skill says messaging is off. The manager cannot read a sealed
  agent's inbox. A scion without `--message-mode` refuses the start instead of leaving the agent
  open.
- **`max_runtime` and `on_deadline` on a template.** Each agent gets a deadline, its spawn time plus
  `max_runtime` (5 minutes to 30 days), fixed in its record. Past it the broker refuses every
  start, resume and wake (`past-deadline`, exit `10`), and its once-a-minute loop stops the agent
  (`on_deadline: stop`, the default, again on each pass if anything wakes it) or destroys it as
  `lever agent destroy --stop` does, conversation backup and `on_destroy` included
  (`on_deadline: destroy`, in the background; a failed one is tried again 10 minutes later). The audit log has a line for each. A restore is a new spawn with a new
  deadline.
- **`broker.oauth_token_file`: a Claude subscription token that stays on the host.** Instead of a
  Console key, an api-key instance may give the broker a subscription OAuth token. The agents are
  unchanged (each holds only its capability; `egress: closed` works), and the `/llm` proxy sends the
  token upstream as the bearer with the OAuth beta, rebuilding the request from an allowlist of
  headers and passing back only an allowlist of answer headers. The token is read from its `0600`
  file on every call, is no hub secret and enters no container. Calls are metered as before.
- **remote-verb `usage [--since WHEN]`** gives an ssh key the token usage of its own agents, live or
  destroyed, by agent, from the usage ledger.
- **A spawn's brief may be 64 KiB.** A brief past scion's command line (about 15 KiB) is written
  into the new workspace as `.lever/brief.md`, with the skill and before the start, and the agent's
  task tells it to read that file. Over ssh, from `lever agent spawn --task-file` and from a
  restore.
- **`spawn --obtain TOOL.OP,...`** grants a new agent only some of its template's `obtain`, so one
  template serves runs that need different tools. The choice is fixed in the agent's record at
  spawn, kept across broker restarts, and kept by a restore; an entry the template does not grant
  is refused (`bad-obtain`). It narrows `obtain` only, not the template's `delegate`. On
  `lever agent spawn` and remote-verb `spawn`.
- **`fetch NAME`** (remote-verb, and `lever agent fetch`) writes a tar of a spawned agent's
  `results/`: from its workspace while it lives, from its workspace archive once destroyed. The
  broker reads it host-side through the handle on the directory spawn created, sends directories
  and regular files only, never a link, and bounds it (64 MiB, 10,000 entries, 16 levels:
  `results-too-large`; none: `no-results`), 10 a minute for a key. A stream cut short breaks the
  connection, so it never passes for a complete tar. An ssh key fetches only the agents it
  spawned. `list --json` shows `report: true` once a live agent's `results/report.json` exists.
- **`list --json` shows `deadline`, `on_deadline` and `waiting_since`** for each agent, in
  `lever agent list` and over ssh (remote-verb), where `waiting_since` is new: the broker's own
  record of when the agent began waiting at its prompt.

### Fixed

- **Templates may run up to scion's real cap.** Config refused a manager, workers and templates'
  `max_running` past 12 running agents, scion's old hub default for `max_agents_per_broker`. At the
  pinned scion the default is 100, so config now allows up to that; the memory budget still decides
  each start. scion seeds the limit only on a new hub, so a hub first started on an older pin keeps
  12: `lever apply` now raises a stored 12 to 100 as `lever-admin` (scion's admin limits route),
  and warns about any other value below 100, which it leaves alone. A test ties the number to the
  scion pin, so the next bump re-checks it.
- **The ssh brief limit.** The docs said a remote-verb spawn's brief may be 64 KiB, but a brief past
  scion's command line (about 15 KiB) was refused with a generic answer. It now goes into the
  workspace as a file (see Added), and a flag-shaped brief's refusal says why (`bad-task`).

## [1.0.0-beta.16] - 2026-12-07

### Upgrade

- **The tree's project marker becomes a directory, on the first apply.** The scion pin no longer
  accepts the one-file `<tree>/.scion` marker older scions wrote: with it in place every agent
  start, resume and list fails. `scion init` now makes `<tree>/.scion/` a directory holding
  `project-id`, with empty `agents/` and `templates/`. The first `lever apply`, `up` or `reload`
  on this release converts the file before any other step, through the jail's own view of the
  tree, and only while no container runs in the jail: with the manager or a worker running it
  stops and asks for `lever stop`, then `lever up`, since a running agent could reach into the
  new directory as it is made; lever asks podman again once the conversion is done, and fails,
  asking you to check `.scion`, if a container started meanwhile or podman cannot say. The new
  directory must hold only the `project-id` lever wrote, before the rename and after it; anything
  else is left for the operator. It keeps the project ID, so the jail's
  `~/.scion/project-configs/lever__<id>` stays the
  project's registration, and the manager's home, its conversation and suspended agent records
  are kept. A marker recording another slug than scion now derives from the mount point is
  refused with the way out. lever now reads the marker from `.scion/project-id`, refusing a link
  at either name and content that is not one project ID. It finds the registration by the name
  scion gives it, since a new `scion init` no longer records `workspace_path`; an older
  registration that records it is still found. Since that name now follows the marker, which every
  agent can reach, a marker that is gone, unreadable or names another project no longer sends
  `lever apply` down the re-registration that deletes the tree's registration, the manager's home
  and conversation and every suspended agent record with it: once lever has recorded a hub project,
  apply refuses and names the ID to restore, or the reset that registers the tree as new. It
  refuses several registrations of the tree too, naming the one named for lever's project, since
  the re-registration would delete them all. Only a fresh bootstrap (no recorded hub project, or
  `--reset-hub-identity`) or no registration re-registers as before. Going back to an older lever needs the reverse
  step first, with the instance stopped: on the host, write the ID from `.scion/project-id` into
  a one-file `.scion` (`project-id: <id>`, `project-name: lever`, `project-slug: lever`) after
  moving the directory aside (see the operations guide, "Upgrading onto scion's directory
  marker"). Until that first apply runs, scion refuses every lever command that drives an agent,
  with an error naming its own broker repair, which does not reach lever's tree: run `lever up`
  or `lever apply` first.
- **Jail ABI 23.** The agent image carries sciontool (and, in the slim image, scion) built from the
  scion pin, which moved to `493f962f`, and lever's in-jail code changed; the slim image also
  gains iptables (see Fixed). Rebuild the agent image and run `lever up --fresh --keep-conversation`.
- **The hub database migrates one way.** The new hub rewrites its database on first boot (among
  other changes it drops columns an older scion reads), and lever keeps no copy of it. Back up the
  state directory's hub database while the instance is stopped if you may want to go back to an
  older lever; otherwise going back needs a fresh hub (`lever apply --reset-hub-identity`) as well
  as the marker's reverse step above.
- **Guests on Ubuntu 24.04 (podman 4.9) cannot run agents on this pin.** scion now sets every
  lever agent's network itself, with options that guest's pasta rejects (see Security). Guests
  lever creates are Ubuntu 26.04 with podman 5; an older instance on a 24.04 guest must be
  recreated on a current one (`lever destroy` and `lever up`, after a tree backup).

### Changed

- **scion pin `ddb48b02` → `493f962f`** (upstream main of 2026-12-06, 847 commits). The examples,
  the release prebuilt scion, the Makefile `SCION_VERSION`, the Lima e2e, the docs and the tests
  move. The go line stays 1.26.11.
- **scion's new experiments are pinned off:** `hub.scim_provisioning`, `hub.jira_integration`,
  `hub.jira_triggers`, `project.template_bundles`, `project.applications`, `git.project_ssh_key`,
  `scm.multi_provider`, `hub.github_extra_repos`, `web.chat_reactions`,
  `hub.conversation_lifecycle`, `hub.workspace_migration`, `hub.message_delivery_status`,
  `hub.public_ingress`, `tokenomics.analytics_export`, `tokenomics.cloud_logging_usage_forwarder`,
  `hub.rule_proposals`, `hub.chat_triggers`, `hub.trigger_fire_reclaim`,
  `hub.system_one_evaluate`, `hub.system_one_batching`, `hub.native_suspend` and
  `tokenomics.pricing`. `broker.layout_repair`, on by scion's default, is left on: off, a broker
  layout finding it could repair refuses every launch instead.
- **The remote proxy refuses more of scion's new routes:** project import (it creates a project
  from a URL the hub fetches) whatever the hub's state, SCIM provisioning, the Jira integration,
  every webhook ingress (Jira joins GitHub), app snapshots, an agent's Jira token, and a project's
  rule proposals, workspace migrations, Jira, git (SSH key), app, export and import checklist.
  As defence in depth it also refuses an agent's acknowledge-mounts (a hub admin lifting the
  missing-bind-source hold), the role-binding replace (open to project managers), federated
  workloads (they create users), the Slack, Telegram, Discord and Teams link verification (lever
  configures no chat bridge) and the public GitHub App setup callback.
- **Two more failed-turn activities.** scion reports `quota_exhausted` (an HTTP 429 or quota error
  from the model provider, which the LLM proxy passes back) and `degenerate_output` (a
  repeated-token loop) beside `harness_error`. lever treats both like `harness_error`: the agent is
  idle at its prompt (so `idle_suspend` still applies), the chat agent list shows it waiting, and
  `lever doctor`'s manager row fails with the cause; a quota error points at `lever usage`.

- **The web terminal's touch key bar is on.** lever now pins scion's `web.terminal_key_bar`
  experiment on, as it does `hub.access_constraints`: on a phone or tablet the agent terminal gets
  a key bar with Esc, Tab, sticky Ctrl and Alt, the arrows, Home/End, PgUp/PgDn and common shell
  characters, which the bar's own toggle collapses. It is presentation only: the keys go down the
  terminal stream the user already holds, and the hub serves no new route. Touch scrolling and the
  delivery fix for a pane left in scrollback (tmux copy-mode) were already in the `ddb48b02` pin
  and need no setting. `lever doctor`'s experiments row names the pin. Host-side only: run
  `lever apply`.

### Security

- **Agents never run on slirp4netns.** At this pin scion sets the network of every rootless podman
  agent whose hub endpoint names `host.containers.internal`, which is every lever agent. On podman
  5 it passes `pasta:--map-host-loopback,169.254.1.2`, the mapping lever's drop-in already sets. On
  podman before 5 it picks `slirp4netns:allow_host_loopback=true` whenever slirp4netns is
  installed, which would put agents on slirp4netns with the guest's loopback exposed. lever no
  longer installs slirp4netns, and `lever apply` refuses a guest with podman before 5 (or an
  unreadable podman version) while it is installed: remove the package in the guest. On such a
  guest scion passes `--map-host-loopback` even without slirp4netns, which the pasta of an Ubuntu
  24.04 guest rejects, so agents there need podman 5 or a newer passt. `lever doctor`'s agent
  network row accepts scion's `pasta:` modes and names slirp4netns as a loopback exposure.

- **scion's project configuration in the tree is fenced.** With the `493f962f` pin, the tree's
  `.scion` is a directory, and scion's broker reads templates, harness-configs and a settings file
  from it ahead of lever's own at every agent start. scion mounts it read-only over the manager's
  `/workspace/.scion`; lever now makes sure nothing else reaches it:
  - config validation refuses `.scion` (case-folded) as any component of a worker `dir`, a template
    `dir_root`, a `manager.read_only` entry or a shared folder path, so no lever mount covers it
    read-write;
  - the broker refuses a worker start, resume or re-enrol bounce whose workspace resolves into
    `.scion` (a worker dir the manager swapped for a link), whatever `manager.read_only` says, and
    once the worker runs it reads the container's mounts from the guest's kernel and stops at once
    a worker that mounts `.scion` or anything in it, or whose mounts it cannot read, keeping its
    record. That closes a swap made between the broker's check and scion's mount, which nothing
    pins when `manager.read_only`, shared folders and templates are unset. A worker that did not
    come live has no mounts to read, so its record is stopped too, and the refusal says so: a
    container that came up later would never be checked;
  - a worker caught mounting `.scion` had it read-write until the check, so the broker records it
    in the state directory (`scion-config-breach.json`, 0600, outside the tree) and refuses every
    worker start, resume and re-enrol bounce until `lever apply` clears it. apply does so only while
    no worker container runs (podman's view) and once the tree's `.scion` holds no templates, harness-configs or settings and its `project-id` names
    the hub project lever recorded, and fails, naming what is wrong, otherwise; `lever doctor`'s
    *scion project config* row fails meanwhile. If the record cannot be written (or the state
    directory is inside the tree) the broker holds the refusal in memory until `lever reload`;
  - the hub also starts and resumes agents without the broker: a message sent with `--wake`, the
    web UI's lifecycle buttons and a scheduled wake, which remote web users (who hold
    `agent.lifecycle`) can reach. Every 30 seconds the broker now reads podman's list of live
    containers in the jail and, once per container start, the mounts of each worker container it
    has not seen, and stops one that mounts `.scion` (latching as above) or whose mounts it cannot
    read, and any worker that comes up while worker starts are refused. A worker the broker is
    itself starting is left to its own check;
  - before every worker start, resume and re-enrol bounce the broker also checks the tier the
    manager's create and resume check, and that `.scion/project-id`, read in the guest, names the
    project lever recorded (or a local ID the jail's scion config pins to it); a planted file or a
    rewritten ID refuses the start, changing nothing;
  - every manager create and resume refuses a tree whose `.scion` holds `templates/` or
    `harness-configs/` entries or a `settings.yaml` (`.yml`, `.json`). lever writes none of them,
    so they came from the host or a restored backup; lever names them and leaves them for you to
    move, and follows no symbolic link there;
  - tree backups never store `.scion`, and a restore never writes it, even from an older snapshot,
    so a copy-back cannot bring back a stale project id or a template;
  - `lever doctor` has a *scion project config* row: the tier empty, and the running manager
    holding scion's read-only mount, read live from the guest; `lever apply` warns on the same
    gaps after every bring-up. The *manager read-only paths* row no longer reports that mount as
    a dropped `read_only` entry.

  The security model §4.1 describes the fence and its limit: a worker that got `.scion` through
  such a swap can write it in the seconds before the broker's check after the start, which is why
  the broker then refuses every worker start until you have checked it (the operations guide's
  troubleshooting table has the way out). A manager created before the directory existed lacks the mount: doctor
  names it, and `lever up --fresh --keep-conversation` recreates it.

### Fixed

- **Workers start on the new scion pin.** `scion init` no longer records the tree as the project's
  `workspace_path`, and scion resolves a worker's workspace (`workers/<name>`) against it, so
  every worker and spawned agent start failed with "workspace subdirectory does not exist". Each
  apply now sets it, at the agent-template step, in the project's settings outside the tree.

- **Agents start on the slim image.** At this pin scion's broker blocks the cloud metadata
  addresses in each podman agent's network namespace with a sidecar it runs from the agent image,
  and that needs `ip6tables`. The slim image had no iptables, so every agent start failed; it now
  carries them, as scion's own images do. Rebuild the agent image (Jail ABI 23).
- **Agents can write their own home after an apply that loads the agent image.** `lever apply`
  now finishes loading the agent image before it starts the jail's scion server. scion's server
  asks podman about itself once, as it starts, and gives up after five seconds; a `podman load`
  running alongside holds podman's storage lock, so the question could time out, and scion then
  took rootless podman for rootful until it restarted: every agent started without
  `--userns=keep-id` and could not write its home. The machine setup before the server still runs
  alongside the load.
- **A resume the hub refuses for the record's phase no longer reads as a broken worker.** At
  this pin the hub answers a resume of a record that is stopping, starting, cloning or in phase
  `error` with its own 409 for each, in place of "already exists in this project", and a stop now
  records `stopping` before it reaches the broker, so that window is common. lever matched only
  the old text, so `lever worker resume` and the manager's resume answered `runtime-error` with a
  hint to purge a healthy record, and `lever up` reported a failed resume. Both now treat it as
  the hub's refusal: the worker verbs answer `busy` (exit `75`, try again shortly) and `lever up`
  keeps its hub-refused answer. The old text is still matched. lever reads the refusal only from
  scion's own error line, the last line it writes, so a warning before it (settings-loader and hub
  warnings, which can carry text an agent chose) cannot make a resume read as refused.
- **A resume with a task that finds the agent running fails.** The hub now answers such a
  resume with success and drops the task, with only a warning. lever's resume into a new session
  with a task (a worker's `new-session`, the manager's boot prompt) now treats that warning as a
  failure: a worker resume answers `hub-refused` instead of reporting a new session that never
  began. lever reads it from scion's `--json` answer on stdout (its already-running flag, or the
  hub's warning whole), never from stderr, where the CLI writes its text answer beside warnings
  lever does not write; an answer it cannot read fails the resume.
- **A message the hub holds is reported as held, not delivered.** At this pin the hub keeps a
  message sent to a suspended agent and delivers it at resume, and the send exits 0. lever already
  queues messages for an agent that is not running, so this happens only when the agent is
  suspended between the broker's phase read and the send, or when the phase cannot be read. lever
  counted such a send as delivered. Now `lever msg send` and `lever-manager msg send` answer `Held
  for NAME, not delivered` with what the hub's hold means (a day's expiry by default, no notice when
  it expires, outside `lever msg list`), and a queued message the hub held leaves lever's queue
  without being sent twice or reported as lost. lever reads the CLI's held line on stdout only. The hub's own expiry of a held message writes no
  notification, so nothing reaches the manager's events file.

## [1.0.0-beta.15] - 2026-11-30

### Upgrade

- **Jail ABI 22.** The agent image carries sciontool (and, in the slim image, scion) built from the
  scion pin, which moved to `ddb48b02`. Rebuild the agent image and run `lever up --fresh
  --keep-conversation`.

### Added

- **Token usage per agent: `lever usage`.** Every agent's Claude API calls already pass through the
  broker's LLM proxy. The broker now reads the usage each Messages API answer reports (the JSON
  body, or a stream's `message_start` and `message_delta` events) and records one line per call in
  `.lever-state/usage-ledger/`, one file per UTC day, kept 400 days. A record holds the agent, the
  model, the status, and the input, output, cache-read and cache-write tokens (with the one-hour
  cache writes and web searches when the API breaks them out). The counts are the API's, so an
  agent cannot change them. `count_tokens` and the model list are not counted. A call refused
  upstream is counted with no tokens; a stream cut short is marked incomplete, with the counts so
  far.
  - `lever usage [--since 7d] [--until T] [--by agent,model,day|none] [--json]` prints the window's
    calls and tokens. It reads the files, so it works with the broker down.
  - `lever doctor` has a *token usage* row: the last 24 hours, and a failure when the ledger cannot
    be read or another user could write it.
  - Nothing is recorded while the state directory is inside `tree`, where an agent could rewrite
    the record. The broker asks the upstream for no content encoding on metered calls (its
    transport then asks for gzip itself and decompresses), so it can read the answer.
  - No agent image rebuild: the broker and `lever` are host-side. Run `lever apply` to restart
    the broker on the new binary.

- **Named worker sessions: `lever worker session switch|list|export|delete` (T0666).** A long-lived
  worker that serves many conversations keeps one Claude session per conversation and moves
  between them, each with its whole history (turns, tool calls and their results).
  - `switch NAME SESSION` suspends the worker, saves the session it is on to the host (the
    conversation it had before its first switch as `default`), and puts the session it goes to alone
    in its home (only once podman shows the container down, whatever the phase reads): a stored one
    is continued (`claude --continue`, through scion's resume of the
    suspended record), a new one starts from an empty home with `--task-file`'s task, else the
    worker's `task_file`. Same lock and checks as `new-session`, all before the suspend; a failure
    leaves the worker suspended on the session it was on, never running it there again. A stopped worker can switch
    only to a new session.
  - Only the active session is in the worker's home. The rest are kept in
    `.lever-state/worker-sessions/` (0700/0600, outside the tree, never read through a link), so text
    in one conversation cannot have the agent edit another's record. A switch also clears Claude's
    per-session state beside the transcripts (session records, todos, file history, session env,
    plans, tasks, the prompt history, the paste cache, shell snapshots). A switch that failed part
    way saves what the home holds next time as `recovered-<time>`, never over a stored session; a
    purge or recycle starts the worker's next conversation as `recycled-<time>`. Session names are
    lower case.
  - `list` shows the sessions and the active one, `export` writes a session's transcript JSONL (or
    `--archive` the stored tar), `delete` removes one (not the active one).
  - New `workers[].sessions`: `max_sessions` (500), `max_size` (256MiB compressed) and `expiry`
    (720h). New refusal reasons `sessions-off`, `bad-session`, `no-session`, `active-session`,
    `session-limit`, `session-too-large`, `session-unsaveable` and `stopped` (exit `10`). A switch that
    cannot save the session it leaves fails closed: the worker stays suspended, never back on it. The operator socket serves
    `/operator/worker/session/{switch,delete,list,export}`, for a host program that drives a worker
    (export streams the transcript as `application/x-ndjson`, or the stored tar).
  - `lever doctor` has a *worker sessions* row.
  - The live stack e2e pins the transcript path the switch relies on
    (`~/.claude/projects/<project>/<uuid>.jsonl`), so a Claude Code upgrade that moves it fails there.
  - Host-side only: no agent image rebuild. Run `lever apply` to restart the broker.

### Changed

- **scion pin `d34ffbc1` → `ddb48b02`** (upstream main of 2026-11-28), for the terminal on phone
  screens: the terminal takes the whole screen on a phone (#5614), the pane toolbar no longer
  overflows at 390px and narrower (#5603), and terminals take touch scrolling (#5568). The touch
  key bar (#5584) stays behind `web.terminal_key_bar`, which is off by scion's default and which
  lever leaves alone: a hub admin turns it on. The examples, the release prebuilt scion, the
  Makefile `SCION_VERSION`, the Lima e2e, the docs and the tests move. The module pseudo-version is
  `v0.4.0-preview.4.0.20261128150159-ddb48b024467`.
- **scion's new experiments are pinned off:** `hub.command_requests`, `hub.template_drift_warning`,
  `hub.agent_move_bundle`, `tokenomics.usage_ledger`, `tokenomics.token_budgets`,
  `tokenomics.trajectory_capture`, `lifecycle.never_suspend`, `hub.artifacts_transfer` and
  `hub.decision_retention` (from `d6d6abc7`); `hub.mcp_server`, `hub.large_uploads`,
  `agent_policy.telemetry_enforcement`, `agent_policy.limit_ceilings`,
  `agent_policy.duration_backstop` and `hub.artifacts_review_requests` (from `ddb48b02`); and
  `hub.flat_runtime_brokers` (older, on by default from `ddb48b02`). `ddb48b02` turns
  `hub.conduit`, `hub.artifacts`, `hub.agent_plugins` and `hub.flat_runtime_brokers` on by default,
  which lever's pins hold off; on a hub still on those defaults the first `lever apply` pins them and restarts the hub once.
- **The remote proxy refuses more of scion's new routes:** command requests, System One and agent
  usage (`d6d6abc7`); and the token usage reads (the caller's, a user's, a group's budgets, a
  project's and the hub's), an agent's trajectory segments, chunked uploads into a project's
  workspace or a shared directory, the inbox lists of secret and command requests, the decision
  suggestions (and the older decisions roll-up with them), artifact-backed chat attachments and the
  GCS object link (`ddb48b02`).
- **`hub.access_constraints` is pinned on** where scion registers it (`d6d6abc7` on). That scion
  serves the access-constraint admin API, which lever caps every remote user with, only while it
  is on, and it is off by default. Stored constraints are enforced either way, so this widens
  nothing. `lever doctor`'s experiments row names it.

## [1.0.0-beta.14] - 2026-11-26

### Added

- **Messages to an agent that is not running are queued, not refused.**
  - A `lever-manager msg send` or `lever msg send` to a suspended (by hand or by `idle_suspend`),
    stopped or otherwise not-running agent is accepted and queued by the broker. The answer says
    `Queued for NAME, not delivered`, the phase and how many wait (`queued`, `waiting`, `phase` in
    the JSON answer). A recipient with no record is still refused.
  - The queued messages go out in order on the agent's next start, resume or wake through lever,
    and within 30 seconds of it running again any other way (`lever up`, a re-enrol bounce). Each
    is a live send at delivery: the sender's marker, kind and sent-ledger record, so
    `message_verify` answers as for a live send, with lever's `[lever: sent at TIME, queued while
    you were suspended]` line under the marker.
  - `--wake` on either send resumes the recipient to deliver now, when the sender may resume it (the
    operator any declared worker, the manager the workers it drives) and the running caps and
    memory budget allow; otherwise the message stays queued and the answer's `note` says why.
  - New `broker.messaging.queue`: `max_messages` (20), `max_bytes` (256 KiB of message text, at
    most 4 MiB) and `expiry` (7 days). The caps bound each of three pools of a recipient's queue:
    the operator's notes, the manager's messages and every other agent's, so agents never fill a
    queue against the operator or the manager. One agent may hold at most half of the agents' pool.
    A full pool refuses the new message with 409 `queue-full` (`lever msg send` exit 9) and queues
    nothing; an agent refused for a full pool is told no counts.
  - A message is dropped, never delivered, when it expires, when its sender may no longer reach the
    recipient at delivery, when the recipient was destroyed, purged or recycled since, or when its
    send failed after it began or was interrupted by a broker stop (never sent twice). The sender gets a `queue-notice` (a new sent-ledger kind)
    when it runs; otherwise the audit log has it. A destroy drops the agent's queue.
  - New `lever msg list [--to NAME] [--json]` shows the queue (a queue that cannot be read is named
    in `unreadable` and left out); `queued_messages` is in
    `lever worker list`, `lever agent list --json` and remote-verb `list --json`.
  - The queue is host-side under the state directory (`message-queue/`, 0700, 0600 files). With the
    state directory inside the tree there is no queue, and such a send is refused as before.
  - The lever skills change (queuing, `--wake`, `queue-notice`), so the Jail ABI moves and agents
    see the new text after their next fresh start.

### Upgrade

- **Jail ABI 21.** The in-jail lever code and skills changed (`lever-manager msg send --wake`, the
  queued answer, `queue-notice`). Rebuild the agent image and run `lever up --fresh
  --keep-conversation`.

## [1.0.0-beta.13] - 2026-11-26

### Added

- **Memory sizes at spawn, admitted by a memory budget.**
  - A template may list `memory_sizes` (for example `[4GiB, 8GiB, 14GiB]`); `resources.memory` is
    the default and must be one of them. Sizes are spelled as whole `GiB`, else `MiB`, wherever
    lever shows them.
  - `lever agent spawn TEMPLATE --memory 8GiB`, `lever-manager agent spawn ... --memory 8GiB` and
    remote-verb `spawn TEMPLATE --memory 8GiB [LABEL...]` pick one. The size is kept in the agent's
    record and sent to scion when the agent is created; another size means a new agent. A size the
    template does not offer is refused (`bad-memory`).
  - New `broker.memory_budget`: the memory the running agents' limits may add up to, workers and
    spawned agents but not the manager. By default it is the VM's `memory` less the manager's limit
    and 1GiB; with no `memory` there is no budget.
  - Every spawn, start, resume, recycle, wake and re-enrol resume is admitted against it. A refusal
    is `memory-busy` (409, exit 75) and gives the sizes, for example "it asks 8GiB of memory and
    5GiB of the 30GiB memory budget is free". Suspended, stopped, halted and error agents count
    nothing, and an agent with no limit counts as 0. The operator's refusal names every agent
    holding memory; the manager's only declared workers and its own spawned agents; anyone else's
    none.
  - `lever agent list`, `lever-manager agent spawned` and remote-verb `list --json` show each
    agent's size, each template's sizes and default, and the budget's total, used and free bytes.
    `lever doctor` has a *memory budget* row.
- **One archive per destroyed agent.** Destroy now keeps the workspace archive and the
  conversation backup together in `.lever-state/agent-archives/<name>/`. Older archives, split
  between `agent-archives/<name>.tar.gz` and `agent-conversations/<name>/`, are still read.
- **`lever agent restore ARCHIVE` spawns a new agent from a destroyed agent's archive.** It goes
  through the same admission as a spawn, and takes `--template`, `--label`, `--memory` and
  `--task-file`. Its workspace holds the old files, and the old transcripts are in
  `.lever/conversation/<old name>/`, which its task tells it to read (claude does not continue the
  old conversation itself). The archive is read as hostile: links and devices are skipped, unsafe
  or case-colliding names and an archive past the limits are refused before a name is drawn, and a
  restore into another template leaves out the old agent's configuration and git repositories.
- **`lever agent archives` and `lever agent archive-delete`.** The first lists the archives with
  sizes and whether each can be restored. The second deletes one for good.
- **remote-verb: `archives`, `restore NAME [--memory SIZE] [LABEL...]` and `archive-delete NAME`.**
  An ssh key sees, restores and deletes only the archives of its own agents.
- **`remote.agent_messages.max_open` sets how many unanswered messages an agent may start to one
  contact.** The default, 2, is one message and one reminder, as before. Each further message
  still waits `follow_up_after` after the one before, and a message from the contact resets the
  count. Allowed values are 1 to 10.
- **`manager.agent_messages.max_open` and `workers[].agent_messages.max_open` override it for one
  agent.**
- **The `contacts` tool reports `max_open` and `open`** (how many unanswered messages the agent has
  started to that contact) beside `next_allowed_at`, so an agent can say why it cannot send. A
  `limit` refusal at the cap now says so.

### Changed

- **The memory fit check no longer reserves `max_running` × `resources.memory` per template,** nor
  the sum of every worker's limit. It now refuses only an agent that could never start: a worker,
  or a template's largest size, that with the manager's limit and 1GiB does not fit in the VM's
  `memory`, or that is larger than the memory budget. How many run at once is the budget's to
  decide at each start. A config that passed before still passes, and its default budget admits
  everything it did before.
- **The chat page's top bar no longer crowds the agent's name on a phone.** Below 720px the bar
  holds Back, the name and a More button. Refresh, New conversation, Recent activity, Files,
  Settings and Terminal are in the menu More opens, each with its name. A choice, Escape or a tap
  outside closes the menu. From 720px the actions stay a row of icons as before.
- **The agent-messages part of the manager's and workers' skill text changed,** on every instance
  with `remote.agent_messages.enabled`, even one that never sets `max_open`. So did the manager's
  part on spawning (memory sizes). See Upgrade.

### Fixed

- **A halted manager comes back with its conversation.** From scion e8160a10 an OOM kill, an
  eviction, a VM reboot or a missing container leaves the manager in phase `halted`, and scion
  resumes it in a new claude session (no `--continue`). `lever up`, `lever apply` and
  `lever reload` now back the conversation up before that resume. Once the manager is up, they
  restore the backup as `lever conversation restore` does, so claude continues the old
  conversation. The new session in between gets a short task that tells claude to wait, not the
  boot prompt. Its transcripts are moved aside in the agent home. If the backup fails, lever
  logs a warning and the manager starts a new session on the boot prompt, as before. Workers, and
  the broker's re-enrol bounce of a halted manager, still start a new session.

### Security

- **Halted-manager backups rotate among themselves.** A manager can halt itself (exceed its memory)
  as often as it likes, and each `lever up` after a halt saves a backup. Those keep their own last
  3 and never push out the operator's backups.
- **The security model (§4.6) states** that the memory budget is a resource guard, that all
  spawners share it with no reservation (bound each template with `max_running` and
  `memory_sizes`), what a restore leaves out, and that the manager can read a restored agent's
  transcripts in the tree.

### Upgrade

- **Jail ABI 20.** In-jail lever code changed (`lever-manager agent spawn --memory`, the memory
  budget, agent messages): rebuild the agent image (`make lever-image` or `make lever-image-slim`,
  then any instance image built from it) and recreate the manager on it with
  `lever up --fresh --keep-conversation`. Doctor's *agent lever version* row says so.
- **With `remote.agent_messages.enabled`, contacts' posts are refused until each agent starts a new
  session** on the new skill text: run `lever conversation new` (or `lever up --fresh` without
  `--keep-conversation`) after the upgrade. `--keep-conversation` alone keeps the old session.
- **The broker restarts at the first `lever apply`** on an instance with `memory` set: the memory
  budget is part of its config hash.
- **Spawned agents from before this release count their template's `resources.memory`** against
  the budget. Archives from before it are listed and restored from their old places.
- **The beta.11 note that a config without templates could fail the memory check no longer
  applies:** that check now looks at one agent at a time.

## [1.0.0-beta.11] - 2026-11-25

### Added

- **github tool: `branch_delete` deletes a merged branch** (opt-in, its own capability). It deletes
  one `-branch-prefix` branch only when its head is in the default branch, or a PR into the default
  branch was merged at exactly that head (a squash merge). It refuses the default branch, a branch
  with an open PR or that is the base of one, and unmerged commits. The delete is a git push with a
  lease on the checked head, so a push that lands meanwhile is never lost. The App needs
  **Pull requests: read** for it. Enable it with `-ops ...,branch_delete`, an `operations` entry
  `{name: branch_delete, params: [repo, branch]}` and a grant.
- **`resources.cpu: none` runs an agent with no CPU limit**, for the manager, a worker or a
  template. The container then shares all of the VM's vCPUs; memory stays capped by
  `resources.memory`. lever sends scion `limits.cpu: "0"`, which scion keeps instead of filling in
  its default, and podman reads `--cpus 0` as no limit. An unset `cpu` still gets scion's 2-CPU
  limit. Create-time only, like the other limits.

### Changed

- **The memory check covers every config, not only one with templates.** Config load refuses a
  config whose manager, workers and template instances could not all run at once in the VM's
  `memory` (with 1GiB for the guest). With `broker.max_running_workers` set, only that many of the
  largest workers and instances count, so a capped config is no longer over-counted.

- **scion is pinned to `d34ffbc1`, its nightly-20261125 (was `65531d7f`; `e8160a10`, its
  nightly-20261112, in between).** The examples, the release's prebuilt scion, the Makefile's
  `SCION_VERSION`, the Lima e2e scripts and the docs move to it. These changes from `d34ffbc1`
  reach lever:
  - **`scion hub projects --format json` is paged** (e48401ba7): an object with `projects`,
    `total` and `truncated`, at most 500 by default, so lever's lookup of the hub's record of the
    project failed and the re-register of a project stopped before `hub link`. lever reads both
    shapes, and refuses a truncated list rather than register the project again.
  - **Two new activities.** `idle` is what an agent reports when it has nothing to do (scion's
    instructions now ask every agent to end its turn with one, and a claude started or resumed with
    no task reports it once ready); `harness_error` is a live harness whose turn ended on a model,
    API or auth error. lever shows both instead of `unrecognised`, counts both as waiting at the
    prompt (so a template's `idle_suspend` and the "waiting for you" push see them), the chat page
    reads them as idle and waiting, and doctor's manager row fails on `harness_error` with the
    credential and DNS hints.
  - **A restart after a completed run no longer replays the stored task** (1f4e366e8): claude gets
    a notice to wait for instructions instead. `lever up` and the broker's re-enrol heal now hand
    a stopped or halted manager its `manager.prompt_file` on resume, which starts a new session
    anyway; a suspended manager continues its conversation as before.
  - **A start no longer resumes an existing record** (3620226d4): over a suspended, stopped or
    halted one the hub answers 409 `agent_exists_resumable`, whose text also says "already exists",
    which lever read as success, so nothing started and `lever up` failed after its wait. lever now
    observes the manager again and resumes it through the usual checks, or says the record moved.
  - **An invited user's status cannot change** (b2abefe15): the hub refuses to suspend a user who
    was invited and never signed in, so removing such a remote login failed every later apply.
    lever no longer suspends it: it drops the login's role bindings and leaves the invite pending,
    which grants nothing while the proxy refuses the login; adding it back binds the same hub user.
    Doctor's *remote web role* row accepts such an unbound invite.
  - **Building scion needs Go 1.26.11** (its `go.mod`; lever still builds with 1.26.9). An older Go
    downloads that toolchain at the first scion build under `GOTOOLCHAIN=auto`, and fails under
    `GOTOOLCHAIN=local`. Doctor's *go toolchain* row now says which applies. A lever release's
    prebuilt scion needs no Go.

  These changes from `e8160a10` reach lever:
  - **Chat thread groups are always on.** scion graduated `hub.chat_thread_groups` (315c0798c): the
    hub no longer registers it, refuses an override for it, and always serves
    `/api/v1/thread-groups`, so agents can create and rename project-wide chat groups that project
    members with read access see. lever can no longer turn this off. The remote proxy still
    refuses those routes for every login, and doctor's *scion conduit and artifacts* row says the
    feature is always on. lever still pins it off on an older scion that registers it.
  - **A new agent phase, `halted`** (35189dd77): the platform ended a run that should still run (an
    OOM kill, an eviction, a VM reboot, a container that went missing). scion wrote `error` for
    these before. lever resumes a halted manager or worker like a stopped one. scion resumes it in
    a **new claude session**: the hub passes `--continue` only for a suspended record, and
    `--force` recovers only an error one. So an OOM-killed manager no longer comes back with its
    conversation, as it did through `resume --force`; the transcript stays in the agent home
    (`lever attach`, then `/resume`). lever and doctor say so. `lever up` resumes a halted
    manager, `lever-manager agent resume` a halted worker, and the ssh `resume` verb a
    halted spawned agent, each in a new session. The chat page shows a halted worker
    as `error` and wakes it for no login; the broker's wake refuses a contact.
  - **The controller PAT, and the remote proxy's read PAT, ask for `project:list`** when the
    jail's scion knows the scope. scion now
    puts the token ceiling on every list (de77b8ae9), and without it `scion hub projects` comes back
    empty, so lever would register the project again and the chat page could not find the project's
    agents. The changed scope sets re-mint both tokens at the next apply.
  - **Renaming the dev user needs hub admin** (44ef85192): scion's `PUT /api/v1/system/identity`
    and `PATCH /api/v1/system/workstation-settings` now require `hub.config.update`, so a jailed
    agent can no longer rename the controller or turn on gcloud credential injection through the
    loopback (the stack e2e proves both refused with 403). This closes the known issue earlier
    releases describe; lever keeps its repairs.
  - Notifications gain `kind`, `resourceType`, `resourceId` and `excerpt` (text another principal
    wrote). lever's manager now gets `excerpt` sanitized, bounded and marked `excerpt-reported:`, the
    other fields and every key sanitized and bounded, and nested objects and arrays dropped.
  - **The hub's project default scratchpad is turned off.** scion now refuses to remove a
    project's `scratchpad` shared dir while its `project_defaults.default_scratchpad` is on (its
    default), so lever's strip of that cross-agent read-write mount failed and `lever apply`
    stopped at *register-project*. Every apply now sets the default off as `lever-admin` before
    the strip (`PUT /api/v1/admin/project-defaults`, hub admin only, so an agent cannot turn it
    back on); new projects then get no scratchpad either.
  - **User-level secrets need an interactive login** (8ee1dbd2f): the hub refuses
    `scion hub env set --secret` at user scope to the controller PAT, so the manager's credential
    and the API-key placeholder could not be set and `lever up` stopped at *start-manager*. When
    the hub refuses it that way, lever now sets the same user-scope secret through
    `PUT /api/v1/secrets/{key}` as the controller with a hub assertion, which the hub counts as a
    login, once the assertion resolves to the recorded controller (else it writes nothing). An
    older scion takes the PAT as before.

### Fixed

- **github tool: repositories whose default branch is not `main`.** `push` and `fetch` refreshed
  the mirror with a hard-coded `refs/heads/main`, so on a repository that defaults to `master`
  every call failed with `couldn't find remote ref refs/heads/main`. The tool now reads the default
  branch from the remote's `HEAD` (`git ls-remote --symref`), checks the name, and refreshes only
  that branch, into one fixed mirror ref (so a renamed default branch never wedges the mirror).
  The compare URL a push returns names that branch, and a push to the default branch is refused
  whatever its name.

- **Browser sessions survive a hub restart.** lever passed the hub's session-cookie key as
  `--session-secret`, which scion's daemon never forwards to the hub it starts (it would land in that
  process's argv and `server-args.json`), so the hub made a new key at every start and every restart
  signed every browser out. The key now reaches the hub as `SCION_SERVER_SESSION_SECRET`, read from
  stdin by a shell that execs scion, and scion scrubs it once read; the stack e2e checks the hub
  never warns that it has none. It is also off the jail's and the host's command lines.
- **lever's edits of the jail's scion `settings.yaml` no longer race scion's.** From `e8160a10`
  scion's writers lock `~/.scion/.settings.lock`; lever now takes the same lock and replaces the
  file only while it still holds what lever read, so a write scion made meanwhile is never lost. A
  changed file fails the step, naming it, and the next apply edits the new content.

### Security

- **Claude Code's rm confirmation stays on unless an agent's config turns it off.** scion
  `d34ffbc1`'s Claude harness sets `CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS=1` for every
  agent, which drops Claude Code's last confirmation before `rm` or `rmdir` of `~`, `/workspace` or
  a mounted folder. lever now sets it to `0` in every agent's container, and to `1` only for a
  manager, worker or template with the new `even_more_dangerously_skip_permissions: true`. An
  agent's own value is set when it is created, like `resources`; `lever apply` and `lever up` also
  set `0` in the project's hub env, which scion applies to every agent whose own env does not set
  it, so agents created before this get `0` at their next start too.
- **scion `d34ffbc1`'s new experiments are pinned off:** `hub.triggers` (webhook endpoints and
  triggers agents can author, an unauthenticated signed ingress at `/api/v1/hooks/<id>` that
  messages agents, and actions that start new agents outside the broker), `hub.github_triggers`,
  `hub.exec_schedules` (commands in an agent's container from a schedule or trigger, with no LLM
  turn, once conduit is on), `hub.exec_containers` (user-started shell containers in the jail),
  `hub.system_one` (model-provider calls from the hub), `hub.code_span_mentions` (a backticked
  `@name` becomes a mention), `hub.agent_secrets` (secrets an agent writes for itself, delivered
  above lever's, and forms asking a user to type a secret in), `lifecycle.idle_suspend` (the hub
  suspends idle agents itself and wakes a hub-suspended one for any sender, past the broker's wake
  checks) and `hub.suspend_screen` (the last terminal screen of each hub-run suspend stored in the
  hub database; on by scion's default, so the pin turns it off), plus `hub.message_policies`,
  `web.decisions`, `hub.runtime_orphan_reconcile` (the hub removes containers it takes for orphans in
  the jail's podman), `hub.reincarnate_harness_switch` and `hub.custom_default_user_role`. `hub.triggers` is probed: doctor
  fails while `GET /api/v1/hooks/<zero id>` is served. A `hub-experiments.json` written before this
  makes doctor warn until the next apply.
- **The remote proxy refuses scion `d34ffbc1`'s trigger and secret-request routes for every
  login:** `/api/v1/hooks/*`, a project's `triggers`, `trigger-events`, `trigger-sources` and
  `webhook-endpoints`, `/api/v1/trigger-presets*`, and `/api/v1/secret-requests/*`. It also refuses
  the other new routes behind experiments lever pins off: `/api/v1/users/me/exec-container`,
  `/api/v1/github-app/repo-routing*`, `/api/v1/webhooks/github`, `/api/v1/decision-prompts*`, and a
  project's `message-policies` and `decisions`.
- **A contact's message may carry no `@` outside a word.** The fence refused only words that start
  with `@`, so `` `@other-agent` `` passed, which scion routes as a mention with
  `hub.code_span_mentions` on, as it does an `@` after markdown wrapping. Every `@` (or `＠`) that
  does not follow a letter, a digit, `-` or `@` (past any `_`) is now refused; email addresses
  still pass.
- **Five more scion experiments are pinned off:** `hub.attachment_artifacts` (copies chat attachments
  into agent inboxes and the project scratchpad; scion turns it on by default wherever its artifact
  service is ready, local disk included), `hub.port_view` (an agent's exposed port, WebSockets
  included, for anyone holding the page link), `hub.conduit_deliver` (message delivery over
  conduit), `hub.agent_plugins` (installs plugin bundles a template declares into the harness at
  every start) and `hub.agent_delegation` (lets a user grant an agent hub calls under the user's
  name, through the delegation socket sciontool now serves in every agent). lever also pins
  `hub.async_agent_start` off, for correctness: on scion's asynchronous start path a resume's task
  is not stored in the agent record, so after `lever conversation new` the hub kept the old boot
  prompt, which a later resume of a stopped manager would start with. Every apply pins them
  off as `lever-admin`, and the hub's admin view must show each one off after the write; none has a
  read-only route that tells, so doctor reads them from lever's record. `hub-experiments.json`
  written by an older lever makes doctor warn until the next apply.
- **The remote proxy refuses scion's new reach-widening routes for every login:**
  `/api/v1/portview/`, `/api/v1/pending-secrets*` (approving one makes a value an agent chose a
  secret of the user's, which the user's other agents then receive; reveal shows it),
  `/api/v1/projects/{id}/visitors*` and `/api/v1/users/me/visitor-*`,
  `/api/v1/attachment-deliveries/*`, and the runtime broker's own `/api/v1/broker/*` routes, which
  no browser calls. So no remote login can approve a pending secret. Maintenance writes
  (`/api/v1/admin/maintenance/*`) are refused as well: scion's new hub self-update can start
  `update-binary` there, which would replace lever's pinned scion with an upstream release. It is
  hub-admin only, and lever's unversioned scion build never finds a release, so this is defense in
  depth.

- **The agent image registry is pinned in the hub's environment.** Every hub start carries
  `SCION_IMAGE_REGISTRY=lever.local`, which from `e8160a10` outranks every settings value: an agent
  could write the top-level registry through the loopback route (lever resets it at every apply), and
  a profile-level value would have outranked that reset. A running hub without it is restarted.
- **Secrets stay off every command line.** An assertion-signed hub request now sends its body on
  stdin after the assertion line, not in an environment variable that reached curl's argv in the jail
  and the host's argv. The manager's credential and the API-key placeholder now go through the hub's
  REST route as the verified controller first; the scion CLI, which takes the value only as an
  argument, is the fallback only for a hub without that route or an instance with no recorded
  controller.
- **scion's scheduled release check and automatic update are off.** Every apply writes
  `server.maintenance.update_policy: disabled` into the jail's `settings.yaml` (left out on an
  instance whose server settings are still in a legacy `server.yaml`). A hub admin starting
  `update-binary` by hand does not read that policy; the remote proxy's refusal of maintenance
  writes is what blocks it remotely.

### Upgrade

- **Turning the rm confirmation off takes a fresh create.** Existing agents get `0` from the
  project's hub env after the first `lever apply` or `lever up`, from their next start. A manager,
  worker or template agent set to `true` gets `1` only when it is created: the manager at
  `lever up --fresh --keep-conversation`, a worker at `lever worker purge` or a recycle, a template
  agent at its next spawn.
- **A config without templates can now fail the memory check** when its workers' `resources.memory`
  add up to more than the VM's `memory`. Lower the limits, set `broker.max_running_workers`, or
  raise `memory`.
- **Jail ABI 19.** The agent image changed (sciontool and, in the slim image, scion from the new
  pin) and so did in-jail lever code: rebuild the agent image (`make lever-image` or `make
  lever-image-slim`, then any instance image built from it) and recreate the manager on it with
  `lever up --fresh --keep-conversation`. Doctor's *agent lever version* row says so. The first
  `lever apply` installs the new scion pin in the jail and re-mints the controller and remote PATs
  with `project:list`.

## [1.0.0-beta.10] - 2026-11-24

### Added

- **Agents spawned from templates.** A new `templates:` list in `lever.yaml` declares the shape of
  agents that are spawned while the instance runs and destroyed when their work is done, instead of
  fixed worker slots: image, model, instructions, grants, resources, a `dir_root` for their
  workspaces, `max_instances`, `max_running`, what destroy does with a workspace (`on_destroy`:
  `archive`, the default, `remove` or `keep`) and who may spawn (`spawners`).
  - `lever agent spawn TEMPLATE [--task-file F] [--label L]` spawns one: the broker picks a name that
    was never used (`<prefix>-<6 characters>`), records it in `.lever-state/agents.json`, creates its
    workspace with its `lever-agent` skill, grants it exactly the template's capabilities and starts
    it. A spawn whose start fails is undone.
  - `lever agent destroy NAME --force [--stop] [--no-backup]` backs up its conversation to
    `.lever-state/agent-conversations/`, drops its grants and revokes its name for good, archives,
    removes or keeps its workspace, and deletes its hub record. `lever agent list` lists templates
    and agents.
  - A spawned agent is driven like a worker (`lever worker resume|suspend|stop|new-session|watch`,
    `lever msg send`, `lever attach`), is suspended by `lever stop`, and is never purged or recycled.
  - With `spawners: [manager]` the manager spawns, drives, messages and destroys its own agents
    (`lever-manager agent spawn|destroy|spawned`, at most 4 spawns a minute and 200 a day); such a
    template may obtain only what the manager obtains and may delegate nothing. Its skill teaches
    the verbs only then.
  - `lever attach NAME` takes a spawned agent's name.
  - In the remote chat page, operator logins see, chat with, wake and open the terminal of active
    spawned agents, read from the broker's registry. Contacts never see them; the file exchange is
    not offered for them yet.
  - Stable links: `/lever/go/<name>/chat` and `/lever/go/<name>/terminal` (operator only) open an
    agent's chat or terminal, also from a link on another site. A destroyed agent's link says when it
    was destroyed and names its conversation backup.
  - Spawning over ssh: `lever agent remote-verb --templates T --as NAME` is the forced command of an
    `authorized_keys` key, for a caller on another machine (a scheduler). The key may spawn
    from the listed templates (brief on stdin, at most 4 a minute and 200 a day), and list, suspend,
    resume and destroy only the agents it spawned, which are recorded as created by `ssh:NAME`. A
    destroy always backs up, and the broker checks ownership and audits every verb under the key's
    name. The caller's command has a fixed grammar and never reaches a shell; a key runs at most 4
    commands at once.
  - `idle_suspend` on a template suspends an agent that has waited at its prompt that long (off by
    default). Operator logins with notifications on get a content-free "<agent> is waiting for
    you" push when a spawned agent starts waiting. Each spawned agent that ran has its
    conversation backed up once a day (the newest 10 are kept).
  - Each template's `dir_root` is mounted read-only into the manager, so the manager can neither
    write a spawned agent's workspace nor swap it for a link before the agent's mount. A manager
    created before templates were configured needs `lever up --fresh --keep-conversation`: until
    then the broker refuses every worker and spawned agent start and resume, and `lever apply` and
    `lever doctor` say so. With templates configured, worker dirs also follow the rules they
    follow under `manager.read_only` (no `$`, `~`, `:` or `,`, ASCII only, no symlink on the
    path).
  - A `delegate` may name `template:<name>`, which holds for that template's active agents; the
    manager's only for those it spawned, a spawned agent's only for its own spawner's. With
    `worker_to_worker`, a spawned agent messages only its own spawner's agents.
  - `lever agent gc --older 30d --force` deletes the archives and conversation backups of agents
    destroyed long ago and drops their records, keeping their names retired (never reused, still
    revoked). Do not downgrade lever after a gc: an older broker would drop the retired list (the
    revocation file still keeps those names unused).
  - Config load checks that every template's `max_running` agents fit in the VM's memory and,
    with the manager and the workers, within scion's cap of 12 running agents.
  - `lever doctor` has a *spawned agents* row, and the *orphan agent records* row no longer counts
    spawned agents.
  The operations guide has a *Spawned agents* section.

### Changed

- **The agent image bakes Claude Code 2.1.322 (was 2.1.300).** These are unchanged in 2.1.322,
  read from the linux-x64 and linux-arm64 builds: the messages lever reads from Claude Code (a stale background
  session, no conversation to continue), the session records under `~/.claude/sessions` (`kind`,
  `parkedJobId`, `pidDomain`, and the pid domain built from `/etc/machine-id` and the pid
  namespace), the agent-view switch (`CLAUDE_CODE_DISABLE_AGENT_VIEW` and `disableAgentView`, still
  documented as equivalent and still a restrictive managed setting), and the environment variables
  lever sets. The Claude Code binary grows from 267 MB to 342 MB (linux-x64), so the agent image
  grows by about as much.
- **`lever worker purge` runs in the broker, under the worker's lock, and cuts off the purged
  agent's certificates.** The command used to delete the scion record itself, so it could race a
  start, resume or heal of the same worker. It now asks the broker on the operator socket, which
  takes the worker's lock (a purge never waits: 503 `busy` while another action holds it) and
  then deletes the record and the staged ticket as before, never the workspace. Once the delete is
  confirmed, the broker refuses every client certificate of that name issued before the purge, on
  every jail route, and its unspent enrolment tickets are dropped: a copy of the deleted agent's
  key, certificate or staged ticket is worth nothing, while the name enrols afresh at its next
  start. A recycle does the same. The cutoff is kept in
  `.lever-state/revocation.json` (`superseded`). A delete that fails or is not confirmed leaves
  the certificates alone, since the record may still be resumed. A declared worker with no record
  is only cut off. Which names are workers is the running broker's call: after removing a worker
  from `lever.yaml`, `lever reload` before purging it as an orphan. `--json` prints one object
  (worker, ok, was, reason, error, exit), and the exit codes are those of the other worker verbs.
- **Orphan records are reported and can be purged.** A hub record of the instance that is neither
  the manager nor a declared worker (a worker removed from the config leaves one) was invisible:
  no verb could reach it, `lever stop` left it running, and a running one still counted against
  `broker.max_running_workers`. `lever worker list` now names them, `lever doctor` has an *orphan
  agent records* warning row, and `lever worker purge NAME --orphan --force` deletes one through the
  broker. A name that is not an agent name is only counted.

### Upgrade

- **`lever worker purge` needs the broker running** (`lever up`), like the other worker verbs, and
  no longer takes `--machine` or `--backend`. Run `lever apply` (or `lever reload`) so the running
  broker has the purge route: an older broker answers that it has none. Going back to an older
  lever drops the saved certificate cutoffs at its next revocation save.
- **Jail ABI 13.** The agent image changed (Claude Code 2.1.322, and `lever-manager agent
  spawn|destroy|spawned`): rebuild the agent image (`make lever-image` or `make lever-image-slim`,
  then any instance image built from it) and recreate the manager on it with
  `lever up --fresh --keep-conversation`. Doctor's *agent lever version* row says so.
- **Templates need a broker restart.** Run `lever reload` after adding or changing `templates:`;
  `lever init` renders the manager's spawn directions when a template lists `manager` in
  `spawners`, which changes its skill (contacts cannot post to it until it starts fresh).

## [1.0.0-beta.9] - 2026-11-09

### Added

- **The github tool can read a branch: `fetch`.** A jail could push to GitHub but never read from
  it, so when `main` moved on GitHub the agent's PRs conflicted and it could not see why or fix
  them. The opt-in `fetch` operation (`repo`, `branch`, `bundle`) reads any branch, `main`
  included, with a Contents: read token and writes it as a full bundle into
  `/workspace/.lever-files/github/`, replacing a file of that name; the result names the
  `git fetch` command that imports it. The shared mirror still receives only `main`. A branch
  whose history is over `-max-bundle` is refused before the bundle is built, and every fetch,
  refused ones too, counts against the caller's `-import-budget`. The GitHub tool guide now also says that
  `pr_status` and `pr_merge` need Checks: read and Commit statuses: read on the App. Add `fetch`
  to `-ops`, the tool's `operations` and the agent's `obtain` to offer it. Host-only: the Jail
  ABI does not change.
### Upgrade

- **Jail ABI unchanged (11).** No agent image rebuild. `fetch` is off until you add it to the
  github tool's `-ops`, its `operations` (`{name: fetch, params: [repo, branch, bundle]}`) and the
  agent's `obtain`.

## [1.0.0-beta.8] - 2026-11-09

### Added

- **The manager hears when a service host is back.** An agent that holds back work while a service
  host is away (writes queued while a laptop sleeps) had no way to know when to try again. The
  broker now checks each service host once a minute, and a failed tool call checks its host at
  once. When a host it saw down answers again, the broker sends the manager one message, marked
  `[lever: service host back]`, naming the host and its tools. It goes out at most once every 10
  minutes per host, never on the first check after the broker starts, and not to a manager that is
  not running. The manager's skill gains the `service-host-notice` kind, only on instances with a
  service host, so other instances keep their skill unchanged. Host-only: the Jail ABI does not
  change. (T0352)

### Changed

- **Read-aloud needs sherpa-onnx 2.0 and uses Kokoro v1.0.** sherpa-onnx 2.0 dropped espeak-ng, so
  it could not speak lever's pinned `kokoro-en-v0_19` ("No lexicon available"), and lever's checks
  did not notice: the tool looked ready and every read-aloud failed. The default speech model is
  now `kokoro-multi-lang-v1_0` (Kokoro v1.0, with 28 English voices, `bf_emma` still the default).
  It is given sherpa-onnx's English lexicon, `lexicon-en-us.txt`, which `lever voice fetch` now
  downloads beside the model and pins like the archive, and then the voice's own American or
  British lexicon. `piper-en_GB-alba-medium` gets the English lexicon too. sherpa-onnx 2.x skips any
  word in no lexicon, so the tool now rewrites the text first: numbers become words, and a word the
  lexicons lack is split at its case changes and spelled where still unknown ("3 PRs" is "three
  p r s"), so nothing is silently dropped. Accented Latin letters are read plain ("café" is
  "cafe"), and a sign or currency before a number is spoken ("-5", "$5"). A text with nothing
  speakable left (another script, emoji) is refused as bad text, and one that numbers would grow
  past four times the request limit is refused before the engine runs. Before it serves, the tool
  speaks a short probe text and reports itself not ready, with the reason in its log, if the
  program cannot speak with the model; that is what a sherpa-onnx 1.x now hits. A failed probe is
  tried again after a minute, and at once when the program file changes. `-models` with a comma is refused, since
  sherpa-onnx reads several lexicons as one comma-separated option. The voice `af` (a blend in
  v0.19) is gone. Host-only: the Jail ABI does not change.

### Fixed

- **Hub lists are read past their first page.** lever looked up an access constraint by name, and
  a project by name or slug, from the first page of the hub's list only. With more than 200
  constraints matching the name, the exact one could be on a later page; lever then found none and
  created a duplicate. With more than 500 visible projects, a project past the first page read as
  "no project". Both lookups now follow the hub's page token or cursor, so a same-named project on
  a later page also counts as ambiguous. A list that does not end within 200 pages, or repeats a
  page, is an error rather than "none found". Host-only: the Jail ABI does not change.
- **A refused wake no longer locks the agent's wake for a minute.** The chat page's wake button
  allows one wake per agent a minute, and took that slot before asking the broker. When the broker
  refused before starting anything (the agent was not asleep after all, it is revoked, or the
  worker cap is reached), the next wake was still refused with "rate-limited" for 60 s. Such a
  refusal now gives the slot back. The hub refusing a resume the broker did start still spends
  it, as do a broker busy with another resume, a broker that fails, and one that cannot be reached,
  so none of them is retried more than once a minute. Host-only: the Jail ABI does not change.
- **Four HTTP answers carry the right status.**
  - A push subscription whose body could not be read (a dropped connection, a bad chunked body)
    was answered 413 `too-large`; it is now 400 `bad-body`. Only a body over the limit gets 413.
  - A sent push was audited, and written to `push/status.json`, as 201 whatever the push service
    answered. Services also answer 200 or 202; the audit line now shows the service's own status.
  - A dictation clip sent without a `Content-Length` and over the length limit was answered 400
    `bad-audio`; it is now 413 `too-long`, as when the length is declared. The proxy's own client
    always declares it, so the chat page saw no change.
  - A service host answered a request body over its limit with 400; it now answers 413, as the
    broker's gateway does. The gateway bounds bodies first, so this was not reachable through it.

  Host-only: the Jail ABI does not change.
- **Agent probes name a timeout and the output cap.** When the exec into an agent container hung
  past its deadline, or printed more than its cap, three probes reported "exit status -1" or
  "error" instead of "timed out" or "output over its limit": the harness check, the session
  report and the detach of stale tmux clients. They now class their failures as the hub-token
  probe does. The detach also runs under the guest's own `timeout`, as every other exec into an
  agent container does, so a tmux the agent made hang is cut off inside the VM too. Host-only:
  the Jail ABI does not change. (T0478)
- **A stop-claim refusal keeps podman's error.** When lever could not read the manager's container
  a second time, or failed to remove it, while clearing a hub stop claim, the refusal carried
  podman's error only as text inside its reason. The error is now the refusal's cause: it shows
  once, sanitized, at the end, and stays available to code that checks for it. Host-only: the
  Jail ABI does not change. (T0483)
- **A slow conversation backup is no longer swept from under itself.** Pruning removes a backup's
  temporary directory once it is an hour old, which is how a backup killed midway is cleaned up.
  A backup still being written by another lever command after an hour (a very large conversation,
  a slow disk) lost its directory the same way and failed. A backup in progress now holds a lock
  in its directory until it is renamed into place, which the sweep checks first; a killed one has
  released its lock and is still removed. A store on a filesystem with no file locks saves as
  before, unlocked. Host-only: the Jail ABI does not change.
- **A supervised tool's `backend` must be loopback.** The broker starts a tool with
  `-backend <backend>` as its listen address, and config load only checked that it parsed as
  `host:port`, so `backend: 0.0.0.0:3210` loaded and the tool listened on every interface. A
  supervised tool trusts the broker's word for who calls it, so it must not be on the network.
  Config load now refuses a supervised tool's `backend` unless its host is a literal loopback IP
  (`127.0.0.1`, `[::1]`), as it already did for external tools. `lever apply`'s plan in the CLI
  reference now lists its last steps, `worker-autostart`. Host-only: the Jail ABI does not change.

### Upgrade

- **Jail ABI unchanged (11).** No agent image rebuild. Everything here is host-side and takes
  effect after `lever apply` or `lever up`, which restarts the broker on the new version.
- **Read-aloud (`lever-tool-tts`):** install sherpa-onnx 2.0 or later (for example `pip install
  sherpa-onnx-bin` in a virtual environment, or a 2.x release archive) and point `-server` at it;
  run `lever voice fetch kokoro-multi-lang-v1_0`; set `-model kokoro-multi-lang-v1_0` (or drop
  `-model` for the default) in the tool's command, and replace `-voice af` if you used it; then
  `lever reload`. With `piper-en_GB-alba-medium`, run `lever voice fetch piper-en_GB-alba-medium`
  again for its lexicon. The old `kokoro-en-v0_19` directory in `-models` can be deleted. A config
  naming `kokoro-en-v0_19` no longer loads.
- **Supervised tool backends.** A config whose supervised tool sets `backend` to anything but a
  literal loopback IP (`0.0.0.0`, a LAN address, or a name such as `localhost`) no longer loads;
  write `127.0.0.1:PORT`. Every tool lever ships, and every example, already does. A running
  instance whose config is refused keeps running until the next `lever apply`, `lever up` or
  broker restart, which then stops with the reason.

## [1.0.0-beta.7] - 2026-11-08

### Fixed

- **`lever apply` notices a remote proxy that exits at once.** After starting the remote proxy,
  apply polled until it was listening and checked it was still alive with signal 0. An exited
  child that nobody has reaped is a zombie, which signal 0 still reaches, so a proxy that died
  straight away (a config it refused, a panic) was waited on for the whole 5 s budget before the
  apply failed. Apply now reaps the child in the background and fails as soon as it exits, quoting
  the proxy log as before. A proxy that stays up but never listens is now stopped when apply
  gives up on it, instead of being left running outside `remote.pid`. Host-only: the Jail ABI does
  not change.
- **`memory` and `disk` sizes are read as Lima reads them.** lever passes `memory` and `disk` to Lima
  unchanged, and Lima reads `MB` and `GB` as binary (`2GB` is 2 GiB). lever read them as decimal,
  so its own checks disagreed with the VM: `memory: 2GB` was refused as below the 2GiB minimum
  though Lima would have given 2 GiB, an agent's `resources.memory: 4GiB` was refused as more than
  a `memory: 4GB` VM, and `lever apply` could warn of a memory change that was not there. lever now
  reads `MB` and `GB` as `MiB` and `GiB`. A size too large for 64 bits (such as
  `17179869186GiB`) was wrapped round to a small one and passed the checks; it is now refused,
  for `memory` and `disk` alike. `tree_backup` sizes are not passed to Lima and still read `KB`,
  `MB` and `GB` as decimal.
- **`lever reload` runs the checks `apply` and `up` run.** It stopped the broker and applied the
  config with none of them, so a contact login that the contact gate refuses (an agent not yet on
  this version's skills, or the state directory inside the tree) went live through `reload`, the
  remote-exposure warnings were never printed, and the remote login grants were not fenced first.
  `reload` now restates the warnings, fences the grants, refuses on the contact gate and names the
  agent sessions a contact would reach on an old skill, all before it stops the broker, so a
  refusal leaves the running broker on the old config. Host-only: the Jail ABI does not change.
- **A service-host tool stays listed while its host is away.** If the host was down when an
  agent's MCP client started or reconnected, `initialize` and `tools/list` failed, the client
  marked that tool's server failed, and its tools stayed missing after the host came back, until
  a reconnect nobody may run in the container. The broker now keeps each service-host tool's last
  good `initialize` and `tools/list` answers in `.lever-state` and serves them while the host
  cannot answer, so the tools stay listed; calls still get `503` until the host is back and then
  work. The same applies when the host is up but answers `502`, `503` or `504` for the tool. No
  copy is kept for a server that opens sessions (a copied `initialize` carries no session), and
  the copy is served only for the `protocolVersion` it answered. The service hosts guide lists
  the cases. Host-only: the Jail ABI does not change.
- **The in-guest wait for the hub keeps to its window.** While `lever up` waited for a cold scion
  hub, each 5 s check in the jail turned its window into a count of 150 ms steps, and each step's
  request could take up to 2 s. Against a hub that accepted connections but did not answer, one
  check ran for about 70 s instead of 5 s, so the start-up progress and the dead-server check fell
  behind. The check now ends on elapsed time, reads the jail's clock, and bounds each request by
  what is left of the window; the jail call itself is cut 10 s past the window. (T0481)

### Docs

- **Voice on a Linux host with no GPU.** The whisper tool guide has a new section on a CPU-only
  Linux host: how to build `whisper-server` for the CPU alone, the pinned models, and measured
  latency. On a fast desktop CPU, `large-v3-turbo` took 8 to 10 s for an 11 s clip; on an older
  6-core Intel, expect about real time or slower. On the CPU the full `large-v3-turbo` model was
  faster than the quantized `q5_0`. The section also says how to lower the clip limits on a slow
  host. The tts guide covers the same host. sherpa-onnx's engine runs at about a quarter of real
  time there, and the guide now says to use a sherpa-onnx 1.x release: sherpa-onnx 2.0 dropped
  espeak-ng and refuses to speak with lever's pinned `kokoro-en-v0_19` ("No lexicon available").
  (T0353)

### Upgrade

- **Jail ABI 11.** Every fix here is host-side and takes effect after `lever apply` or `lever up`,
  which restarts the broker on the new version. The in-jail code behaves as before:
  `lever-manager` only imports a changed package (the hub wait). Doctor's *agent lever version*
  row fails until you rebuild the agent image (`make lever-image` or `make lever-image-slim`) and
  run `lever up --fresh --keep-conversation`.

## [1.0.0-beta.6] - 2026-11-08

### Added

- **`lever-tool-github -push-workflows` (opt-in).** Push tokens asked only for `contents: write`,
  so GitHub refused every push that added or changed a file under `.github/workflows/`, even when
  the App had the Workflows permission. With the new flag, push tokens also ask for
  `workflows: write`. It is off by default: a pushed workflow runs before any review, with the
  secrets visible to the repository, so the agent can run code of its choice on GitHub's runners.
  The tool logs a warning when it starts with the flag. The GitHub tool guide's new section 9 lists
  the guards to set up first: no repository or organization secrets outside an Environment limited
  to `main`, no self-hosted runners, OIDC trust pinned to `main`, a code owner's review of
  `/.github/` on `main`, and Actions not allowed to approve PRs. Other operations keep their permission sets, and `pr_merge`
  still cannot merge a PR that changes `.github/workflows/`. Host-only: the Jail ABI does not
  change.

### Fixed

- **The certificate-lapse healer needs the agent's key.** When an agent's mTLS certificate has
  expired, the broker re-enrols it: it stages a fresh ticket and restarts the agent. The broker
  decided this while checking the certificate, but Go checks a client's certificate before it checks
  that the client holds the matching key. So anyone on the jail network with a copy of an agent's
  expired certificate, which is not secret, could make the broker restart that agent (rate-limited:
  three times, then a ten-minute cooldown). An expired certificate of lever's own now completes the
  handshake, which proves the key. The broker then answers its requests with 503 and `Retry-After`
  on every jail route, `/enrol` included, and only then heals the agent. A certificate presented
  without its key fails the handshake and heals nothing. Two changes in timing: a certificate
  expired less than a minute ago is still refused in the handshake and not healed, and the agent's
  next attempt after that minute heals it; and a kept-alive connection whose certificate expired
  more than a minute ago is now refused once (503) instead of served, so the client reconnects with
  its renewed certificate. Host-only: the Jail ABI does not change.
- **OrbStack refuses to reuse a machine that does not match lever's containment.** `lever up`
  and `lever apply` reused any machine with the lever name, started it if it was stopped, and never
  checked how it was made. A machine made by hand, or changed after creation, could see the Mac's
  files, forward the Mac's SSH agent, or mount another tree, while the profile still claimed
  "isolated machine: no host files + project tree mounted at /lever". Before reuse lever now reads
  OrbStack's record of the machine (`orb info --format json`) and requires `isolated`, no SSH agent
  forwarding, and exactly the project tree mounted at `/lever`. Once the machine runs, it also checks
  from inside that `/Users` is absent and that every host mount is at or under `/lever`. On a
  mismatch, or when the state cannot be read, it stops with "orbstack machine … exists with a
  mismatched containment config (…); run 'lever down' then 'lever up' to recreate", as the Lima
  backend does. A stopped machine whose OrbStack record mismatches is not started; one that fails
  only the in-guest check is stopped again. A machine lever created passes unchanged.
  Host-only: the Jail ABI does not change.

### Upgrade

- **Jail ABI unchanged.** No agent image rebuild. Everything here is host-side and takes effect
  after `lever apply` or `lever up`, which restarts the broker on the new version.
  `-push-workflows` is off until you add it to the github tool's command, after reading section 9
  of the GitHub tool guide.

## [1.0.0-beta.5] - 2026-11-07

### Fixed

- **`github.push` to a private repo.** The first step of a push refreshes the host's copy of the
  repo's `main` from GitHub, and that fetch went out without the token. A private repo refuses an
  anonymous fetch, so every push to one failed with "could not read Username". The fetch now
  carries the token, like the push itself.
- **Agent identity files are replaced atomically.** The renew sidecar rewrote `agent.crt`,
  `agent.key` and `ca.crt` in place while CLI verbs and the MCP server read them, so a reader could
  see a truncated file or a mismatched pair, and a crash between the writes left a new cert with
  the old key, which no renewal could use. Each file is now written to a synced temporary file and
  renamed into place, and a key that does not match its cert counts as no identity: boot enrols
  again while its ticket is valid, and otherwise the broker's heal re-enrols the agent.
- **A failed certificate renewal is retried within minutes**, not at the next 12-hour tick, so a
  broker restart during an apply no longer leaves the 24-hour leaf half spent. `lever-agent renew
  -interval 0` is refused instead of panicking.
- **The manager can no longer start or recycle a revoked worker.** The revoke check ran for the
  operator's verbs only.
- **`lever-agent request`, `delegate` and `call` refuse a constraint that is not `key=value`.** One
  without `=` was dropped, minting a broader token than asked for. An empty constraint key sent to
  the broker is now a refusal (403), not an internal error (500).
- **The controller token is sent from the jail as the hub assertion is**: curl ignores a `.curlrc`
  and proxy variables in the guest, and the header goes on stdin, not curl's command line.
- **Conversation backups.** A backup whose gzip checksum is damaged is now refused before a restore
  installs it (the check stopped at the tar's end). The backup just saved is never pruned, even
  when older ones carry dates ahead of it from a host clock that was wrong. Temporary directories
  left by a killed save are removed after an hour, and a save is synced to disk before `up --fresh`
  deletes the guest's copy.
- **`issue_read` returns the newest 30 comments.** It read only the last, partly full page: an issue
  with 31 comments returned one.
- **Service host upstream tools get `notifications/initialized`.** It was answered locally, so a
  stateful MCP server refused every request after `initialize`.
- **Broker and daemons.** When one broker listener fails, the others now stop too, before the pid
  file is removed. A broker or proxy that survives SIGKILL is reported, not taken as stopped. A
  capped jail command that succeeded but left a background child holding its output stays a
  success. A tool's epoch refresh is bounded at 5 s and ends with the call.
- **The remote proxy stops promptly and without an error** while a chat page is open.
- **Chat page.** A file upload no longer replaces the record of a message that had no clear answer,
  so a resend keeps its key and the hub stores it once; Send waits for an upload. Opening a contact's
  transcript while another is still loading now loads it.
- **`lever-manager watch` does not re-append the whole inbox after a restart**, and logs and retries
  a gateway hiccup instead of exiting.
- **`lever-manager` errors** are sanitized, carry no usage text after a broker refusal, and keep
  their exit codes.
- **An unknown subcommand is an error.** `lever broker revoke w1` (never a command; `lever revoke`
  is) or a typo such as `lever worker resme` printed the help and exited 0, in both binaries.
- **Config checks at load.** Worker dirs that differ only in case (one tree on macOS) are refused as
  overlapping. A supervised tool needs `backend` and `operations` (the broker refused it later, as a
  health timeout). Ports outside 1-65535, equal `jail_port` and `admin_port`, a negative
  `remote.port`, `grant_ttl` or `ticket_ttl`, and a `grant_ttl` no longer than the 12-hour renewal
  while an agent uses `llm_auth: api-key` are refused.
- **`lever apply` refuses an empty credential file** instead of clearing the hub's working
  `CLAUDE_CODE_OAUTH_TOKEN`.
- **Smaller CLI fixes.** `lever ssh-config --config` works (the flag was documented but missing).
  `lever ssh manager` and `lever ssh-config manager` name the manager, as the guide says.
  `lever stop --machine OTHER` run from an instance root no longer suspends this instance's agents
  through the other jail. `lever init` creates `.lever-state` 0700. `lever doctor` keeps the
  dev-token warning when the hub key is missing. `lever tree log --all | head` reports the closed
  pipe, not "output stopped".
- **scion is built with `CGO_ENABLED=0`** from source and versions too, as release builds are, so a
  Linux host does not link its own glibc into the guest's scion. Stamped builds are redone once.
- **Docs.** Tree backup retention counts UTC days and ISO weeks. `lever-tool-db` is not read-only.

### Upgrade

- **Jail ABI 10.** The in-jail code changed (`lever-agent`: identity writes, renewal retries,
  constraint parsing; `lever-manager`: errors, watch). Rebuild the agent image (`make lever-image`
  or `make lever-image-slim`), then `lever up --fresh --keep-conversation`. Until then the old
  `lever-agent` keeps its old behaviour; the host-side fixes take effect after `lever apply`.
- **Config load is stricter.** A config with a supervised tool lacking `backend` or `operations`,
  an out-of-range port, or a short `grant_ttl` with api-key agents now fails to load with the
  reason; it failed later before.
- **`.lever-state` mode.** If `lever init` was the first command you ran, the state directory may
  be 0755: `chmod 700 .lever-state`.

## [1.0.0-beta.4] - 2026-11-02

### Fixed

- **A flaky service host test.** `TestMutualTLSRefusesOtherKeys` read the log before the server had
  written the refused client's fingerprint to it, and failed now and then in CI. Under TLS 1.3 the
  server checks the client's key after the client's side of the handshake is done, so the client
  sees the refusal before the server logs it. The test now waits for the line. No change to lever
  itself.

### Upgrade

- **Jail ABI unchanged.** No agent image rebuild. Nothing changes at run time, so upgrading from
  1.0.0-beta.3 is optional.

## [1.0.0-beta.3] - 2026-11-02

### Fixed

- **The chat page keeps the newest message in view.** A reply could land out of sight below the
  message box: the page checked at each redraw whether you were near the bottom, and an opening
  keyboard or a growing message box made that check fail. The page now follows the newest
  message until you scroll up yourself, and stays at the bottom when the keyboard, the message
  box, a note or the Files panel changes size. A message you send always shows. Loading earlier
  messages keeps your place.
- **The chat header stays on screen with the keyboard up on iOS.** Safari slid the whole page,
  header and buttons included, up off the screen to show the message box. The page is now sized
  to the visible part of the screen above the keyboard. A pinch zoom leaves it alone.

### Upgrade

- **Jail ABI unchanged.** Only the chat page changed: no agent image rebuild. Run `lever apply`
  after upgrading so the proxy serves the new page, then reload the chat page (on a phone, close
  and reopen the Home Screen app).

## [1.0.0-beta.2] - 2026-10-24

### Added

- **The chat page shows three dots while the agent works on your message.** An empty bubble on
  the agent's side, with three pulsing dots, follows your message once the hub has stored it. It
  comes at once, without waiting for the next agent list read, and goes when the agent's reply
  arrives. With no reply it goes after 30 seconds, unless the agent reports working, and when the
  agent stops working without a reply. A reload shows it again while the agent works on an
  unanswered message. The dots stay still with reduced motion, and a screen reader hears "working
  on a reply".

### Fixed

- **The agent image builds again after trixie-backports moved past the pinned tmux.** Debian
  backports keeps only its latest version, and it replaced tmux 3.6b-1~bpo13+1 with 3.7c, so every
  `make lever-image` and `make lever-image-slim` failed at the tmux step ("Version
  '3.6b-1~bpo13+1' for 'tmux' was not found"). The image now installs the same pinned tmux from a
  dated snapshot.debian.org copy of trixie-backports (`ARG TMUX_SNAPSHOT`, 2026-10-01), which never
  changes. apt still checks the Debian archive signatures; it skips only the snapshot's expired
  Valid-Until date, for that source alone. The tmux version is unchanged.

- **A worker or manager stranded in a created container shows as down (T0320).** A guest killed
  between podman's create and its start leaves the agent's container created but never started.
  Since 1.0.0-beta.1 `lever up` and `lever worker resume` recover it, but three views still showed
  it as running:
  - `lever worker list` now shows such a worker as `running-container-down` when podman says the
    container was created in an earlier guest boot.
  - On the chat page, an agent that stays running over a created container for two minutes now
    shows as down. A real start leaves created within seconds.
  - `lever doctor`'s manager row now names the case and its fix.

### Upgrade

- **Jail ABI 9.** The image Dockerfile changed (the tmux apt source). The tmux in the image is the
  same 3.6b, so an image built by an older lever works as before, but doctor's *agent lever version*
  row fails until you rebuild the agent image (`make lever-image` or `make lever-image-slim`, then
  any instance image built from it) and recreate the manager on it with `lever up --fresh
  --keep-conversation`.

## [1.0.0-beta.1] - 2026-10-20

### Fixed

- **`lever-agent` works from any directory in the workspace (T0308).** Its default
  bootstrap file was `./.lever/bootstrap.json`, relative to the current directory, so `lever-agent
  version` (and every subcommand that reads the broker URL) failed from a subdirectory such as a
  repo checkout. The default now follows the pre-start hook: `$LEVER_BOOTSTRAP`, else a worker's
  `/run/lever/bootstrap.json` when present, else the manager's `/workspace/.lever/bootstrap.json`.
  When the default can't be read, the error names both paths and the overrides (`--bootstrap`,
  `$LEVER_BOOTSTRAP`, `--broker-url`).

- **Lever commands no longer need the Go module proxy once a pin's web UI is built (T0305).** To
  find the cached scion web UI build, every `lever up`, `apply` and `conversation new` ran `go mod
  download` of the scion pin, and for a pin given as a commit hash Go asks the module proxy each
  time, even with the module cached. A network blip there failed the whole command. Lever now
  records which build a pin produced (in the web build cache, `pins/<pin>`) and uses it with no Go
  command at all. A movable version (a branch, `latest`) and a `source:` checkout work as before.
  The stack e2e runs `conversation new` with `GOPROXY=off` to prove it.

- **An agent's own work can no longer crash its claude by exhausting the container (T0312).** At the
  container's pids limit (podman's default, 2048), claude can't fork or start a thread and aborts,
  taking the agent's tmux session and container with it; a subagent's fork loop did this to a
  manager. `lever-agent boot` now points Claude Code's `CLAUDE_CODE_SHELL_PREFIX` at a new
  wrapper in the image, `/usr/local/libexec/lever-toolshell`. Every Bash tool command, hook, status
  line and stdio MCP server then runs under a hard process limit 256 below the container's
  `pids.max`, and with `oom_score_adj` 500, so the tool fails or is OOM-killed first and claude
  keeps running; a stdio MCP server near the limit may lose its tools instead. The key is set
  only when the image's wrapper runs a test command at boot (a prefix that can't run would fail
  every command). The wrapper runs each command in the shell Claude Code built it for. The stack e2e checks it live: a tool past its limit can't start
  all its processes, and claude still runs.

- **A guest killed while podman starts an agent no longer strands it (T0313, T0314).** If the jail
  VM died after podman created the manager's container but before it started it, the hub kept the
  record `running` over a container podman lists as `created`, and held the interrupted start's
  claim for its 12-minute lease. Lever read the container as a start under way, so every later
  `lever up` failed with "did not come up (last phase running, container Created)". A created
  container that podman made before the guest's current boot now reads as down. `lever up`
  suspends the manager and resumes it; if the hub refuses over the stranded start's claim, lever
  stops the record (the hub's own remedy), clears the stop claim as before and resumes it. The
  record and its agent home are kept; after a stop the manager comes back in a new claude session
  (`lever attach`, then `/resume` for the old conversation). A worker in the same state now reads
  as down, and `lever worker resume` removes its stranded container and resumes it; over a held
  start claim it also stops the record first, so the worker's task restarts in a new session. A
  resume refused over any claim the hub holds is now a 503 to retry, never a purge hint.

- **The hub's stop claim is recognised when scion adds a request id.** Lever matched the refusal
  only as `(status: 409)`; scion can append the request id (`(status: 409, request: …)`), which
  skipped the stop-claim recovery.

### Security

- **The hub pid file: a running hub's file is repaired, and a FIFO there can't hang the hub start
  (T0304).** An agent can write `~/.scion/server.pid`. Lever removes a file that names no live
  scion server (since 0.60.0 also one that isn't exactly digits), so an agent could get a *running*
  hub's file removed by writing junk, a newline or a dead pid into it. That orphaned the hub: the
  next start failed on its port, and the readiness wait read the hub as gone. Now, before removing
  such a file, lever looks in `/proc` for scion servers it installed (its own binary, in the jail's
  own pid and user namespaces, with scion's daemon argv `server start --foreground`). When exactly
  one runs, lever rewrites the file to that pid (a fresh 0644 file, created exclusively under an
  unguessable name and renamed over the path) and treats the hub as running. Anything
  at the path that isn't a regular file (a symlink, a directory, a FIFO, a device) is replaced the
  same way, or removed: scion reads the file with `os.ReadFile`, which blocks forever on a FIFO, so
  one planted there hung every later hub start. Every read and write of the file is bounded by a
  timeout, so a file swapped for a FIFO mid-probe can't hang lever either. Not covered: an agent
  that deletes the file outright, and the window between lever's probe and scion's own read.

### Upgrade

- **Jail ABI 8.** The in-jail code changed: `lever-agent` (its default bootstrap path and the shell
  prefix in the managed settings), `internal/scion` (the pid file probe) and the image (the new
  `lever-toolshell`). An instance image with its own Dockerfile needs the wrapper too: copy
  `scionhook/toolshell` to `/usr/local/libexec/lever-toolshell` as `image/lever-claude/Dockerfile`
  does (`make lever-image-bins` stages it). Rebuild the agent image (`make lever-image` or `make
  lever-image-slim`, then any instance image built from it) and recreate the manager on it with
  `lever up --fresh --keep-conversation`. Until then `lever-agent` in the old image keeps the
  relative default; the pid file fix runs from the host lever and needs no rebuild to take effect.

## [0.60.0] - 2026-10-19

### Added

- **Agents can check that their image matches the host lever.** `lever-manager version` prints the
  image's lever build and Jail ABI, asks the broker for the host lever's, and says whether the two
  match. On a mismatch it names the fix: rebuild the agent image, then `lever up --fresh
  --keep-conversation`; a worker is told to ask the operator for it. Equal Jail ABIs with
  different builds are compatible and need no rebuild, as in doctor's *agent lever version* row.
  `lever-manager --version` and `lever-agent --version` print the local line only, and `lever-agent
  version` does what `lever-manager version` does. The answer comes from a new read-only
  `GET /version` on the broker's mTLS jail listener: any live agent identity, manager or worker,
  gets the host's version and Jail ABI and nothing else, with no capability. A request without a
  client certificate or from a revoked identity gets 403. The manager's skill says how to check.

- **`lever worker list [--json]`: see the workers from the host (lever#237).** It lists every
  declared worker as the broker sees it on the hub: phase (`none` with no record), activity, last
  activity, container status, and `idle_at_prompt`, which is `true` for a running worker waiting
  for input or done, `false` for a busy or not-running one, and `null` when the record doesn't
  settle it (the hub's `stalled` covers both an idle worker and one that can't reach the model).
  The activity is marked `worker-reported`: the hooks inside the worker's own container report it,
  and the worker can set its phase and container status on the hub too, so the list is the worker's
  word.
  The broker passes only known labels, and the CLI bounds and sanitizes every string again.
  `--json` prints one line, `{"ok","workers":[…],"reason","error","exit"}`. Read-only, through
  the new `GET /operator/worker/list` on the broker's operator socket.

- **`lever worker start`, `recycle`, `suspend` and `stop` from the host, and `autostart`
  (lever#235).** They run the manager's own verbs through the broker's operator socket with the
  operator as the actor, with the same per-worker lock, role, workspace and shared-folder checks,
  running-worker cap and one-a-minute recycle limit, which the manager's recycles share. `start` and
  `recycle` take the task from `--task-file` (read on the host: a regular file, at most 64 KiB,
  never through a symbolic link inside the tree) or from the worker's new `task_file` setting, which
  lives at the instance root like `prompt_file`. A worker with `autostart: true` is resumed or
  started by `lever up` and `lever apply` once the manager is up; a failure warns, naming the
  worker, and the bring-up still succeeds. The `--json` line and the exit codes are those of `lever
  worker resume`, plus `12` (`not-stopped`); new reasons are `task-file`, `bad-task`,
  `task-too-long`, `task-fixed`, `config-file`, `not-stopped` and `rate-limited`. `lever worker
  recycle` works on any declared worker: `recyclable: true` is the manager's authority to recycle,
  and the operator owns the instance, so the manager's `/worker/recycle` still needs it and the
  operator's verb does not. The manager's own start and recycle refusals keep their status and text,
  and now carry `X-Lever-Reason` too. Nothing changes inside the jail, and the manager and workers
  get no new authority.

- **`lever worker new-session NAME [--task-file F]`: a new conversation for a worker, keeping its
  record and workspace (lever#236).** The broker stops the worker, which ends its session, waits
  until the hub reads the record stopped and podman shows its container down, and resumes the
  stopped record in a new session, the way `lever conversation new` does for the manager. The task
  is the file's, else the worker's `task_file`, else the one the hub stored on the record. It takes
  the worker's lock like the other verbs, and every check of `lever worker resume` runs before the
  stop, so a refusal leaves the session as it was; once the stop is under way the broker finishes
  the verb even when the command is interrupted. The new session is recorded like a fresh start
  for the contact gate. The old conversation is not backed up. It is on the operator socket only
  (`POST /operator/worker/new-session`); a message still can't clear a worker's context, since
  lever never lets a message become a slash command.

- **`lever worker watch NAME [--json]`: a worker's hub events from the host (lever#238).** It
  long-polls the new `POST /operator/worker/events` on the broker's operator socket and prints the
  worker's state changes and the completion summary it reports with `sciontool status`, from the
  moment the watch starts. The broker reads the hub's notification feed with nothing acknowledged,
  so the manager's inbox is unchanged, and passes on only the events the hub attributes to that
  worker's record id, as `/msg/list` does. Every event is marked `worker-reported`, is one line of
  at most 1 KiB, and carries the status only when the hub produces it (`UNRECOGNISED` otherwise);
  a completion is a trigger to check the work, never its result. `--json` prints one event per
  line. The watch ends on Ctrl-C, after `--idle-timeout`, or with exit `8` when the record is
  purged or replaced, and it rides out a broker restart. Free-text messages from a worker to the
  operator are not part of it.

- **Service hosts: an instance's MCP servers, and their credentials, can run on other machines
  on the tailnet (lever#234).** `lever service-host serve` runs on the other machine, from the
  same `lever` binary, and serves the tools in its own config: stdio MCP servers it starts as
  children, each with only its own environment and secret files, or streamable-HTTP servers it
  forwards to with their credential headers. Declare the machine in `broker.service_hosts` and
  give a tool `host: <name>` instead of `command` or `backend`; it is an external tool that may
  leave loopback. The broker reaches the service host over TLS 1.3 with both keys pinned: `lever
  service-host init` makes the service host's key, `lever service-host pair <name>` makes the
  broker's client key in `.lever-state`, and only the two fingerprints are copied between the
  machines. The service host refuses any other client during the handshake and enforces its own
  ceiling (`allow`, the operations this instance may call there) whatever the broker allowed, so a
  compromised lever host gets no more than that ceiling; it never sees a capability token, and
  nothing on the lever host accepts a connection from it. It keeps no MCP sessions. While one
  service host is down only its tools answer `503`, and the next call after it is back works.
  Both sides log each decision; a refusal there is also a `service_host.refused` line in
  `broker.log`. `lever doctor` adds a row per service host: reachable, pins and pairing, the tools
  it serves against the config, and operations outside its ceiling. The VM, the jail, the broker,
  its keys and the LLM key stay on the lever host. See the new service hosts guide.

### Changed

- **Every lever binary reports its exact build commit, in a git worktree too.** `make install`,
  `make lever-image` and the release build stamp the commit and the dirty state into `lever`,
  `lever-manager`, `lever-agent` and `lever-tool-db`, and the stamp wins over Go's own VCS stamp,
  which in a worktree nested inside another checkout names that checkout. A `make install` build
  of `lever` in a worktree now shows `X.Y.Z (<commit>)` instead of `X.Y.Z (bin …)`, so doctor's
  *agent lever version* row can tell it is the build the image came from. lever-tool-db's MCP
  serverInfo carries the commit too.

- **The broker bounds a tool's `tools/list` answer to 16 MiB.** The gateway reads it whole to add
  the capability argument; a larger answer is now refused as a backend error (`503`) instead of
  being read into memory without a limit.

### Removed

- **Internal code nothing used.** The scion client's runtime broker wait (`RuntimeBrokerReady`;
  bring-up asks the hub as lever-admin instead), `wire.Stage` (the host and the broker stage
  `bootstrap.json` through `fsutil.ReplaceInTreeNoLinks`), and the wire path and request type of
  the removed `/operator/wake` route. No behaviour changes.

- **The broker's `/operator/wake` route.** It was deprecated in 0.50.0. The remote chat page now
  wakes a worker through `/operator/worker/resume`, with a `for` object naming the worker, the
  chat login and its tier, which keeps the chat page's narrower rules (only a suspended or stopped
  worker, a stopped one only for the operator's login, never the manager). The worker is named
  only inside `for`, so a broker that predates it refuses the request instead of running the
  operator's wider resume. The old route answers 404.

- **Compatibility code for instances older than 0.51.0.** The broker's `/chat/verify` route for
  0.27 agent images, which matched a lever message by its timestamp when the image could not pass
  a `ref` (the in-image `chat_verify` tool already asks `/message/verify`), and with it the
  timestamp match in the sent ledger; the reading of `guest-boot.json` into `lifecycle.json`
  (0.50.0); the `remote.login_port` key and its warning (0.39.0); the clean-up of the single-file
  chat ledger (`chat-ledger.jsonl`) and of the `.lever-manifest.yaml` runtime manifest; session
  records that hold a skill's full-file hash (before 0.33.1), which now read as stale; the
  expired-certificate check's reading of the Go stdlog lines `broker.out.log` held before 0.36.0;
  and the restart of a broker without an instance id (before 0.36.0), which is now refused like
  any broker that is not this instance's. `lever doctor`'s *guest clock* row now only warns when
  the guest's clock is off, unless agent messages are on: no verification depends on it any more.

- **The `scionlocal/<name>` image name.** lever no longer runs a configured `scionlocal/<name>` as
  `lever.local/<name>`: config refuses the old name and gives the `lever.local/` one, and `make
  lever-image` and `make lever-image-slim` tag only `lever.local/<name>:<arch>`. A host's docker
  can still hold a stale build under the old name, which a `lever.yaml` naming it would have loaded
  and run. Every apply now pins the hub's image registry to `lever.local` (see Security).

### Fixed

- **`lever up` recovers from an empty hub pid file.** A guest killed while the hub started can
  leave `~/.scion/server.pid` empty. Scion then refuses every later `scion server start` ("invalid
  PID in file"), so every `lever up` failed. Lever now removes a pid file that holds anything but
  the digits scion writes (empty, a trailing newline, other bytes), as it already removed one
  naming a dead or foreign pid. Found by the new chaos e2e.
- **`lever up` recovers a manager that a dead hub left in phase "starting".** The hub writes
  "starting" before it dispatches a resume, and only the same hub process moves it on. If the hub
  dies in between, nothing in scion clears it, a resume gets "already exists", and every `lever
  up` refused after its 60 s wait until the operator discarded the session with `--fresh`. Now,
  once the wait is over, if podman has no container for the manager, lever runs `scion stop` on
  the record, after a second podman look 30 s later. That is the hub's own remedy for a stuck
  start: it cancels the start and keeps the record and its agent home. Lever then resumes the
  manager as it would any stopped one, so it comes back in a new claude session. The old
  conversation stays in the home (`lever attach`, then `/resume`). A record with a container, or
  one podman cannot read, is still refused untouched. Found by the new chaos e2e.

### Security

- **Every apply pins the hub's image registry to `lever.local`, and lever refuses to start a
  manager or worker record on an unqualified image name or none.** scion rewrites an agent
  record's unqualified image name `x` (or `a/x`) to `<registry>/x` at every start, and a record
  with no image runs the template's or harness's default name, rewritten the same way. Under the
  old `scionlocal` pin, with the `scionlocal/` alias gone, that named a stale image in the jail
  or, through podman's short-name path, a Docker Hub pull. Under `lever.local` it names the image
  lever just loaded, or none, and the start fails; but an agent can point the registry at its own
  before the next apply, and scion pulls from there. A plain `lever up` or `lever apply`, a
  conversation restore, a new conversation (the daily one too) and the broker's re-enrol now stop
  before they change such a manager, instead of warning, and say to run `lever up --fresh
  --keep-conversation`. The broker refuses to resume, start, heal or wake such a worker, for the
  manager's `agent resume` and `agent start`, `lever worker resume`, `start` and `new-session`,
  autostart, the chat page's resume and the certificate heal, before it stages a ticket or stops
  anything, with the new reason `image-unqualified` (exit 10) and the advice to run `lever worker
  recycle NAME`. Since a create with no image makes such a record, `lever up` and a fresh worker
  start now refuse while `manager.image` is unset. Doctor's *manager image* row fails for any
  such record, a worker's included, and while `manager.image` is unset.

- **Two spellings of one image name are one image to config and to `image_tar`.** `x:arm64` and
  `docker.io/library/x:arm64` are one name in the jail's podman, but config load compared them as
  written, and an `image_tar` archive's tags were compared the same way, so one agent could end
  up running another's image. Config load and the tag check now compare normalised names
  (`docker.io` as the default registry, `library/` for a single-name image, `:latest` as the
  default tag, a lowercase registry host), with the `localhost/` and `lever.local/` names an image
  is loaded under. A config with two such spellings is refused.

- **A constraint on a renamed argument is checked against that argument only.** When a tool's
  `caveat_param` maps a constraint key to another argument name (`repo: repository`), the gateway
  and `captool` also read an argument named like the key itself, so a call that omitted
  `repository` and sent `"repo":"allowed"` met a `repo=allowed` constraint, while a tool decoding
  into a Go struct could read `"Repository":"evil"` from the same call. A renamed key now binds
  only its argument, and the broker answers `400` (`captool` an invalid params error) to a call
  that carries an argument named like a renamed key, under any case.

- **Config load refuses an ambiguous `caveat_param`.** An empty argument name bound a
  constraint key to an argument the agent names `""`. Config load now refuses an empty name on
  either side, a name starting with `_` (the broker's own, as in `_capability`), a key renamed to
  itself under a change of case (`repo: Repo`), and a key renamed to another renamed key, in a
  chain (`a: b, b: c`) or a cycle (`a: b, b: a`), whose own argument the gateway would refuse.

- **The broker refuses a tool call with duplicate keys, or keys equal under case folding.** The
  gateway checks a message's capability, operation and arguments by exact key, and forwards the
  message re-encoded with every key it holds. An MCP server written in Go decodes into structs,
  which match keys regardless of case under Unicode folding, so
  `{"params":{"name":"read"},"paramſ":{"name":"write"}}` passed as a `read` and could run as a
  `write` there. Likewise a backend whose parser keeps the first of two `method` keys, where Go
  keeps the last. The gateway now answers a message with a repeated key, or one equal to another
  under folding, or nested deeper than 256 levels, with `400` and logs a `deny`, for every broker
  tool.

- **An agent that bloats its own hub record no longer stalls `lever up`.** Each agent can write its
  record's status and activity without a size limit, so the hub's agent list can pass lever's cap
  on scion's output. The host's agent lists and the waits on them now fail at once with an error
  that names the cause and the recovery, instead of waiting out the whole budget and reporting
  "hub not ready", and the error no longer quotes the capped, agent-written output. The hub
  readiness wait counts a capped list as the hub answering, so `lever up --fresh` (with or without
  `--keep-conversation`) recovers on its own from an oversized manager record: it suspends and
  backs up the manager, deletes its record by name, which needs no list, and creates it anew. A
  plain `lever up` stops before it changes the manager (at the manager's role check or its first
  agent list) and says to run `lever up --fresh --keep-conversation`. A pending controller
  authority probe after the hub identity migration that cannot read the agents for this reason
  stays pending and no longer stops the run.
  When the list is still too large once the manager's record is gone, a worker's record is the
  oversized one: `lever up --fresh` creates nothing and says to run `lever worker purge NAME
  --force` for each worker that may be the one, since lever cannot read the list to tell which.

- **The commands `lever` runs in the jail after the bring-up are capped too.** Only the bring-up's
  guest commands, and a few probes with caps of their own, stopped at a size limit; the rest (the
  scion CLI, the project marker read, the guest clock read, the agent image policy check) held
  whatever the guest printed in memory. Every command the `lever` CLI runs in the jail now stops
  at 8 MiB on stdout or stderr unless it sets its own cap, and fails with an error that says the
  output passed lever's limit, in place of the output. The guest clock reads (apply and doctor),
  the project marker read, the agent image policy check and the guest boot id read stop at
  64 KiB. A clock read past its cap signs on the host clock, with the usual warning, and a marker
  read past its cap is a failed read. The conversation backup keeps its own larger cap, and the
  broker's other commands are unchanged. The policy check's quoted stderr and a `settings.yaml`
  parse error are now cut short and stripped of terminal control sequences.

### Upgrade

- **Jail ABI 7.** The in-jail code changed: `lever-agent` and `lever-manager` (the version
  commands), `internal/wire` (the `/version` route, `wire.Stage` and the wake types removed),
  `internal/scion` (the broker wait removed, the oversized list), `internal/mcp` and `captool`
  (the renamed constraint key), `lever-tool-db` (its MCP serverInfo carries the build stamp) and
  the new build stamp. Rebuild the agent image (`make lever-image` or `make lever-image-slim`,
  then any instance image built from it) and recreate the manager on it with `lever up --fresh
  --keep-conversation`. Doctor's *agent lever version* row says so.

- **Rename `scionlocal/<name>` to `lever.local/<name>` in `lever.yaml`:** `manager.image`,
  `workers[].image` and any `security.allowed_image_registries` entry that allowed it. Rebuild the
  image (`make lever-image` or `make lever-image-slim`), and build an instance image `FROM
  lever.local/lever-claude:<arch>`. An `image_tar` archive must carry the
  `lever.local/<name>:<arch>` tag: tag the image with it and save the archive again. A manager still
  running on the old name fails doctor's *manager image* row until `lever up --fresh
  --keep-conversation` recreates it.

- **A manager or worker created by an older lever on an unqualified image name, or with none,
  must be recreated** (doctor's *manager image* row lists them). For the manager run `lever up
  --fresh --keep-conversation` once; plain `lever up`, `lever apply`, conversation restores, new
  conversations and the broker's re-enrol refuse it until then. After upgrading, recycle each
  such worker with `lever worker recycle NAME` (or `lever worker purge NAME --force`, then `lever
  worker start NAME`); until then the broker refuses to resume, heal or wake it, and an autostart
  of it only warns. Set `manager.image` if your `lever.yaml` leaves it out. The first apply sets
  the hub's image registry to `lever.local`.

- **Fix any config that load now refuses** (see Security): bind each `caveat_param` constraint
  key directly to its argument, and spell each image name one way, so `x:arm64` and
  `docker.io/library/x:arm64` are not both in `lever.yaml`.

- **The new operator verbs and the gateway's new checks need this release's broker.** `lever
  apply` or `lever up` restarts the broker when its version changes.

- **Service hosts are optional:** nothing changes until `broker.service_hosts` is set. To add
  one, run `lever service-host init <config>` on the other machine and put the fingerprint it
  prints in a `broker.service_hosts` entry; run `lever service-host pair <name>` on the lever host
  and put that fingerprint in the service host's `client_fingerprint`; start `lever service-host
  serve <config>` there, then run `lever reload` (see the service hosts guide).

- **Host programs that called `/operator/wake` must run `lever worker resume NAME`** (or POST
  `/operator/worker/resume` without `for`). Run `lever reload` after upgrading: a broker of the
  last release refuses the chat page's new wake request (it names no worker it knows), so the wake
  fails until the broker runs this release.

- **Remove `remote.login_port` from `lever.yaml`** if it is still there: it is now ignored without a
  warning. A leftover `.lever-state/chat-ledger.jsonl`, `chat-ledger.jsonl.1`, `guest-boot.json`
  or `<tree>/.lever-manifest.yaml` holds nothing lever reads and can be deleted.

- **An agent whose session record predates 0.33.1 refuses contacts** until it starts fresh
  (`lever up --fresh` for the manager, `lever worker new-session` or a recycle for a worker).

- **A broker started by a lever older than 0.36.0** is refused by `lever up` and `lever apply`:
  run `lever stop`, then `lever up`.

## [0.51.0] - 2026-10-19

### Changed

- **The sizing guide says what fixes the async page fault panic.** "Host injected async #PF in
  kernel mode" comes from the host swapping the VM out, which 0.50.0's no-swap start and
  `no-kvmapf` address; `manager.resources` is still recommended on a nested-virt dev instance so
  that a guest out-of-memory kill stays inside the manager's container.

### Removed

- **The `lever-tool-fizzy` broker tool.** It is no longer built or released. An instance config
  that names it must drop the tool and its grants; a ticket board can be wired in as an external
  broker tool instead. Config load now refuses a `broker.tools` entry that runs `lever-tool-fizzy`.

### Fixed

- **`lever --version` no longer names a wrong commit when built in a git worktree.** Go's own VCS
  stamping looks for the first `.git` directory above the source, so `make install` in a worktree
  inside another checkout stamped that checkout's commit, dirty state and last tag. In a worktree
  `make install` now builds `lever` without VCS stamping, so `--version` shows the binary's hash
  (`0.51.0 (bin …)`) instead. Builds from an ordinary checkout and release builds are unchanged.

- **The chat page's New conversation no longer reports a fast, successful run as an error.** The
  page watched the list for the manager to go down and come back up, and lever can stop and start
  it within a second, between two reads: the page then never saw it down and said, in red, that
  it "has not gone down yet" while the run had finished. The page now follows the run itself: the
  route's answer carries the run's id, and the page reads the run's state from
  `POST /lever/api/new-conversation/status` until lever says it ended. On success it names the old
  conversation's backup id; it shows red text only when lever refused or the run failed. A second
  New conversation while one runs is refused as `in-progress`. The status route takes the same
  operator login and page origin as the button; contacts get nothing new (lever#241).

- **A tool call whose backend is down gets a clear 503, and the broker logs it (lever#234).** A tool
  server that refused or dropped the connection gave the agent a `502` with an empty body, and the
  error went only to `broker.out.log`. The gateway now answers `503` with `tool <name>: backend
  unavailable; try again later`, which names the tool but never the backend address. Claude Code
  keeps the server connected, so the next call works once the backend is back; a restarted backend's
  own `404` for an unknown session still reaches the client, which opens a new session. `broker.log`
  gets one `decision=error detail=gateway.backend_unavailable` line per tool per minute, with the
  backend's `host:port`, the error and a `suppressed` count. `GET`, `DELETE` and any other method
  but `POST` now get `405` with `Allow: POST` instead of `400`, which the MCP client treats as "no
  SSE stream" rather than an error. The gateway also drops an `Upgrade` header, so an allowed
  message can no longer open a raw tunnel to a backend that accepts upgrades. The client-cert
  identity check still runs first, and a `POST` still passes the capability check before anything
  reaches the backend.

- **One `lever stop`, then `lever up`, is enough to apply `no-kvmapf` after the upgrade.** The
  crash-recovery step writes the kernel command line only once the VM is up, so the first start
  after 0.50.0 booted without it and reported a reboot pending: the setting took a second restart.
  Now, when the bring-up started the VM itself (it was stopped, or new) and `grub.cfg` already
  holds parameters the running kernel lacks, lever reboots the guest once before it provisions
  anything in it (`limactl stop`, then the same start, in the no-swap scope where it applies) and
  prints `jail: rebooted the guest once to apply no-kvmapf`. A new `guest_kernel: hwe` kernel
  boots in the same reboot. At most one reboot per bring-up; a VM that was already running is
  never rebooted and still reports the reboot pending. A stop that fails while the VM still runs
  leaves it running with the pending line; any other failure fails the bring-up, and the next
  `lever up` starts the VM with the parameters.

- **What the guest hardening scripts report is bounded.** The `jail: warning:` and `jail: reboot
  pending:` lines quote text from the guest, such as a kernel version. Each quoted line is now made
  safe to print where it is read (escape sequences, control characters and bidi or other invisible
  characters removed or replaced), not only when it is printed, and is cut to 300 characters. A
  report shows at most 16 lines of each kind and says how many more it left out. The first line of
  `limactl`, `loginctl` or `systemd-run` errors that bring-up messages quote is bounded the same
  way.

- **Guest output and the guest's run user can no longer be used against the host.** A compromised
  guest root could stream output without end into `lever up`, which held all of it in memory. The
  guest commands that provision and harden the VM (the guest hardening scripts, the provisioning
  steps, the warm-path probe, the hub key install, the host alias lookup, `limactl start` and
  `stop`, and the jail image commands) now stop at 8 MiB on stdout or stderr: the command is killed
  and its step fails with an error that says the output passed its limit. The run user and uid the
  guest reports are checked before use: a user name must be letters, digits, `_`, `-` or `.` (up to
  32, starting with a letter or `_`), and the uid a plain decimal number other than 0; anything
  else stops the bring-up. Guest stderr quoted in a bring-up error, an unrecognised `uname -m`,
  unparsable `limactl --version` output, the Lima start progress lines and the guest firewall
  listing an egress error quotes are made safe to print and cut to a few hundred characters.

- **The broker's certificate heal of the manager acts only on the container it resumed.** The heal
  lets go of the lifecycle lock before it waits for claude, and another command can replace the
  manager's container in that time. It now notes podman's id of the container it resumed, and
  after the wait does nothing more (no mount check, no suspend) unless podman still shows that
  container; when podman cannot give the id, it keeps the lock to the end.

- **The remote proxy step fails when the new proxy never starts serving.** Another process holding
  the remote port (a proxy an older run leaked) could answer the bring-up's check before the new
  proxy failed to bind, and apply only warned. A new proxy that never records itself in
  `remote.pid` now fails the step and is stopped. A proxy that runs but stamped a config edited
  during the apply stays a warning, as before.

### Security

- **A tool call reaches only its backend's MCP path.** The gateway forwarded whatever path an agent
  put after `/mcp/<tool>/` to the tool's backend, so an allowed MCP message could reach any other
  route on that `host:port`, such as an admin or metrics endpoint. Every request now goes to the
  backend's configured path and query (`/` for a `backend` without a path, as before); the agent's
  query string is dropped, and so are headers that some servers read as the real path or method
  (`X-Original-URL`, `X-Rewrite-URL`, `X-HTTP-Method-Override` and the like, and every
  `X-Forwarded-*` but `X-Forwarded-For`). Any other path under `/mcp/<tool>/` gets `404` and is
  logged as `decision=deny detail="path not allowed"`; it never reaches the backend. A caller
  without a valid client certificate still gets `403` on every path under the tool route. Agents
  already use `/mcp/<tool>/`, so nothing changes for them.

- **`lever up --fresh` no longer stages the new manager's enrolment ticket while the old manager's
  container can read it.** The mint step wrote the single-use ticket into the tree before the old
  record was deleted. The tree is the old manager's mount and the ticket is bound to the manager
  identity both share, so the manager being discarded, still running, could redeem it first and
  enrol as the new one. Under `--fresh` the ticket is now minted and staged only after the record
  is gone and podman shows no container by the manager's name; a container with no process in it
  is removed first (by id, never forced). If podman still shows the container after 30 seconds, or
  cannot say, `lever up --fresh` fails with no ticket staged and no manager created: run it again
  once the container is gone. The fresh start lever makes on its own for a manager with no
  conversation waits the same way before it re-arms the broker. Podman's output in this check is
  capped and its error text bounded.

- **Staging an enrolment ticket no longer writes through whatever the manager left at
  `.lever/bootstrap.json`.** The host and the broker rewrote the file in place, and the tree is the
  manager's to write. A hard link there to a file in a worker's directory put the manager's next
  ticket into that file, a FIFO made the staging hang for ever while lever held the lifecycle lock,
  and a directory broke it. The ticket is now written to a new temporary file in `.lever` and
  renamed over `bootstrap.json`, which replaces the entry without opening it; a symbolic link at
  `.lever` or above it in the tree is refused, as is a directory at `bootstrap.json`. The minted
  ticket is also now the only manager ticket that still enrols: one a certificate heal staged
  earlier in the broker's life no longer does.

### Upgrade

- **Drop the fizzy tool before you upgrade.** Remove its `broker.tools` entry and its `fizzy`
  grants (in `manager.obtain` and any worker's), or config load refuses the instance. If you
  installed with `make install`, delete `lever-tool-fizzy` from `$PREFIX` (default
  `~/.local/bin`); the Homebrew cask removes it on upgrade.

- **The first `lever up` on a stopped Lima VM after the upgrade reboots the guest once.** On an
  x86_64 guest whose `grub.cfg` holds `no-kvmapf` but whose running kernel lacks it, the bring-up
  runs `limactl stop` and starts the VM again before it provisions anything, so that start takes
  longer. It prints `jail: rebooted the guest once to apply no-kvmapf`. A VM that is already
  running is not rebooted and keeps reporting the reboot pending: run `lever stop`, then
  `lever up`.

- **External tool backends get every call on the path in `backend`.** The gateway sends each call
  to the path and query configured in the tool's `backend` (`/` when it has none) and drops the
  agent's query string. Any other path under `/mcp/<tool>/` gets `404`, and any method but `POST`
  gets `405`. A server whose MCP endpoint is on a subpath (such as `/mcp`) must name that path in
  `backend`, for example `http://127.0.0.1:8080/mcp`.

- **A down tool backend now answers 503, not 502.** The error is logged in `broker.log` as
  `decision=error detail=gateway.backend_unavailable`, not in `broker.out.log`. Update monitoring
  or scripts that look for `502` or read `broker.out.log` for these failures.

- **`lever up --fresh` can now fail closed.** When podman still lists the old manager's container
  30 seconds after the delete, or cannot say, the command stops with "lever could not confirm that
  the previous manager's container … is gone": no ticket is staged and no manager is created, and
  the manager record is already gone (any conversation was backed up first). In the guest, as the
  jail user, check `podman ps -a --filter name='^<project>--<manager>$'`; once podman no longer
  lists it (`podman rm -f <project>--<manager>` removes one that keeps running), run
  `lever up --fresh` again.

## [0.50.0] - 2026-10-19

### Added

- **`--wait <duration>` on every command that changes an instance.** While another lever command
  holds the instance's lifecycle lock, `lever up`, `apply`, `reload`, `stop`, `destroy`,
  `acceptance` and `conversation new`, `restore` and `backup` exit `6` at once, naming the holder,
  as before; with `--wait 5m`, say, they wait up to that long for it to finish, saying once what
  they wait for, and only then exit `6`. Use it in scripts and scheduled runs. A new conversation
  from the chat page now waits up to 3 minutes and the daily reset up to 10, instead of failing
  and trying again 10 minutes later. Either one starts nothing when the jail is not up once it has
  the lock (after a `lever stop` it waited behind, say): it exits as "not running".

- **Recent activity on the chat page (lever#232).** An operator's chat has a new header button
  (the pulse line) that opens a read-only panel with the last lines of the agent's terminal, so a
  phone shows what a "working" agent is doing without the hub's terminal view, which cannot scroll
  back on a touch screen. The proxy runs one fixed `tmux capture-pane` through the hub's exec
  route with the operator login's own hub session (the `agent.attach` the Terminal link already
  uses), cleans the text of escape sequences and control and format characters, and bounds it to 400 lines and
  64 KiB; the page writes it as text. Contacts get no button, and the route
  (`POST /lever/api/agents/<name>/activity`) refuses them; it takes the page's own origin, a
  running agent, and one read per agent every 2 seconds.

- **`lever worker resume NAME [--json]`: resume a worker from the host (lever#235).** It resumes a
  declared worker that is not running (suspended, stopped, completed, or in phase `error`, with a
  forced resume) through the broker's operator socket and waits until it is live: the manager's
  `agent resume` verb, with the same checks and per-worker lock, run by the host operator. A running
  worker is left alone. It cannot resume the manager or start a worker with no record. Exit codes
  `0`, `3`, `4`, `8`, `10`, `11`, `75` and `--json` reasons are in the CLI reference. Operator
  socket only; no new authority for the manager or any worker.
- **Machine-readable refusal reasons (lever#239).** Worker refusals on the operator socket (and the
  manager's worker resume) carry an `X-Lever-Reason` header, and `X-Lever-Phase` where the phase
  matters, with stable names listed in the CLI reference. The text bodies are unchanged.

### Changed

- **`lever up` applies config changes: every `up` runs the whole bring-up, as `lever apply` does,
  then attaches.** `up` used to look at the manager first: when the hub had survived (`lever stop
  --keep-vm`, a guest that restarted under a running hub) it kept or resumed the manager on a path
  of its own, and left a changed config "for `lever apply`" (a changed `remote:` config kept the
  proxy down until then). Each fix to the bring-up had to be made on that path too. Now `up`
  converges the instance on `lever.yaml` as it is now (the hub, lever's hub identities, the
  broker, the images, the manager and the remote proxy) and then attaches, so an edited config
  takes effect at the next `up`. Before it starts, `up` says when the config or the lever binary
  changed since the last bring-up. A step whose own check finds it done is skipped: a broker of
  this binary and config, a hub started with these settings, an image already loaded. The image
  warm-up, which can take minutes on a large image, now runs only when no finished warm-up of the
  same image archive and lever binary is recorded and the jail still holds the image. The
  security fences (removed logins, the hub's runtime and registry pins, unrecorded hub tokens) run
  on every `up`. A manager record that is gone is created again, as `apply` does. `lever apply`
  is `up` without the attach.
- **At most one hub restart per bring-up, and a hub lever starts must have its runtime broker
  online.** A bring-up could restart the hub twice: once for its auth settings and once more to
  pin scion's experiments. lever now pins the experiments before the first restart, so that
  restart takes them, and restarts again only to turn conduit on for `lever ssh`, which needs the
  restarted hub's proof. After lever starts the hub, the step waits up to 5 minutes for its
  runtime broker (2 after a restart) and fails if it does not come online, naming what the hub
  last listed or the error it last answered, instead of going on and failing the manager's start
  later. lever asks the hub as lever-admin: the scion CLI it asked before holds no token on the
  first `lever up`, and the controller token sees no broker, so that wait never saw one and always
  ran out its time.
- **lever's lifecycle record is `.lever-state/lifecycle.json`.** It holds the guest boot the
  manager last ran in (formerly `guest-boot.json`, taken over and removed on the first write), the
  image warm-up records and the last full bring-up. Only the command holding the lifecycle lock
  writes it; `lever destroy` removes it; with the state directory inside the tree lever neither
  reads nor writes it. A record lever cannot read counts as none: a manager left running in an
  ended VM boot is still recognised by its container's start time. A warm-up record lever cannot
  remove before it reloads an image fails the load, so it never vouches for the new image. The remote proxy's `remote.stamp` now has a single writer, the proxy.
- **`lever attach`, `lever conversation backup` and `lever acceptance` take the lifecycle lock.**
  `attach` holds it only while it detaches other terminals and stages its token, waiting up to 2
  minutes for another command by default; the attach itself holds no lock. `lever destroy
  --machine` naming the instance's own machine takes it too. The broker's certificate heal of the
  manager lets go of the lock once the resumed manager's mounts are checked, before it waits for
  claude, which can take minutes.

- **One lifecycle for the manager.** `lever apply`, `lever up`, `lever conversation new` and
  `restore`, `lever stop`, and the broker's certificate heal and hub token reset of the manager now
  all create, resume, suspend and recreate it through one function, which takes the lifecycle lock,
  reads the manager once and decides from that reading. The decisions are the ones each command
  made before, except for the fixes below.
- **`lever msg send` to a worker that is not running exits `9`** (it exited `1`), with nothing
  sent, so a host program can resume the worker and send again. Its refusal text now names
  `lever worker resume NAME` instead of asking the manager to resume the worker, and a broker
  refusal is printed as the broker's text without the `POST …: status 409:` prefix. A manager
  that is not running also exits `9`. `lever directive send` to a worker that is not running
  names `lever worker resume NAME` the same way.

### Fixed

- **The Lima VM stays out of host swap, and its guest kernel no longer uses KVM async page faults
  (lever#240).** A Linux host had swapped 19 GiB of the 24 GiB VM out; a nested VM start touched
  those pages, and guest tasks (`claude`, a nested QEMU, `ssh`) sat in D state in
  `kvm_async_pf_task_wait_schedule` for over an hour, waiting for a "page ready" notice that never
  came. On a Linux host every bring-up (`lever up`, `apply`, `conversation new`) now starts a
  stopped VM inside `systemd-run --user --scope --property=MemorySwapMax=0`, when your user lingers
  (`loginctl enable-linger`; without it the user manager would kill the VM at your last logout) and
  a probe scope really gets `memory.swap.max` 0; otherwise the VM starts as before and apply warns
  why. New `host_swap: true` keeps the old start without the warning. A running VM gets the limit at
  its next start (`lever stop`, then `lever up`), and each bring-up says so until then. The guest
  crash-recovery GRUB drop-in adds `no-kvmapf` on x86_64 guests, so a fault on swapped-out memory
  stalls the vCPU instead of parking a task for good; existing VMs get it on the next apply or up,
  which reports a reboot pending. New doctor rows: *VM host swap* (the QEMU process's `VmSwap` and
  cgroup `memory.swap.max`; warns above 1 GiB or while the host may swap the VM) and *guest async
  page faults* (tasks stuck in that wait, sampled twice 5 s apart, and the kernel's hung-task
  traces; fix: `lever stop` or `limactl stop -f`, then `lever up`). *guest crash recovery* also
  warns while an x86_64 guest runs without `no-kvmapf`.

- **`lever-manager watch` no longer dies on a passing broker error (lever#233).** One failed poll
  (for example a 502 "inbox unavailable" while the broker could not resolve the manager's agent
  id) ended the watcher for good, and the manager stopped getting worker events without noticing.
  A poll the broker does not answer, or answers with 5xx, 408 or 429, is now logged to stderr and
  retried, waiting twice as long after each failure in a row, up to a minute, and the
  `--interval` again once a poll succeeds. A 4xx refusal, a bad bootstrap or identity, a
  certificate either side rejects, a body that does not decode, and an events-file error still
  end the command. `--interval` below 1 is refused.

- **No enrolment ticket for a manager record lever refuses to keep.** The mint step staged the
  manager's ticket in the tree before start-manager checked the record's stored role, so a record
  lever then refused (one a roles-aware scion reads as full authority) could still read a fresh
  ticket. The role check now runs first, and a refused record gets no ticket. `lever up --fresh`,
  which discards the record, is not affected.
- **`lever up` and `lever apply` bring back a manager whose container died under a record the hub
  still reads running.** They kept such a record and then refused it ("its container is ... —
  `lever stop` then `lever up` resumes it"); only a VM restart under the manager was recovered.
  Now, when podman shows the manager's container exited, stopped or gone, they suspend and resume
  it, keeping the conversation. A container podman lists as `created` (a start under way) does not
  count, and a suspend that does not take is still refused by the liveness gate.
- **`lever up` on a manager the hub still runs gets the whole start-manager step.** When the hub
  survived (`lever stop --keep-vm`, a guest that restarted under a running hub), `up` resumed or
  kept the manager on a path of its own. It now runs what `apply` runs for the manager: the wait
  for the runtime broker and its retry, the workers' session heal and the mount and settings
  warnings. A running manager is gated as `apply` gates it: a container column the hub leaves blank is waited
  on, and refused if it stays blank.
- **The broker's certificate heal of the manager waits for the manager to come up.** The bounce
  read the tree mounts back but did not check that claude started. It now passes the same liveness
  gate as `lever up` before it is audited as healed; the heal's bound grows from 9 to 13 minutes. Since the manager can make such a
  heal last minutes, `lever stop` no longer refuses while the broker holds the lifecycle lock: it
  stops the broker first, which ends the hold. A `lever revoke` that lands while
  the heal waits for the lifecycle lock now stops it, as it already did for workers, and the
  manager's hub token reset is skipped when the manager no longer runs once the lock is held.

- **The first `lever up` after a VM reboot no longer fails because a stale hub pid file names a
  reused pid.** After a reboot, `~/.scion/server.pid` still names the hub's old pid, and scion
  counts any live process with that pid as a running hub. lever removed such a file only when the
  pid was alive at its own check; a pid that a new process took a moment later (a reboot repeats
  the pid sequence, so this can be lever's own `scion server start`) made scion answer "already
  running" and start nothing, and `up` failed with "no scion server is running in the jail any
  more" and nothing new in `server.log`. lever now also removes a pid file that names a dead pid,
  checks an "already running" answer against a live scion server, and starts a hub that exited
  during start-up (or was falsely reported running) once more after 3 s. A second failure ends the
  step, and the error quotes what each attempt added to `server.log` (redacted, made safe to
  print), or says it added nothing. (lever#231)
- **`lever up` brings up the host broker when it only resumes the manager or finds it running.**
  These two paths skip `apply`, and so never started or checked the capability broker: a broker
  that had died under a live hub stayed down, and the manager and its workers had no tools, until
  the next `lever apply`. They now run apply's broker step: a broker that is not serving is
  started, a healthy one of this binary and broker config is kept, and one of another binary or
  config is restarted. A broker started this way has its manager enrolment ticket minted and staged
  at once, as `apply` does, so its single-use latch is never left open.
- **A manager that `lever up` resumes can re-enrol after its certificate lapsed.** The manager's
  short-lived certificate cannot renew while it is suspended, and its boot re-enrols only with an
  unspent enrolment ticket. `lever apply` stages a fresh one before every resume; `lever up`'s own
  resume did not, so a manager suspended past its certificate's life came back with no tools. `up`
  now re-arms the broker's ticket before it resumes the manager, as `apply` does.
- **`lever conversation new`, `lever conversation restore` and the broker's certificate heal of the
  manager record the guest boot.** lever keeps the guest boot the manager last ran in, to tell a
  manager record a VM restart left behind from a live one. `apply` and `up` recorded it; these three
  start the manager too and did not, so a later `lever up` could compare against an older boot.
  Each now records the boot once the manager passed its checks.
- **`lever destroy` and the broker's hub token reset of the manager take the lifecycle lock.**
  `destroy` tore the jail down while an `up`, `apply`, `stop` or new conversation could be acting on
  it, and the broker could reset the manager's expired hub token in the middle of a new
  conversation or a stop. `destroy` from the instance root now holds the lock for the teardown and,
  while another command holds it, exits `6`, names that command and its pid, and destroys nothing.
  It stays the last resort: `lever destroy --force` destroys the jail anyway, after a warning that
  names the holder, for a command that is stuck (a `lever stop` hung in the guest), and also when the
  lock cannot be taken at all. The broker's
  reset of the manager's token is skipped while the lock is held, as its certificate heal already
  was, and retried at the next check.
- **The broker's certificate heal of the manager gets past a hub stop claim.** When the manager's
  certificate lapses the broker bounces it so its boot re-enrols. That resume did not have the
  stop-claim recovery `lever up`, `apply` and `conversation restore` gained in 0.42.0, so after a
  VM power-off during a manager start the heal failed on every lapse with the hub's
  `start_in_progress` refusal. It now resumes through the same recovery: it removes the manager's
  own container, by the name lever derives, only when podman shows no process in it and a second
  look shows it unchanged, and retries for about three minutes; when the claim stays held its audit
  line names the claim and the fix. Only the manager's own lapsed certificate starts this bounce.
  Worker resumes are still not covered: the manager asks for those.
- **`lever apply` revokes the controller's hub tokens that lever did not record (lever#229).** On an
  instance migrated to 0.39 or later, PATs an older lever minted before it kept token records stayed
  valid with the controller's authority, and doctor's *hub identities* row stayed red: the 0.39
  re-mint revoked only tokens it had a record of, and the documented fix (`scion hub token revoke`)
  cannot work, since a token cannot manage tokens. Every apply now lists the controller's tokens,
  as the controller through lever's assertion, and revokes each one lever neither recorded
  (`controller.pat.json`, `remote.pat.json`, the `lever ssh` records) nor holds, printing its id and
  name, never its value. On a migrated hub the controller is scion's dev user, so this also revokes
  any PAT minted as that user by hand (with the scion CLI, say): each carries the controller's
  authority. It tells the tokens it holds by the prefix the hub lists of each against
  `controller.pat` and `remote.pat`, so the tokens lever uses are never revoked, recorded or not;
  a `lever ssh` token still in its life is left alone, and a token listed without a prefix is
  reported, not revoked. It revokes nothing, with a warning, when it cannot read its own records or
  token files, when the controller assertion does not resolve to the recorded controller, or when
  the hub's list does not show the controller token lever holds. Doctor's row now names
  `lever apply` as the fix.

### Deprecated

- **The broker's `/operator/wake` route, for host programs.** Use `lever worker resume NAME`. The
  route works exactly as before (the remote chat page uses it) and now answers with
  `Deprecation: true` and a `Link` to `/operator/worker/resume`. It stays at least until the
  release after this one; any change to it will be announced here.

### Upgrade

- **Jail ABI 6.** `internal/scion`, which `lever-manager` imports, changed (the hub start and the
  shared wait code), and so did `internal/bridge` (the watcher's retry, lever#233). Rebuild the agent image
  (`make lever-image` or `make lever-image-slim`, then any instance image built from it) and
  recreate the manager on it with `lever up --fresh --keep-conversation`. Doctor's *agent lever
  version* row says so.

## [0.42.0] - 2026-10-16

### Added

- **lever keeps the Lima VM's console logs across VM restarts.** Lima recreates `serial*.log` and
  `ha.stderr.log` on every VM start, so a `lever stop`, `lever up` after a guest kernel panic lost
  the trace. Before `lever apply` or `lever up` starts a stopped Lima VM, lever now copies them to
  `.lever-state/guest-logs/<UTC time>/` (0700, files 0600, the last 4 MiB of each, links never
  followed). Sets holding a panic line are kept apart as `-panic` sets, the 5 newest of each kind.
  An apply against a running VM whose console shows a panic saves it once per VM run and warns.
  Nothing is saved when the state directory is inside the agents' tree. Doctor's new
  *last guest boot* row warns when the previous guest boot ended without a clean shutdown, and
  prints the first panic line of the newest saved set, sanitized and bounded. (lever#224)
- **A new conversation for the manager once a day (lever#222).** `manager.daily_reset: "HH:MM"`
  (24-hour, host local time) has the broker run `lever conversation new` at that time each day,
  with its backup and boot prompt, while the manager is running. It never interrupts a turn: a
  manager that is busy, not running, or under another change (the conversation lock) is tried
  again every 10 minutes for 2 hours, then the day is skipped; a failure is not retried. The day
  is claimed in `.lever-state/daily-reset.json` before the run, so it runs at most once a day
  across broker restarts and clock changes; a time the clocks skip runs at the first minute after
  the jump, a time that happens twice runs at the first, and a host asleep at the time runs it on
  waking if still within the 2 hours. The new session counts for the contact gate as one started
  from the terminal. `lever doctor` gains a *daily reset* row (next due, last result; a warning
  after a failure or a skipped day); the daily runs leave no bring-up record. The manager can hold
  a day's reset off (busy, stopped) or make it fail, never start one or change the schedule. Off
  with the state directory inside the tree. A new hidden exit code `7` from
  `lever conversation new --by daily` means the manager was not running.
- **Opt-in `lever ssh` and VS Code Remote-SSH into an agent, over scion's hub relay
  (lever#208).** `ssh.enabled: true` in `lever.yaml` asks for it; it needs a scion whose hub has
  the conduit controls (`server.hub.conduit.disable_ssh`, `deny_ports` and
  `disable_ssh_socket_forwarding`) and agent images built from one. lever tells by behaviour: the
  jail's scion must accept those settings (`scion config validate` on a scratch file) and each
  agent image's `sciontool` must read `SCION_CONDUIT_POLICY`. The scion lever pins today has
  neither, so on it nothing changes: apply keeps conduit pinned off and warns, `lever ssh`
  refuses, and doctor's new *lever ssh* row says why; a scion pin bump turns it on. On a scion
  with the controls the hub always starts with lever's conduit policy in its environment (not in
  `settings.yaml`, which agents can rewrite): port 8462, each agent's lever gateway, and
  `ssh.deny_ports` denied to every tunnel, port proxy and SSH forward, SSH socket forwarding off,
  and SSH itself off unless `ssh.enabled`. With ssh on, apply turns `hub.conduit` on as
  lever-admin only after reading the policy back from the running hub, restarts the hub, reads it
  back again and checks conduit is served, and turns it off again (with a restart) when any of that
  fails; the other experiments stay off. `lever ssh NAME` runs your `ssh` with none of your ssh
  config and agent, X11 and port forwarding off; its ProxyCommand, `lever ssh --proxy`, runs `scion
  tunnel --stdio --ssh` through the jail runner (no port forward), with a 12-hour token it mints as
  lever's controller per connection (`agent:attach`, `agent:port_access` and two reads, the
  instance project only) and revokes at the end, and pins the agent's host key in
  `.lever-state/ssh/known_hosts`. `lever ssh-config` prints Host blocks for VS Code and the
  settings it needs (`remote.SSH.localServerDownload: always`, `remote.autoForwardPorts: false`).
  The remote proxy still refuses conduit to every web login. Every apply, ssh on or off, also drops
  a `server.hub.conduit` block from the jail's `settings.yaml` (lever never writes one, and agents
  can write that file), in any case, as some of scion's readers match keys in any case, and
  restarts the hub when it did. A `server` or `hub` key on that path spelled in another case or
  repeated, or a key there that is an alias, a complex key, `!!binary` or a merge key, fails the apply. See the
  new SSH and VS Code guide.

### Changed

- **The lever-dev example runs on the slim image with resource limits.** Its `manager.image` is
  `lever.local/lever-dev-claude-slim:amd64` and it sets `manager.resources` to 18 GiB and 6 CPUs,
  so nested VMs and Go builds in the manager hit the container's limit before the guest's.

### Fixed

- **`nested_virt` keeps `/dev/kvm` usable after udev restarts (lever#230).** lever's udev rule set
  the mode only when the device was added, so each time `systemd-udevd` started (every boot, and
  when an unattended upgrade restarted it) the stock rule's 0660 applied to the static node and the
  manager lost KVM: nested Lima VMs failed with "Could not access KVM kernel module: Permission
  denied". The rule now carries `OPTIONS+="static_node=kvm"`; the next `lever apply` rewrites it.
- **`lever up` starts the remote-access proxy when it only resumes the manager.** After a VM
  or host restart, `up` resumed the manager without `apply`, and so never started the proxy: the
  chat page stayed down until the next `lever apply`. An `up` that resumes the manager or finds it
  running now starts the proxy when it is not serving and leaves a serving one alone. It starts
  it only when the stamp the proxy left records this lever binary and the current `remote:` config,
  so a changed config or an upgrade still waits for `lever apply`, and so does turning remote
  access back on (an apply with it off removes the stamp); a running proxy with an older config is
  not restarted. With the state directory inside the tree, where an agent could write the stamp,
  `up` starts no proxy and warns to run `lever apply`. When the proxy cannot start, `up` succeeds
  and warns at the end with the fix. (lever#225)
- **No false "reboot pending" when a GA kernel update lands under `guest_kernel: hwe`.** The
  check compared the running kernel with `/boot/vmlinuz`, which names the kernel installed last,
  so an `unattended-upgrades` update of the GA 6.8 kernel on a guest running the HWE 7.0 kernel
  reported a reboot that `lever stop` and `lever up` could never clear: grub boots the newest
  kernel. Apply, up and doctor now compare with what grub boots next: the first entry of
  `/boot/grub/grub.cfg` while grub's default is entry 0, otherwise the newest `/boot/vmlinuz-*` by
  version. The GA metapackage is deliberately not held, so the fallback kernel stays patched.
  (lever#226)
- **`lever up` gets past a hub stop claim that a VM power-off left behind (lever#223).** When the
  VM went down while the manager was starting, the hub turned the start it could not confirm into
  a stop claim, which it releases only once the broker reports the container gone or exited. After
  the reboot podman listed the manager's container as `Created`, which the hub counts as running, so
  every `lever up` failed with `start_in_progress: A stop is in progress for this agent` and said
  that running it again would clear a transient failure, which it never did. Now, when the manager's
  resume (in `lever up`, `lever apply` and `lever conversation restore`) gets that refusal, lever
  asks podman for the manager's container, by the name lever derives from the project and the
  manager, and, only when podman reports it with no process in it (created, exited or stopped)
  and a second look 5 s later (30 s for created, which is also the state between a create and its
  start) shows the same container id in the same state, removes it by that id without `--force`,
  and retries the resume for up to about three minutes while the hub releases the claim. A running
  or paused container, or one that changed between the looks, is never removed. The container is
  removed without a copy: its writable layer (files written outside the agent home and the tree,
  such as packages installed by hand) is lost, as with any scion resume of a container that is not
  running. The conversation lives in the agent home, a bind mount, and is not touched. When the
  claim stays held, the error says why and gives the fix by hand, not "a transient failure
  clears". `lever doctor`'s *manager agent* row names a stopped, suspended or error record over a
  `Created` container as this state, with the fix. Workers are not covered: the broker resumes them, and lever does not remove containers on that path.

### Docs

- **The sizing guide recommends `manager.resources` for a manager that runs heavy work.** A
  manager that runs `nested_virt` or large builds should have a memory (and CPU) limit, so an
  out-of-memory kill stays inside its container rather than pressing on the whole guest, its hub
  and the workers. The new section gives an example for a guest sized like `examples/lever-dev`
  (18 GiB and 6 CPUs on its 24 GiB, 8-CPU guest) and how to size the limit; the config reference links to it. (lever#227)

### Upgrade

- **Jail ABI 5, unchanged.** Only host code changed: no agent image rebuild. Run `lever apply`
  after upgrading; it restarts the broker, which `manager.daily_reset` needs. `ssh.enabled` has no
  effect until lever pins a scion with the conduit controls.

## [0.41.1] - 2026-10-15

### Fixed

- **A release publishes the Homebrew cask again.** GoReleaser accepts a repository token only as
  a bare `{{ .Env.NAME }}`, and refused the cask's templated token at the end of the 0.41.0
  release, after every asset was up, so the tap got no cask. The token is now
  `{{ .Env.HOMEBREW_TAP_TOKEN }}`; `skip_upload` checks `isEnvSet`, which GoReleaser applies
  before it reads the token, so a release without the secret still skips the cask. A new test reads
  `.goreleaser.yaml` and fails CI on a token GoReleaser would refuse, or on one whose upload is not
  skipped when its variable is unset. (lever#75)

### Upgrade

- **Jail ABI 5, unchanged.** Only the release configuration changed: nothing to rebuild or apply.

## [0.41.0] - 2026-10-15

### Added

- **The chat page can send dictation at once and read new replies aloud, per device.** A
  settings button (a sliders icon) in the chat header opens a small panel with the read-aloud
  voice, which moved there from the header, and two options that start off. "Send dictation at
  once" adds the transcription after any typed text and sends the box, but only to the chat that
  was open when the recording started; an empty or failed transcription sends nothing, and the
  mic shows a dot while it is on. "Read new replies aloud" reads each new agent reply that arrives
  while the chat is open, one after another, never the history; the first tap on the page lets
  it play, and a tap on a speaker or the mic stops it. Both are kept in the browser per login and
  change nothing the server allows.

### Changed

- **The chat page's header is icons, so it fits on a phone.** Back, Refresh, New conversation,
  Files and Terminal are icon buttons (inline SVG, each named by `aria-label` and `title`), and
  the read-aloud voice picker is in the new settings panel. On a
  360 px screen every control now shows on one line and the agent name and state shorten with an
  ellipsis; before, New conversation wrapped onto two lines, the voice menu took a third of the
  width and Terminal fell off the right edge. Files shows its open state by colour
  (`aria-expanded`) instead of the text "Hide files". New conversation still asks before it
  starts.

### Fixed

- **`lever attach` and `lever up` put the terminal back after the attach ends (lever#228).** The
  agent's tmux turns on mouse reporting, focus events, bracketed paste, extended keys, keypad
  modes and the alternate screen, and only turns them off when its client exits normally; an
  attach that died (a dropped connection, a stopped container, a crashed tmux) left the terminal
  printing escape sequences on a mouse scroll, with the cursor mid-text. The attach now runs as a
  child of lever (`lever attach` no longer replaces the lever process), and when it returns,
  however it ended, lever restores the terminal's line settings saved before the attach and writes
  a fixed sequence that turns those modes off. After an attach that did not exit 0 it also leaves
  the alternate screen, starts a new line and drops input queued for the dead client (mouse
  reports the shell would echo); after a clean detach typeahead is kept and the alternate screen
  is left alone, since leaving it again moves the cursor on some terminals. Nothing is written
  when stdout is not a terminal. `lever attach` still exits with the attach's own status (128+n
  when signal n killed it) and now also prints the error; `lever up` with a stdin that is not a
  terminal exits 1 when the attach fails, as on a terminal, instead of with the attach's status,
  which could read as one of `up`'s own exit codes.

- **The lever-dev example image keeps Playwright's Chromium where agents can run it.** It was
  installed under `~/.cache`, which scion's home mount hides at runtime; it now lives in
  `/opt/ms-playwright` (`PLAYWRIGHT_BROWSERS_PATH`). The image also installs gcc (for `go test
  -race`), jq, ripgrep, less and iproute2, so it works on the slim base, and `build.sh` takes
  `LEVER_BASE` and `LEVER_DEV_TAG` to build on `lever-claude-slim`. Only the example changes; the
  lever agent images do not ship a browser.

### Upgrade

- **Jail ABI 5, unchanged.** Only host code and the lever-dev example changed: the agent image
  and the manager need no rebuild. Reload the chat page after the upgrade.

## [0.40.0] - 2026-10-14

### Added

- **A release ships scion's web UI prebuilt, so remote access on its pin needs no Go or node
  (lever#205).** The release build also builds scion's web UI at the release pin, with the same
  `npm ci` and `npm run build` an apply runs, in a job of its own with a read-only token and no
  credentials or cache shared with the job that builds `lever`, and uploads it as
  `scion-web_<pin>.tar.gz` (a deterministic archive of a few MB, sourcemaps left out) beside the
  prebuilt scion binaries; its sha256 and size are embedded in `lever` with theirs. With `remote.enabled` and `scion.version`
  naming that pin, `lever apply` downloads it instead of fetching the module with Go and building
  it with node. The download follows the scion binary's rules: https only, from `github.com` and
  GitHub's release asset hosts, checked against the embedded digest and size before anything is
  unpacked; a mismatch stops the apply, and a download that cannot happen falls back to the source
  build. lever unpacks only directories and regular files under plain relative names (no links,
  devices, absolute paths or `..`), with its own modes and limits on the file count and sizes, and
  an archive that breaks those rules stops the apply too. The unpacked UI is cached by its digest.
  `lever doctor`'s *go toolchain* and *node toolchain* rows pass without Go and node when the
  download applies. `LEVER_SCION_DOWNLOAD=off` builds both from source.

- **A new conversation for the manager, from the host and from the chat page (lever#221).**
  `lever conversation new` backs the manager's conversation up, then starts the manager again in
  a new Claude session on the same record and image, which runs the boot prompt as
  `manager.prompt_file` holds it now (lever reads it before it changes anything and passes it to
  scion, which also stores it on the record), so a morning stand-up, or an edited prompt, no
  longer needs `lever up --fresh` and its two-minute recreate. lever suspends
  the manager for the backup (no backup, no change: the manager is resumed on its own
  conversation), then stops the record, because scion continues a suspended record with
  `claude --continue` and starts a stopped one in a new session, and then
  starts it with the usual resume checks. The real stop ends the old session, so the hub never reads
  the manager `stopped` over a running claude. A manager in the middle of a turn is left alone
  (exit 5) unless `--force`. `new`, `restore`, `up`, `apply`, `stop` and `reload` share one lock
  per instance: while one runs, the others exit 6 with nothing changed and name the command that
  holds it (none waits; `up` lets go before it attaches, and says so when a new conversation
  ends the attach). The broker's heal of an expired manager certificate skips while the lock is
  held, and a new conversation gives up after 20 minutes, so `lever stop` is never refused for
  longer. After
  the stop a failure leaves the manager down and names the backup; `lever conversation restore`
  puts the old conversation back at any time. An operator login on the chat page gets a **New
  conversation** button in the manager's chat: it asks first (and again before it interrupts a
  turn), runs `lever conversation new` on the host, once a minute at most, and follows the manager
  until it runs again; a draft in the box stays. Contacts never get it, and the route refuses
  them. Every request is in the proxy's audit log. The manager's skill gains a short section on
  keeping its continuity in files, since a new conversation starts without the old context.

- **A tagged release publishes a Homebrew cask, so `brew install stevegeek/tap/lever` installs
  lever.** The cask installs `lever` and the four host tools (`lever-tool-github`, `-fizzy`,
  `-whisper`, `-tts`) from the release archive on macOS (Apple Silicon and Intel), and clears the macOS quarantine flag
  on them, as the binaries are not notarized. The cask lists the Linux archives too, untested. GoReleaser pushes it to the
  `stevegeek/homebrew-tap` repository after the release assets are uploaded, with the
  `HOMEBREW_TAP_TOKEN` repository secret; without the secret, or for a prerelease tag, the release
  still succeeds and the tap is left alone. (lever#75)

### Changed

- **scion is pinned to `65531d7f`, its nightly-20261014.** The examples, the release's prebuilt
  scion, the Makefile's `SCION_VERSION`, the Lima e2e and the docs move from `b41cd6fe`. lever's
  calls to scion's CLI and hub need no change. One change on the scion side is visible: the
  jail's runtime broker now reads the runtimes, profiles, harness configs and image registry stored
  in the hub database on SQLite hubs too, so the copy there, whose runtime and registry lever's
  apply sets as `lever-admin`, wins over the jail's `settings.yaml` for every agent start. So do
  the profiles and any harness configs stored there. Only a hub admin can write them, except the
  active profile's runtime, which scion's loopback `PUT /api/v1/system/runtime` lets any jailed
  agent set (the known issue below); lever sets it back at every apply.
- **The agent image bakes Claude Code 2.1.300 (was 2.1.296).** The messages lever reads from
  Claude Code (a stale background session, no conversation to continue), its session records,
  the agent-view switch and the hook events lever uses are unchanged in 2.1.300. It fixes, among
  others, the first transcript entry after a resume being lost when a crash cut the transcript's
  last line short, deny rules for an MCP server whose name holds a double underscore, and 2.1.296
  running an approved tool call twice in a resumed headless session. It ships with the Jail ABI 5
  image rebuild below.
- **lever builds with Go 1.26.9 (was 1.26.4).** `go.mod`, `.tool-versions` and the lever-dev
  example image move to it. govulncheck found 17 standard-library vulnerabilities that lever's code
  reaches in 1.26.4 (HTTP/2 and HTTP/1 handling in `net/http`, `crypto/tls`, `net/textproto`,
  `net/url`, `encoding/asn1`), all fixed in 1.26.9. A Go 1.21 or later downloads 1.26.9 by itself
  unless `GOTOOLCHAIN=local`.

### Fixed

- **Resume and the stored-role check work again once agents carry long tasks.** Every hub call
  through the jail refused a reply over 64 KiB, and each agent record in the hub's agent list
  carries its full task text, so a project with a few long tasks could no longer be listed: `lever
  up` failed to check and resume its agents. Hub replies now have a cap per call: 1 MiB by
  default and 8 MiB for an agent list page. The agent list is read 50 records a page instead of
  500, still giving up loudly after 20 pages rather than act on a partial list, so a project of
  more than 1,000 agents (10,000 before) now stops `lever up` with that error; the capability
  read asks the hub for its compact view, which leaves out the task text (an agent's own status
  message stays in it, and scion does not limit its size: one agent can still fill a page, which
  stops `lever up` rather than letting it act on a partial list). curl stops a reply at the
  cap (`--max-filesize`) and lever kills a transfer whose output passes it, so a broken peer cannot
  make lever hold an unbounded reply; a reply over the cap is an error that names the call and
  the cap, never a truncated body. `lever doctor` has a new *hub agent list* row: it warns when an
  agent list page passes half the cap and fails when one passes it. (lever#220)

### Security

- **Two more scion experiments are kept off: chat thread groups and federation.** The new scion
  registers `hub.chat_thread_groups` (project-wide chat groups that agents can create and rename,
  shown to project members with read access) and `federation.project_visitors` (users of external issuers
  acting in projects, and short-lived credentials for peer hubs), both off by scion's default.
  Every apply now pins them off as `lever-admin` beside conduit and artifacts, and proves thread
  groups off with `GET /api/v1/thread-groups`; the federation experiment has no route a probe
  can read, so the hub's experiments answer after the write proves it, and doctor reports it from
  lever's record. `hub-experiments.json` now
  records which experiments lever looked for, and doctor's *scion conduit and artifacts* row warns
  when an older lever wrote it until the next apply. The remote proxy refuses
  `/api/v1/thread-groups*` for every login, and the new `POST /api/v1/auth/federation-token` falls
  under its refusal of credential routes.

### Upgrade

- **Jail ABI 5.** The agent image changed (Claude Code 2.1.300, sciontool and, in the slim image,
  scion from the new pin) and so did the Go version: rebuild the agent image (`make lever-image` or
  `make lever-image-slim`, then any instance image built from it) and recreate the manager on it
  with `lever up --fresh --keep-conversation`. Doctor's *agent lever version* row says so. The
  first `lever apply` installs the new scion pin in the jail.
- **The manager's skill text changed (lever#221),** so contacts' posts to the manager are
  refused until it next starts in a new session. The `lever up --fresh --keep-conversation` above
  does not lift it: the restored conversation keeps the record of the skill it started on. Run
  `lever conversation new` after it (or `lever up --fresh` without `--keep-conversation`) when
  contacts use the chat page.
- **`lever up`, `lever apply`, `lever stop` and `lever reload` now refuse to run (exit 6) while
  another of them, or a `lever conversation new` or `restore`, runs for the same instance
  (lever#221).** A script that ran two of them at once for one instance must run them in turn.

### Known issues

- scion's loopback `/api/v1/system/*` writers still run no permission check at this pin: any jailed
  agent can rename scion's dev user (`PUT /api/v1/system/identity`) or set the hub's runtime and
  image registry. lever's mitigations are unchanged (see the 0.39.0 security notes). scion's fix
  for the identity and workstation-settings routes landed after this nightly.

## [0.39.1] - 2026-10-14

### Fixed

- **An instance migrated from 0.38 with a remote login no longer fails every apply at the
  hub-identity step.** The ceiling the older lever wrote on a remote login's hub user names
  `user.list`, which the older scion's `hub-member` role carried and the pinned scion reserves:
  no hub user holds it, and scion lets an actor delete a constraint only when it holds every
  permission the constraint allows, so lever-admin's delete of the old ceiling came back 403
  (`insufficient_constraint_relaxation_authority`). lever now rewrites the user's own ceiling in
  place, which only needs authority over the permissions it adds, and needs no second name for
  it. A constraint it must remove and may not delete (a duplicate, or one on another hub user) is
  first narrowed by the permissions lever-admin lacks, which needs no authority, then deleted;
  one that still cannot go stays with a warning, as it only takes permissions away. An instance
  that kept the old ceiling beside a new one is cleaned up on its next apply. lever-admin gains no
  permission. The hubauth e2e now caps a remote login with the older lever before the migration.
- **The hub-identity step's runtime and registry writes survive a slow hub right after its
  start.** The `PUT /api/v1/system/runtime` as lever-admin could outlast its 20 s limit while the
  hub reloaded the broker's runtime, and the apply failed although the write had landed. lever
  now reads the runtime first and skips the write when the hub already has it, reads it back
  after a write that got no answer, and sends an unanswered runtime or registry write again (both
  are idempotent), up to three times. A refusal from the hub is still final.

### Upgrade

- **Jail ABI 4, unchanged.** Only host code changed: the agent image and the manager need no
  rebuild.

## [0.39.0] - 2026-10-14

### Added

- **A live e2e of the whole stack on the pinned scion (lever#206).** `make test-lima-stack-e2e`
  brings an instance up with the agent image (built in the guest from the pin, or from
  `IMAGE_TAR`), starts a worker, sends messages both ways, signs in an operator and a contact
  through the proxy, checks the experiment fence on the hub and in the proxy, removes a contact
  while an agent loops the controller rename, runs doctor, then `lever stop` and `lever up`.
  `make test-lima-e2e` does not start scion. `SAVE_IMAGE_TAR` keeps the image archive it built.
- **A live e2e of the hub's identities (lever#73).** `make test-lima-hubauth-e2e IMAGE_TAR=<file>`
  brings an instance up with the older release on its scion pin, migrates it with this lever onto
  the new pin while the manager and a worker run, adds and removes contacts while they run (one
  while an agent loops the controller rename), rotates the controller token, checks what an agent
  can and cannot do, and brings a fresh instance up; after the migration and on the fresh
  instance the manager starts a worker and the experiment fence is checked.
- **Tree backups: host-side snapshots of the instance tree, off by default (lever#74).** With
  `tree_backup: {enabled: true}`, `lever stop` and `lever destroy` snapshot the tree once the VM is
  off (`--keep-vm` after the agents are suspended and the guest synced), and
  `lever tree snapshot` takes one by hand. Snapshots go to `.lever-state/tree-backups/`: content
  stored once by sha256, one manifest per snapshot. `lever tree list`, `log`, `ls`, `diff` and
  `cat` show what changed, down to line diffs of text files, with every agent-written name and line
  escaped; `lever tree restore` writes a snapshot into a new directory outside the tree; `verify`,
  `delete` and `gc` maintain the store, and `lever tree lock -- <cmd>` runs an off-host copy tool
  (restic, rsync) against it. The tree is treated as hostile: lever walks it through directory
  handles checked by device and inode, never follows a link, opens only regular files, never
  enters a mount, and keeps the manager's broker ticket as a hash only. Every limit is a budget:
  running out of one makes a snapshot incomplete, recorded and shown, never absent, and a snapshot
  never shows what it did not see as deleted. Files the last complete snapshot held are looked up
  and read first, and each worker's directory has its own share of the budgets, so a flood of new
  names cannot hide damage to existing files. A snapshot holds about twice `limits.manifest`
  (256 MiB) in memory; on a full disk its manifest is cut to the space lever reserved for it, so
  it still commits. Retention keeps the last 20, 7 daily and 8 weekly snapshots, plus the newest
  complete, the newest taken with the VM off and pinned ones. The store keeps runs of zeros as
  holes, a snapshot adds at most `limits.new` (2 GiB) of new content once one exists,
  and `max_store` (32 GiB) caps the store: past it, GC deletes the oldest snapshots that are not
  protected, and doctor warns. A restore creates only links that cannot leave the restored tree,
  restores hard links as links, never applies group or other write, and renames the git,
  Mercurial and Jujutsu files through which those tools would run a command. `lever tree diff`
  prints rows of at most 80 columns, so agent text cannot pass for one of its headers.
  `lever doctor` has a *tree backup* row.
- **A release ships scion prebuilt, so its pin needs no Go toolchain (lever#191).** The release
  build compiles scion at the pin the examples use (`b41cd6fe`) for linux/amd64 and linux/arm64,
  uploads the two gzip-compressed binaries (about 40 MB each) with the release, and embeds their
  sha256 and sizes in `lever`. When `scion.version` names that pin, `lever apply` downloads the
  binary for the guest's architecture from that release instead of building it, so the host skips
  the scion compile (about 4 CPU-minutes) and needs no Go. The download is https only, from
  `github.com` and GitHub's release asset hosts; lever checks it against the embedded digests and
  the ELF architecture before it installs anything, and reads no checksum from the server. A
  download that does not match stops the apply. A download that cannot happen (offline, no such
  asset) falls back to the source build. `LEVER_SCION_DOWNLOAD=off` always builds. `lever doctor`'s
  *go toolchain* row passes without Go when the download applies. `remote.enabled` still needs Go
  and node for the web UI, and a lever built from a checkout builds scion as before.
- **A slim agent image, opt-in (lever#192).** `make lever-image-slim` builds
  `scionlocal/lever-claude-slim:<arch>` from a Debian trixie base with only what scion and lever
  need in an agent container (sciontool and scion cross-compiled from the scion source the jail
  runs, the `scion` user, python3, git, zsh, tzdata), then the same lever layer as the full image,
  so Claude Code is installed once, at its pin. It needs no scion image build and should come to
  about 1 GB instead of about 5 GB, which shortens the image load and podman's rootless
  preparation and saves about 12 GB of disk across the image's three copies. It leaves out sudo,
  gh, chromium and the browser tools, gcloud, gcsfuse, Go, kubectl, golangci-lint and bun, and
  the everyday tools scion's base adds (curl, jq, ripgrep, less, make, g++ and the like); an
  instance that needs one adds it in its own Dockerfile. Point `manager.image` at it to opt in:
  the full image stays the default, and an instance that does not opt in is unchanged.
- **An agent-image contract check (lever#192).** `make image-contract IMAGE=<ref>` checks a built
  image, of either flavor, against what lever and scion rely on: the entrypoint, the `scion` user,
  the labels doctor reads, sciontool, scion, the pinned tmux, python3, git, lever's binaries for
  the right arch, the boot hook, `/etc/claude-code`, Claude Code at the labelled version (read from
  its `package.json`, never run), lever's environment variables and the commands lever's probes
  use, and that `lever-agent claude-ready` writes the ready marker in a scion-shaped tmux session.
  It runs the image without network. `LEVER_IMAGE_MAX_MB` also fails an oversized image.

### Changed

- **scion is pinned to `b41cd6fe`, its nightly-20261013 (lever#206).** The examples, the release's
  prebuilt scion, the Makefile's `SCION_VERSION` and the docs move from `e0f61f2d`. lever follows
  what changed in scion since: `scion server start` now gives up its own readiness wait after
  about 30 s with the server still starting, which lever counts as a start before its longer wait;
  a `hub link` under the controller token no longer registers a re-initialised project, so lever
  points the project at the hub's existing record first; an unconfirmed `scion delete` is re-listed
  before a recreate; and every non-interactive scion call passes `--non-interactive`, without the
  unused `SCION_HUB_ENABLED`.
- **No more dev-auth window: lever governs the hub while agents run (lever#73, lever#20).** Lever
  is now scion's authenticating proxy. The jail's hub runs in scion's proxy auth mode with the JWT
  provider and `invite_only`, and trusts only short-lived assertions (30 s, ES256) that lever signs
  with a key held on the host, `.lever-state/hub-auth.key` (`0600`); the jail holds only the public
  half, root-owned at `/etc/lever/hub-auth.pub`. The auth settings are pinned through the
  `SCION_SERVER_*` environment lever starts the hub with, so a write to the jail's
  `settings.yaml` changes nothing. A new `hub-identity` apply step replaces `bootstrap-token`: it
  never stops the hub and never lists containers, so adding a contact, rotating a token or changing
  scopes no longer needs `lever stop`, then `lever up`.
- **Two lever hub users (lever#73).** `lever-admin@lever.local` is the hub's only admin, through
  `admin_emails`, and holds no credential at rest. `lever-controller@lever.local` is an ordinary
  member that owns the project, holds `lever-controller` and mints the controller PAT (and the
  remote PAT, now read-only: `agent:read`, `agent:list`, `project:read`, all the proxy needs for its
  agent list). Every other admin is
  demoted, by role and by super-admin binding. `.lever-state/hub-identity.json` records the users,
  the project and the key fingerprint.
- **Contacts and operators are bound before their first sign-in (lever#20).** `lever apply` and
  `lever reload` invite each configured login's hub user, write its ceiling, then bind its tier's
  role, while agents run; the first sign-in activates that same user with its role in force.
  Removing a login suspends its hub user (the web refuses it at once, the API within the hub's
  60 s cache) and drops its bindings, before any other hub work; adding it back reactivates it. A
  replacement ceiling is written under a second name before the old one is deleted, so there is no
  gap. The proxy checks that each session belongs to the hub user lever recorded for that login
  and refuses only that login otherwise.
- **The remote proxy signs its users in with an assertion (lever#73).** It sends `GET /` with an
  assertion for the login's hub address, takes the session cookie, and checks the user ID. Its
  signer signs only the configured logins' addresses. The audit log's `oidc-*` and
  `deny-authorize` decisions are replaced by `hub-session`, `hub-session-failed` and
  `hub-session-refused`. Turning remote access on or off restarts the hub once when its web
  assets change.
- **A removed remote login loses access before anything else in the apply (lever#20).** Every
  `lever apply`, `up` and `reload` first writes what each login may now do to
  `.lever-state/remote-grants.json`, and the running proxy checks it on every request and push and
  every second for open streams: a removed login, or one whose tier, agents, `see`, `files` or
  `voice` (or a setting all logins share) changed, is refused at once (`deny-revoked`), chat page,
  files, wake and voice included, and its open streams are closed, until the apply's proxy
  restart. With remote access off the proxy is stopped first. Neither a later step failing, nor an
  agent disturbing the hub or editing its skill file (which stops the contact gate), can delay it.
- **An agent renaming scion's dev user can no longer wedge an apply (lever#73).** On a migrated
  instance lever identifies the controller by user ID through its PAT, and asserts it only to mint
  or revoke a controller token, re-pinning its address and asserting together up to five times;
  if something keeps renaming the dev user, a token that is only due for renewal waits for a later
  apply with a warning, and a missing one fails the apply naming the cause, after the removals
  above. The controller stays scion's dev user: it owns every existing agent, and scion cannot
  re-own an agent.
- **Hub assertions are narrower (lever#73).** They live 30 s (scion ignores `jti` and adds 30 s of
  skew), reach only the exact method and path of each call lever makes, and stay out of every
  environment in the jail: the guest shell hands them to `curl` on a pipe. The remote proxy reads
  the guest clock for every sign-in and refuses the sign-in when it cannot, instead of signing on
  the host clock.
- **The controller token carries more scopes, so the next apply re-mints it (lever#206).** On the
  new scion a token may start or resume an agent only in a role its scopes cover, a mint is checked
  scope by scope against its issuer's bindings, and listing notifications needs `inbox:read`. The
  controller token now carries the read-only skill, template and harness-config scopes the baseline
  role covers, and `inbox:read` when the jail's scion knows it. The re-mint runs while agents run.
  A mint the hub answers without one of those scopes is revoked and fails the apply, and the
  migration's authority probe also lists the controller's notifications.
- **lever-admin links the jail's runtime broker to the project (lever#206).** The new scion links a
  broker to a project only for a caller allowed to update that broker (its owner or a super-admin),
  which no hub token can be, so the controller token's hub link links none and no agent could
  start ("no runtime brokers available"). scion links its co-located broker itself when
  hub-identity registers the project on the live hub; before every hub link and on every apply
  lever checks with the controller token that the project lists a broker, and when it lists none
  it links the jail's own broker as `lever-admin`, refusing when the hub lists any number of
  brokers but one. No hub restart is needed.
- **The remote proxy follows the new hub (lever#206).** A contact may send `offer_wake`, which the
  hub's web chat now sends on every message (never `wake`: a contact wakes a worker only through
  the chat page). The hub's named SSE heartbeat passes through to the browser, a duplicate send's
  409 `send_in_progress` reads as "no clear answer" on the chat page, the hub's new root files
  (favicon, manifest, icons) reach contacts, and a contact's unread count is a fixed zero.
- **Reserved hub addresses.** `remote.allowed_users` may not name `lever-admin@lever.local`,
  `lever-controller@lever.local` or any `@localhost` address (scion's dev user is
  `<os-user>@localhost`); config load refuses it while remote access is on.
- **New doctor rows (lever#73).** *hub authentication* tests the hub by behaviour: an assertion
  from another key or for another instance gets 401, one for a random uninvited address gets 403,
  `lever-admin` is admin, no OAuth login is offered, the running hub carries lever's auth env and
  no dev auth, no dev token lies in the jail (apply now removes one), and the public key's file and
  directory are root's and writable by nobody else. *hub identities* checks that `lever-admin` is
  the only admin and that the controller holds only the tokens lever recorded. *remote web role* now reads the hub live. The *dev-auth window*
  row and the login-provider part of *remote access* are gone.
- **The broker rides a token rotation.** It retries a hub 401 once when the PAT file now holds a
  different token, and re-resolves the controller's sender label on a verification miss (at most
  every 30 s); only the current label is accepted. An open `lever attach` keeps streaming across a
  rotation.
- **`lever up --reset-hub-identity` / `lever apply --reset-hub-identity`.** After a deliberate hub
  database reset, it revokes the recorded tokens (best effort), forgets lever's hub records and
  tokens and sets the hub up as new. It refuses a tree project marker that names another project
  than the one lever registered, since the tree is the manager's workspace; a marker that
  register-project's re-init gave a new local ID counts when the jail's scion config pins it to
  the registered project. Lever does
  this on its own only on positive evidence (its `lever-controller` role gone and `lever-admin`
  created by this run); otherwise the apply fails and names the flag.

### Removed

- **The local OIDC provider, the guest login forwarder and the login port (lever#73).** The next
  apply stops and deletes `/usr/local/bin/lever-login-forward` in an older jail and drops the
  `oidc_login` block; the old login-port ACCEPT drops out of the egress chain on the same apply,
  in both postures. `remote.login_port` still loads, is ignored and draws a warning. Port 8446 is
  no longer reserved.

### Security

- **Scion's conduit and artifacts experiments are kept off (lever#207).** The new scion has two
  alpha experiments, off by default: `hub.conduit` (a shell, sftp and port relay into every agent,
  reaching the jail loopback) and `hub.artifacts` (hub-held publishing with unauthenticated share
  links). Every apply's hub-identity step writes explicit `false` overrides for both as
  `lever-admin`, records the pin in `.lever-state/hub-experiments.json`, and proves at the hub that
  both are off; one that was on is pinned off and the hub restarted, since conduit's relay starts
  only with the hub, and one still on fails the apply. The new `lever doctor` row *scion conduit
  and artifacts* fails while either is on. The remote proxy refuses conduit, artifacts and writes
  to the experiments admin route for every login, and also an agent's port tunnel and delegations
  and scion's test-identity routes. On an older scion nothing changes.
- **Agents start on an image name the hub's image registry cannot redirect (lever#207).** On the
  new scion the workstation `PUT /api/v1/system/registry` route, which any loopback caller
  including an agent can call, stores the registry in the hub database, where it outranks
  `settings.yaml` and applies at the next agent start. scion rewrites every unqualified image name
  such as `scionlocal/lever-claude` to that registry, so an agent could make the next worker or
  manager run an image from a registry it controls. lever now starts every agent on a name with a
  registry host, `lever.local/<name>`, which scion never rewrites; load-image tags the loaded
  image with it. No registry by that name exists, and the jail's podman refuses any pull from it
  (a `registries.conf.d` drop-in), so a missing image fails instead of asking the network. A
  start-manager that keeps or resumes a manager on an unqualified name warns, and an image_tar
  that carries another configured image's name is refused. A `manager.image` or
  `workers[].image` of `scionlocal/<name>` runs as `lever.local/<name>`, any other unqualified
  name `<name>` as `lever.local/<name>`, and a name with a registry host as written; a config whose
  images would share one name is refused. As defence in depth the hub-identity step also sets the
  registry to `scionlocal` as `lever-admin` on every apply.
- **Every apply sets the hub's container runtime back to podman and turns off gcloud credential
  injection (lever#207).** The same loopback routes let an agent switch the runtime the hub starts
  agents with, which then fail to start, and set `auto_inject_gcloud_adc`, which copies the jail
  user's gcloud credentials into every agent started afterwards. The hub-identity step sets the
  runtime to `podman` as `lever-admin`, and the apply's settings write removes the gcloud key. The
  new `lever doctor` row *hub container runtime* fails while the hub's runtime is not podman. The
  first such apply creates the hub database's `profiles` row from the effective profiles, so
  from then on that row, not `profiles:` in the jail's `settings.yaml`, decides; lever writes no
  profile settings itself.
- **The remote proxy refuses broker writes (lever#207).** A remote web user keeps scion's
  `broker.create`, so an operator login could register a broker and receive its join token and
  secret in the browser, and the extra broker blocked lever-admin's link of a new project's
  broker. Every method but GET and HEAD under `/api/v1/brokers` and `/api/v1/runtime-brokers`
  is now refused.
- **A symlink in the tree is never taken for the project marker (lever#73).** The stale-marker
  removal kept a dangling symlink, the registration check counted any `.scion` as the marker, and
  a fresh hub kept a marker it could not read, so `scion init` could write the marker through an
  agent's link to a path the agent chose. Every symlink at the marker path is now removed and
  never counts as a registration. scion's broker still writes the marker through a dangling link
  on an agent start when none is there; see the known issues.
- **A remote sign-in can no longer land on scion's dev user (lever#73).** scion's workstation
  `PUT /api/v1/system/identity` route accepts any authenticated loopback caller with no permission
  check, so any jailed agent can rename scion's dev user, the super-admin on older levers and the
  controller on a migrated instance. Every remote login's hub user is now invited and recorded
  before its first sign-in, so the dev user cannot take that address, and the proxy keeps a
  session only when it belongs to exactly the hub user lever recorded for the login, never to
  scion's dev user. `lever apply` never records, binds, caps or suspends lever's own hub users for
  a login, whatever its records say. This does not stop an agent from calling the route or the
  other unchecked `/api/v1/system/*` writers (that needs an upstream scion permission check, or
  running the hub in hosted mode); see the known issues below and the worker-isolation security
  model.
- **The state directory's inside-the-tree check compares file identity (lever#74).** Lever keeps
  no ledger, conversation backup, push key or voice model in the state directory when that
  directory lies in the tree, where agents could read or replace them. The check compared real
  paths, so an APFS case alias, a firmlink, a bind mount, or a symlink in a part of the path that
  did not exist yet could place a state directory in the tree while its path read as outside. It
  now also walks up from the state directory (or, before it exists, its deepest existing
  ancestor) and compares each directory's device and inode with the tree's, which needs only
  search permission on the directories above it. On Linux 5.8 and later each mount on the way is
  looked up in `/proc/self/mountinfo`, so a directory of the tree bind-mounted outside it counts
  as inside too. When lever cannot complete that walk, the state directory counts as inside, and
  doctor's rows name the error. The same check runs at config load for `scion.binary`,
  `scion.source` and the boot files.

### Upgrade

- The first `lever apply`, `reload` or `up` migrates the hub while agents run, with one hub
  restart. Scion's dev user (usually `scion@localhost`), which older levers minted tokens as, is
  renamed `lever-controller@lever.local` and demoted to member; it keeps the project, the PATs and
  every agent. Lever then checks the controller PAT's authority without changing anything; if a
  check fails the apply fails with the evidence and the controller stays a member (lever never
  makes it an admin again), and the next apply checks again. The same apply installs the new scion
  pin in the jail. See the operations guide, "The first apply after upgrading".
- Downgrading after the migration is not supported.
- **Jail ABI 4.** The in-jail code changed (`internal/scion`, which `lever-manager` imports), and
  the image carries sciontool (and, in the slim image, scion) from the new pin: rebuild the agent
  image (`make lever-image` or `make lever-image-slim`, then any instance image built from it) and
  recreate the manager on it with `lever up --fresh --keep-conversation`. Doctor's *agent lever
  version* row says so.
- **`lever.local` image names.** `make lever-image` and `make lever-image-slim` tag
  `lever.local/lever-claude[-slim]:<arch>`, and also `scionlocal/...` so a `lever.yaml` that still
  names it keeps working; the examples and docs use `lever.local/`. The first apply loads the image
  again and tags its `lever.local/` name. A manager or worker an older lever created keeps its
  unqualified name, which the hub's registry still applies to: doctor's *manager image* row warns
  and names them; recreate the manager with `lever up --fresh --keep-conversation` and recycle
  or delete the workers. `security.allowed_image_registries` applies to the name as configured,
  so a list with `scionlocal` still allows `scionlocal/...` and needs `lever.local` for the new
  names.

### Known issues

- A message delivered before the migration but verified after it answers `unknown_sender`: it
  carries the controller's old sender label. Agents verify on receipt, so only messages in flight
  across the upgrade are affected.
- On a migrated instance any authenticated loopback caller, an agent included, can still rename
  the controller through scion's workstation identity route. Every apply re-pins the address; until
  then lever's messages carry the label the agent chose (no forgery follows: verification needs
  lever's own record). An agent renaming in a loop makes an apply that must mint a controller token
  fail, never a revocation; `lever stop` ends it.
- An agent can still change the hub's agent image registry, container runtime or gcloud
  injection between applies through scion's workstation routes. The registry no longer reaches an
  agent lever starts, only records an older lever created; another runtime fails agent starts
  until the next apply sets it back. scion's broker writes the project marker through a dangling symlink an agent leaves in the tree
  when it starts an agent, creating a file of fixed content at a path the agent chose as the jail
  user. Both need a scion change.

## [0.37.0] - 2026-10-13

### Changed

- **The rest of lever logs in the one line shape (lever#197).** `lever-agent`'s unattended verbs
  now write lever's log lines (UTC time, level, message, `component=lever-agent cmd=<verb>`,
  masked credentials): `boot` in the container's log, the `gateway` and `renew` sidecars in
  scion's service logs, `serve-capability` in Claude Code's MCP log. Its one-shot verbs
  (`request`, `delegate`, `call`, the Claude Code hooks) and `lever-manager` print what they
  printed before. The broker's lines about one tool (held back, failed to start) are broker log
  lines in that tool's log instead of bare `lever: …` text, and the broker's and the remote
  proxy's warnings carry the cause in an `err` field instead of a prefix in the message. The
  captool SDK gains `NewLogger` for a tool's own lines and masks its decision lines' `detail`
  whatever logger a tool passes. Audit lines keep their form: `broker.decision`, the tools'
  decision lines, `remote-audit.jsonl`, `directives.log` and the ledgers. The Lima e2e prints UTC
  times, masks every credential shape lever masks, and checks that the broker's and the tool's
  logs hold only lever's line shape. The operations guide describes the shape, the levels, where
  each component logs, the redaction and the audit lines.
- **The agent image bakes Claude Code 2.1.296 (was 2.1.281).** The messages lever reads from
  Claude Code (a stale background session, no conversation to continue), its session records and
  the SessionStart hook are unchanged in 2.1.296. It ships with the Jail ABI 3 image rebuild below.
- **Jail ABI 3.** `lever-agent` and the shared packages in the image changed: rebuild the agent
  image (`make lever-image`, then any instance image built from it) and recreate the manager on
  it with `lever up --fresh --keep-conversation`. Doctor's *agent lever version* row says so. If
  you also move a Lima VM to Ubuntu 26.04, its recreate (`lever conversation backup`,
  `lever destroy`, `lever up`, `lever conversation restore`) loads the new image too.
- **The Lima e2e checks the read-only guard against real containers (lever#162).**
  `make test-lima-e2e` now runs the guard's guest-side live check against rootless keep-id
  containers in its guest, mounted as the manager's create and checked as the guard plans them, with
  nothing pulled: in Lima's guest the container's PID and mount namespaces are owned by its user
  namespace, as the guard reads it and as `lsns` run as root shows it; the tree mount and its pins
  pass with matching devices, mount roots and inode numbers, also after a guest cache drop; a first
  process in a user and mount namespace made inside the container is refused; and a directory moved
  in the guest is reported. On a Linux host Lima runs QEMU and mounts the tree over 9p, which
  reaches a directory by its path: after a rename-based replace of an entry, and after an entry's
  parent was removed and recreated on the host, the container read the new directories and the entry
  stayed read-only, so the check rightly reports nothing. The step has not yet run under
  vz/virtiofs (Lima on macOS).
- **New Lima jail VMs run Ubuntu 26.04 LTS (lever#203).** The Lima template boots the 26.04 cloud
  image from a dated release directory, pinned by URL and sha256 for each architecture, so Lima
  refuses an image that does not match; before, it named the moving 24.04 `release/` alias with no
  digest. The guest gets podman 5.7, passt with `--map-host-loopback`, iptables 1.8.11 (nf_tables)
  and the 7.0 kernel; provisioning, the pasta drop-in, the egress chains and the warm path's
  `iptables -S` comparison, the crash recovery, the tmux core capture and `guest_profile: small`
  need no change there and were checked on a 26.04 guest. Lima reads the image only when it
  creates a VM: an existing VM stays on 24.04 and lever keeps supporting it. To move one, recreate
  it (`lever conversation backup`, `lever destroy`, `lever up`, `lever conversation restore`);
  lever never runs `do-release-upgrade`, and the operations guide says why. OrbStack machines are
  now created as `ubuntu:resolute` (26.04) rather than OrbStack's latest Ubuntu; existing machines
  keep their release.
- **`guest_kernel: hwe` installs the guest release's HWE kernel (lever#203, lever#179).**
  `linux-generic-hwe-26.04` on a 26.04 guest, `linux-generic-hwe-24.04` on a VM created on 24.04,
  and nothing (with a warning) on another release. On 26.04 it names the same 7.0 series as the
  release kernel until Ubuntu moves it. The default is unchanged: `hwe` with `nested_virt`.
  Doctor's *guest kernel* row now names the guest's Ubuntu release, checks that release's package,
  and notes when an older VM is not on the release new VMs get. The operations guide records two
  26.04 kernels that ran nested KVM guests under load without a fault, in short runs.

### Fixed

- **The read-only guard's namespace check works on Linux 7.0 guests (lever#162).** It read the
  owners of the manager's namespaces with `lsns` as the run user, and on a 7.0 kernel (the
  Ubuntu 26.04 guest) `lsns` from util-linux 2.41 exits 2 with "Unsupported ioctl
  NS_GET_USERNS" on every call: it walks every process in `/proc` whatever `--task` says, and
  the namespace links of a process the run user may not trace (its own `systemd --user`, which
  holds `CAP_WAKE_ALARM`) now open as a directory instead of failing with "Permission denied".
  The guard failed closed: every tool was held back and doctor's *manager read-only paths* row
  failed for any instance with `read_only` paths. The check now reads the user, mount and PID
  namespaces of the manager's first process only, with a short program run by the guest's
  `perl` (part of every Debian and Ubuntu system): the same `NS_GET_USERNS` ioctl, each
  descriptor proven a namespace of the expected type, and anything it cannot read is an error.
  The rule is unchanged, and it no longer needs util-linux 2.38 in the guest. Checked on Ubuntu
  26.04 (kernel 7.0) and 24.04 (kernel 6.8) Lima guests.

## [0.36.1] - 2026-10-13

### Added

- **fizzy tool: close cards (`close_card`, opt-in through `-ops`).** In Fizzy, Done is a card's
  closed state, not a column, so `move_card` could not finish a card. `lever-tool-fizzy` takes a
  new `-ops` flag, a comma list of the operations to offer; unset, it offers the six operations as
  before, and `close_card` exists only when listed. `close_card` is its own fine-gated capability
  and acts only on a card of `-board`. It refuses a card that is already closed (or whose closed
  state it cannot read) and then posts nothing; it posts the optional `comment` first, with the
  prefix and checks of `comment`, and does not close the card when the comment fails. It runs
  `fizzy card close`, writes a `fizzy.close_card` audit line, and never reopens or deletes a card.
  Closes count against the per-minute write limit, with comments and created cards; a close with
  a comment takes both slots or none.

## [0.36.0] - 2026-10-13

### Added

- **A small-machine profile: guest trimming, zram swap, per-agent limits and a worker cap
  (lever#193).** `guest_profile: small` (Lima only, opt-in) disables the guest services a jail does
  not use (snapd, unattended upgrades and the apt timers, multipathd, ModemManager) and adds zram
  swap through lever's own unit, with no apt package; `standard`, the default, restores exactly the
  units lever disabled. It is opt-in because the guest then stops installing its own security
  updates. `manager.resources` and `workers[].resources` (`memory`, `cpu`) become the container's
  scion resource limits (podman `--memory` and `--cpus`); create-time only, like `model`.
  `broker.max_running_workers` makes the broker refuse a worker start, resume, recycle or wake that
  would pass the cap, with a 409 naming the workers that hold it and nothing staged or deleted.
  Together they make a 2-core, 8 GB host workable for a manager and one or two workers.
- **System requirements and a sizing guide (lever#194).** A new getting-started page states the
  minimum and recommended host CPU, RAM and disk, VM memory per agent, what the first boot
  downloads, typical cold and warm bring-up times per backend, and the small-machine profile.
- **github tool: PRs, merges and releases (`-ops`, opt-in).** `lever-tool-github` can now also
  offer `pr_open`, `pr_status`, `pr_merge` and `release`. With `-ops` unset only `push` exists, as
  before. Each operation is its own fine-gated capability, acts only on `-repos`, and gets a token
  narrowed to the one repository and the permissions it needs. `pr_open` opens a PR from a pushed
  prefix branch into the default branch (or returns the open one); it refuses team mentions,
  issue-closing keywords (`fixes #N`) and more than 5 mentioned users. `pr_status` reports state,
  mergeability and the checks on the head. `pr_merge` merges only an open, mergeable PR from a
  prefix branch of the same repository into the default branch, pinned to the checked head SHA,
  with a method from `-merge-methods`, once the checks pass (`-merge-checks`: check names, `any` or
  `none`, with no default when `pr_merge` is offered) and, by default, once a person approved that
  head SHA with no change request outstanding (`-merge-require-review`; turning it off logs a
  warning). It reports a PR that was retargeted during the merge. `release` creates only a tag on
  the default branch's head, matching `-release-tag` and greater than every existing one; the
  repository's release workflow makes the release. Titles and bodies are bounded (`-text-max`),
  refuse control characters, and appear in the audit line only as a length and a hash. The App
  needs more permissions for these (Pull requests, Checks, Commit statuses), and `release` needs
  the App in the release tag creation ruleset's bypass list; it never needs Workflows. See the
  github tool guide.
- **github tool: read CI (`ci_runs`, `ci_log`, opt-in).** Two read-only operations so an agent can
  see why CI failed without a credential in the jail. `ci_runs` lists the newest workflow runs on a
  branch, with the jobs and failed steps of the newest runs that did not pass. `ci_log` returns a
  job log's failure-looking lines and its last lines as plain text (no timestamps or escape
  sequences, credentials masked, at most 64 MiB read). The log download follows GitHub's redirect
  only over https to its log hosts, with no credential. Both need only Actions: read on the App.
- **github tool: triage issues (`issue_list`, `issue_read`, `issue_comment`, `issue_close`,
  opt-in).** List and read the repository's issues (cleaned text, credentials masked, marked as
  data), comment on one, and close one as `completed` or `not_planned` with an optional comment.
  Pull requests are never listed, read, commented on or closed through these. Comments follow the
  PR body rules (bounded; no team mentions, closing keywords or more than 5 mentions) and are
  audited as a length and a hash. Reading needs Issues: read on the App; commenting and closing
  need Issues: read and write.
- **`lever apply`, `lever up` and `lever acceptance` list their steps as they run (lever#185).**
  The jail's steps (start VM, guest hardening and guest profile on Lima, guest state, packages and
  runtimes, scion, egress firewall, nested virt), apply's numbered steps (`[5/11] scion-server`)
  and the manager's, each with its time and a note when nothing needed doing (*reused*, *already loaded*, *already running*). On a
  terminal one live line shows the running step and what it waits for (Lima's boot stage, the hub
  not answering yet, the manager start's stage); the run ends with its total and slowest steps.
  `--progress auto|tty|plain|json|quiet` or `LEVER_PROGRESS` chooses the output; `plain` prints a
  timestamped line per step and a *still running* line every 15 s. The manager start's 15 s line
  (lever#168) feeds the list instead of printing its own when the list is shown.
- **A failed step shows the log that explains it (lever#186):** the step, its time and the last 15
  lines of its own log (`broker.out.log`, `remote.log`, the hub's `~/.scion/server.log` in the
  jail, Lima's `ha.stderr.log`), masked and made safe for the terminal. The manager container's
  log is never shown.
- **Bring-up records and timings (lever#184).** Every run is recorded in
  `.lever-state/logs/bringup-<command>-<time>.jsonl` (the last 10 kept), and `lever doctor` has a
  *last bring-up* row with its total and slowest steps. `LEVER_TRACE=1` adds a line per external
  command with its time and exit code, showing only the command's leading plain words. The Lima
  e2e prints a time on every line, each phase's duration and a table of them, and on a failed
  acceptance the end of the broker and tool logs.
- **`lever stop --keep-vm` (lever#196).** Suspends the manager and the running workers and stops
  the jail's hub, the broker and the remote proxy, as `lever stop` does, but leaves the VM
  running, so the next `lever up` skips the VM boot. The VM keeps its memory on the host until it
  is powered off (with Lima nothing hands the guest's memory back), so a plain `lever stop` is
  still the choice when the RAM matters. It acts on the current instance only and refuses
  `--machine`, and it exits non-zero when the jail does not answer or a suspend did not take
  (that agent's container would go on running in the VM). A plain `lever stop` that finds the
  hub already down says so in its suspend warning. Operations guide: "Stopping without powering
  off".
- **`lever up --fresh` keeps a copy of the manager's conversation, and can carry it over
  (lever#198).** A fresh create deletes the manager's record and its home in the jail, where
  Claude Code keeps the transcripts. `up --fresh` now backs up the manager's `~/.claude/projects`
  to `.lever-state/conversations/<id>/` (0700, files 0600, the last 10 kept) before it deletes
  anything, suspending a running manager for the copy; a failed backup stops the fresh start with
  the record kept, and `--no-backup` skips it. `--keep-conversation` then suspends the new manager,
  puts the old transcripts in its home and resumes it, so `claude --continue` picks the old
  conversation up on the new image, model, mounts or devices; the boot turn is cut short. `lever
  conversation list|backup|restore [ID]` lists, takes and restores backups by hand (a restore
  backs up what it replaces). Only the transcripts travel: `~/.claude.json` (account, onboarding,
  the MCP setup lever writes, an API key) stays the new record's. The agent wrote every byte, so
  lever follows no link in its home, keeps only directories and regular files with clean names
  within size limits, and restores only that checked copy. A restored conversation is recorded as
  started on the skill its backup names, so contacts are refused when that is not the skill on
  disk. No backup is kept while the state directory is inside the tree, so there `up --fresh`
  needs `--no-backup`. Doctor and apply hints
  that said "back up the conversation, then `lever up --fresh`" now name `--keep-conversation`.
- **A broker is never shared between two instances (lever#181).** Each instance has a random
  instance id, made on first use in `.lever-state/instance-id.json` with the state directory it
  belongs to, and its broker reports it on `/epoch`. `lever apply`, `up` and `reload` reuse or
  restart a running broker only when it reports this instance's id; another instance's broker on
  the same ports, even with the same version and config hash, is left running and apply stops with
  an error naming the ports to change. A broker from an older lever (no id) is restarted only when
  this instance's `broker.pid` names a live process, and only once the port fell silent after the
  stop (apply waits up to 3 s for that, then refuses rather than adopt what still answers). The
  health wait accepts only the broker this apply runs, one that reports this instance's id, this
  binary's version and this config's hash, and fails at once on any other: before, when another
  broker held the ports, the new broker could not bind and died, and the health check accepted
  the other one. `lever revoke` and `lever broker bump-epoch` refuse a broker of another instance.
  A copied instance directory makes its own id, and its stop paths drop the copied pid files
  instead of signalling the original's processes. The id lives outside the in-jail wire types, so
  the jail ABI is unchanged.
- **Doctor's `instance ports` row (lever#181)** warns when a configured port (the broker's, a
  supervised tool's backend, the remote proxy's) is held by a process that is not this
  instance's, naming it when `lsof` can. The operations guide has a section on running two
  instances on one host.
- **Natural read-aloud: server voices with Kokoro on your own host (lever#200).** With
  `remote.voice.read_aloud: server` the chat page's speaker button reads agent messages with a
  neural voice (Kokoro's American and British English voices, or a lighter Piper voice) run by the
  new first-party broker tool `lever-tool-tts`, which runs sherpa-onnx's
  `sherpa-onnx-offline-tts` once per part of a message, as its child, with no port. You install
  sherpa-onnx yourself, outside the tree, as for whisper.cpp; `lever voice fetch kokoro-en-v0_19`
  downloads the model's archive from sherpa-onnx's `tts-models` GitHub release, pinned by size and
  sha256, unpacks it only once verified (regular files and directories only, nothing outside its
  top directory) and records every file's size and sha256 in a manifest; before every run whenever
  something changed, the tool checks every file against that manifest and refuses any file it does
  not list. The engine gets the text after `--`, so no text is ever read as an option. The page sends the cleaned text in parts of whole sentences, the first
  one short so the voice starts quickly, to `POST /lever/api/voice/speak` (same origin,
  `X-Lever-Voice`, an agent the login's list shows, at most the tool's `-max-chars`, 40,000
  characters an hour and 200,000 a day per login), plays each part with Web Audio (also on iPhone
  Safari) while it asks for the next, and falls back to the device's on-device voice when the
  first part cannot be had. Agent text goes only to your host, never to a cloud speech service;
  text and audio are never stored or logged (the audit line has the agent, message id, length,
  outcome and latency). `read_aloud` now takes `device` (the default), `server` or `off`; `true`
  and `false` still mean device and off. New `remote.voice.speak_socket`, `lever doctor` rows
  *tts tool* and *tts model*, and the tts tool guide. Nothing in the jail changed for it: no image
  rebuild.

### Changed

- **`lever stop` no longer warns when the manager is already suspended (lever#198).** scion
  refuses to suspend a suspended record, and `stop` printed that as a failed suspend; it now
  checks the record and prints a note instead.
- **The hub starts about 13 s sooner: the jail rejects the cloud metadata address (lever#182).**
  The scion hub looks up a GCP project ID at `169.254.169.254` at every start; the egress chain
  dropped it, so the lookup spent six 2 s timeouts before the hub served. The `LEVER_EGRESS` chain
  now REJECTs `169.254.169.254/32` (`icmp-host-prohibited`) just before the `169.254/16` DROP, in
  both postures and on both backends, so the lookup fails within about a second. The kernel sends
  that answer to the guest's own address over `lo`, so one narrow ACCEPT (ICMP host-prohibited,
  `RELATED`, on `lo` only) lets it through the private-range DROPs. Nothing more is reachable: it
  is the chain's only REJECT, and every other link-local address is still dropped. `lever
  acceptance`'s egress-refused check now also dials the metadata address (it must answer "no
  route to host") and a neighbouring link-local address (it must still be dropped). A running
  jail gets the new chain at its next `lever apply` or `lever up`: the old chain is not the exact
  ruleset lever would write, so it is rebuilt (atomically), in the closed posture too (lever#187).
- **The guest no longer runs a rootless Docker daemon (lever#183).** Provisioning installed rootless
  Docker and started `dockerd` on every apply, then waited up to 30 s for it, but scion runs the
  agents in podman and nothing used it. Lever no longer installs or starts it, and stops and
  disables the one an older lever started on an existing VM (its files stay in the run user's
  `~/bin`). That saves about 100-150 MB of guest memory and some seconds of each apply. `lever
  provision` no longer prints a `DOCKER_HOST`.
- **A smaller scion binary (lever#191).** Lever builds scion with `-trimpath -ldflags="-s -w"`
  (about 173 MB to 121 MB), so less is streamed into the guest and paged in at each hub start. The
  first apply after the upgrade rebuilds and reinstalls scion once. A `scion.binary` is installed
  as it is.
- **A manager start is confirmed from claude itself, not after a fixed 10 s (lever#188).** After a
  start or resume lever waits for claude's tmux pane to be alive (the lever#164 probe), then for
  claude to report that its session started, and reports the manager up as soon as it has, with
  no settle window. The report is a new `SessionStart` hook, `lever-agent claude-ready`, that
  `lever-agent boot` writes into the managed settings of every agent: it writes
  `/tmp/lever-claude-ready` in the container, naming the guest boot, the container's first process
  and claude's pane, so a file left by an earlier run never counts. A failed pre-start hook, a task
  past the tmux cap and a `--continue` with no conversation all end before claude starts a session.
  lever polls for it inside the container (one guest call about every 3 s, a reading every 200 ms),
  fails at once when the container stops, the pane dies or the hub record leaves running. After
  2 min with no report over a pane that stays alive (a dialog before the session starts, a `/tmp`
  claude cannot write, hooks disabled) it does not fail: it falls back to the 3 s settle window and
  its second look, and reports the manager up with a warning that claude never reported its session
  start; a death in that window still fails. The file only claims
  that claude started, which a live pane already claims; lever compares it with what it reads
  itself and acts on nothing in it. A manager image without the hook (built by an older lever)
  keeps a 3 s settle window counted from the pane, with a note; a start whose pane cannot be
  probed keeps the 10 s window. The hub record's activity is not used: scion's own start report
  sets the same activity and time as claude's SessionStart, before claude runs. `start-manager`'s
  post-start checks (the workers' session heal and the read-only, nested-virt and claude-settings
  warnings) run during the wait; their lines print once the start is confirmed, and the warnings
  are dropped when it is not. `lever up` on a terminal attaches to a manager it has just created
  as soon as claude runs, without the wait, and checks the manager again after you detach: a
  manager that died is reported then, with the start's hints and a non-zero exit. A resumed
  manager is attached only after the wait, because a `claude --continue` with no conversation
  exits a second or two after its pane comes up (lever#202). `--no-attach`, `lever apply` and a
  stdin that is not a terminal always wait. The hook is in-jail code (jail ABI 2, below): a manager gets it on an agent
  image rebuilt from this release.
- **Independent bring-up steps run alongside each other (lever#189).** The host's scion build starts
  before the VM and runs while it boots and is provisioned; the scion step uses it once the guest
  reports the same architecture, and builds again otherwise. `broker-up` and the image loads with
  their keep-id warm-up (one image at a time) run while `init-machine`, `scion-server` and the
  registration steps run; the enrol-ticket mint and the remote proxy wait for the broker, and
  `start-manager` for the broker and every image. A changed image's load and a first warm-up now
  hide behind the hub's start. The progress list shows these steps as running alongside the one in
  front. A failed step alongside prints its failure at once and stops the run after the step in
  front; a failed step in front stops the others, which are listed as stopped, not failed.
- **A bring-up of a provisioned jail reads its state in two guest calls instead of about twenty
  (lever#187).** `lever apply` and `lever up` used to make one guest round trip per check on every
  run (on Lima each is a `limactl shell`, a quarter to half a second), even to attach to a running
  manager. A new *guest state* step reads the run user, the guest arch, the installed scion's
  digest, both families' egress chains, the resolver state and the nested-virt state at once. On
  Lima the steps that converge the guest on every bring-up still make their own calls: guest
  hardening two (crash recovery, kernel flavour) and the guest profile one, so a warm Lima
  bring-up makes five. A
  root-owned stamp (`/var/lib/lever/provision.stamp`) that names the exact provisioning scripts and
  the current boot, with the run user's pasta drop-in still as written, lets the packages and
  runtimes step skip; the egress chains are always compared rule for rule with the ruleset lever would commit and are
  rebuilt on any difference, so a missing or tampered chain never passes. The first bring-up after a
  VM restart, or after a lever whose provisioning changed, provisions in full and writes the stamp.
  With a `scion.version` that is a commit or a semantic or pseudo-version (not a branch), the host
  skips `go mod download` and `go build` when a stamp beside the last build names the same pin,
  arch, Go toolchain and Go environment and the output is unchanged.
- **A closed-egress re-apply now applies a changed ruleset (lever#187).** The re-apply skip for a
  live closed posture held for any closed chain; it now holds only when both chains are exactly the
  closed ruleset for their aliases and the configured ports. A port added to `manager.allow_ports`,
  or a rule changed by hand, is applied by the next `apply` or `up` (atomically, as before) instead
  of needing `lever destroy` and `up`. The `OUTPUT` jump is ensured before that skip too.
- **Readiness waits run in the guest (lever#190).** The hub wait polls the hub's `/healthz` from
  inside the jail every 150 ms (one guest call per 5 s) instead of starting the scion CLI through
  the jail every second, and the runtime-broker wait polls `scion hub brokers` in the guest every
  200 ms in one call. Each still ends on the same check as before (the CLI probe, lever's parse of
  the broker list), and falls back to the old polling when the jail has no `curl` or the hub does
  not answer `/healthz` with a 200. `start-manager` no longer waits for the broker again when the
  `scion-server` step of the same run saw it online. A hub link that finds no runtime broker yet is
  retried after 1, 2, 4, 8 and 16 s (was 5, 10 and 20 s).
- **`lever up` says what it is doing from its first line (lever#195):** a header naming the
  application and the backend's containment posture (as `apply` printed already) comes before
  the VM is touched, and the probe of the manager reads as a step with a plain reason ("the jail's
  hub is not running (after `lever stop` or a VM restart); starting it") instead of scion's raw
  "connection refused". `apply` prints the posture in the same header, on stderr with the rest of
  the list (also with `--progress quiet`); `lever acceptance`'s `check …` lines moved to stderr
  with it.
- **One log line shape for lever's daemons (lever#197).** The broker, the remote proxy and the
  first-party tools write slog text lines with a UTC millisecond time and `component=`; lines the
  Go runtime writes for them (TLS handshake errors) and their startup prints take the same shape,
  so `broker.out.log`, `remote.log`, `broker.log` and `tool-logs/<tool>.log` read alike. Every
  line passes one redaction rule (env values in an argv, Anthropic, GitHub and scion hub tokens,
  JWTs, Authorization headers, bearer tokens, `--…secret`/`--…token` flag values), which the
  `scion` errors shown to the operator now use too. `lever doctor`'s
  expired-certificate check reads both the new and the old `broker.out.log` lines. The audit
  JSON-lines files and the ledgers keep their form. A daemon that fails to start still ends its
  file with the plain `Error: …` line the `lever` binary prints.
- **Operator warnings read the same everywhere:** `<who>: warning: <text>` (`lever`, `jail`, or the
  bring-up step), replacing the mix of `WARNING:`, bare `warning:` and `lever: warning:`.
- **Jail ABI 2.** The in-jail code changed (shared packages); rebuild the agent image
  (`make lever-image`) and recreate the manager on it when convenient. Doctor's *agent lever
  version* row says so.
- **`lever attach --detach-others` and `lever up --detach-others` clear a stale terminal
  (lever#170).** An earlier attach whose terminal went away (a closed window, a dropped ssh, a
  host that slept) stays attached to the agent's tmux session and can freeze the next view while
  the agent works. By default an attach still keeps the other terminals attached, so a second
  terminal does not take the first one's view; with the new `--detach-others` flag, both verbs
  first detach the terminals earlier attaches left on the agent, as `tmux attach -d` does, and
  print how many. The container's own tmux client (scion's start command attaches one; detaching
  it would stop the agent) is never detached: only clients a `podman exec` started are.
  Operations guide: "A frozen attach view", with the recovery (`Ctrl-L`, else
  `lever attach --detach-others` from another terminal, or `Ctrl-b d` and `lever attach` again;
  `Esc` leaves Claude Code's background-agent view).
- **The recovery after a hard VM kill also works without a recorded boot id (lever#179).** When
  `.lever-state/guest-boot.json` holds no boot id (an instance last brought up before 0.35.0, or a
  lost file), `lever up` and `lever apply` now take podman's word instead: a manager record that
  says running, over a container podman says is not running and last started before the guest's
  current boot, is suspended and resumed with its conversation, as with a recorded boot id. A
  container podman never started is not evidence, and a read that fails leaves the old message.
- **The Lima e2e picks free host ports (lever#181).** The broker's ports, the db tool's backend
  and the port-forward check's port are chosen free on the host unless set (`JAIL_PORT`,
  `ADMIN_PORT`, the new `TOOL_PORT`, `SUPPRESS_PORT`); a port set explicitly that is in use stops
  the run before it starts, naming the process. Any failed run now prints the end of the broker
  and tool logs, masked, with or without `KEEP=1`.
- **`lever-tool-db` moves to modernc.org/sqlite v1.60.1 on modernc.org/libc v1.77.1 (lever#180)**,
  from v1.53.0 on v1.73.4; SQLite itself goes from 3.53.2 to 3.53.4. A host with Go 1.27 saw the
  old pair hang on first use. Built with Go 1.27.1 and 1.27.2, the new pair opens, seeds and
  queries both an in-memory and an on-disk database, and its tests pass. No shipped `lever` binary
  links SQLite; only the reference tool does. It is baked into the agent image, which this release
  rebuilds anyway (jail ABI 2).

### Fixed

- **A manager with no conversation to continue starts fresh, and says why (lever#202).** A manager
  started and never sent a message has no transcript in its home, so scion's resume of it (`claude
  --continue`, after a crash or a `lever stop`) ended with Claude's "No conversation found to
  continue", and lever reported only that the harness was not live. Now the start gate reads that
  phrase in the container log (bounded, never printed) and names the cause, with `lever up
  --fresh` as the way out. `lever up` goes further: it looks at the manager's home from the guest,
  through the same link-refusing scripts as the conversation backup (lever#198), and only when
  `.claude/projects` holds no transcript with content, no link or special file, and no other
  `projects*` directory beside it does it start the manager fresh, as `--fresh` would: the
  backup runs first, the record is deleted and a new enrolment ticket is minted. It prints a line
  saying so. Anything not proven, a failed backup, a session record lever cannot write, or a
  resume whose tree mounts failed their check keeps the record and prints the reason. This covers the resumes `up` runs through its
  bring-up (a crashed manager, and every `up` after `lever stop`), on a terminal too: `up`
  attaches to a resumed manager only once claude has reported its session start, so the exit is
  caught first. When `up` resumes a suspended manager itself (the hub was still running, or the
  guest restarted under it), it names the cause and keeps the record; `lever stop && lever up`
  then makes the fresh start. Because the agent can bring this start about and can write its
  skill, the start records the new session for the contact gate only when the manager's lever
  skill, read before the delete and again right before the create, is the one its last recorded
  session started with. Otherwise it records a session that matches no skill and says so: contacts
  cannot post to the manager until it next starts fresh other than on its own (`lever up
  --fresh`), and putting the old skill back does not lift that. A manager with no session record
  gets none, so contacts stay refused there too. On a terminal, a resumed manager whose claude
  waits at a dialog (a login, trust or update prompt) is attached only after the 2 min wait for
  its session start. `lever apply`
  never starts a manager fresh. Doctor's manager row names the cause for an error-phase manager.
- **A command that fails at run time no longer prints its usage text.** `lever up`, `lever apply`
  and most other commands printed the usage after any error, so a manager that did not come up
  read as a flag problem. The usage now follows only flag and argument errors (an unknown or
  missing flag, a wrong flag combination, the wrong number of arguments).
- **A tmux server crash no longer goes unexplained, and the agent image takes a newer tmux
  (lever#201).** A manager's tmux 3.5a server (Debian trixie's) segfaulted about 2.5 minutes after
  a fresh start, taking claude and the container with it. The fault was a read past the end of a
  pane's grid in grid_line_length, the function an upstream 3.5a crash report names for copy mode
  after a size change. The agent image now installs a pinned tmux from trixie-backports
  (`ARG TMUX_VERSION`, 3.6b-1~bpo13+1, label `tmux_version`) through apt, so the Debian archive
  signatures cover it; its dependencies stay trixie's. When sciontool logged that it reaped the tmux server after a fault signal,
  `lever up` names it as the cause (after the attach ends and at the start gate), or names a
  SIGKILL as a likely out-of-memory kill. In a Lima jail the guest now keeps the core of a crashed
  tmux server: `kernel.core_pattern` pipes dumps to a lever handler that keeps only `tmux: server`
  dumps, root only in `/var/lib/lever/cores`, one at a time, 256 MiB each, the newest two and at
  most one a minute; `kernel.core_pipe_limit` is 1, so the kernel runs one handler at a time and
  skips a dump past it. Cores never leave the guest. A core holds the tmux server's memory, which
  can include the container's environment and the tokens in it, besides the panes' contents. The
  handler replaces apport (masked) and drops other processes' dumps. The log line and a kept core
  come from the agent's side, so lever words them as leads, not proof. OrbStack is unchanged,
  because its kernel is shared. Rebuild the image (`make lever-image`), then
  `lever up --fresh --keep-conversation` puts the manager on it.
- **`lever acceptance` waits for its tools to listen** (up to 30 s) before it runs the checks, and
  fails naming the tool, its address and its log when one never does. A first check could reach
  the gateway before the tool bound its port and fail with a 502 unrelated to the capability under
  test. A tool held back by `manager.read_only` is not waited for.
- **Agent messages refuse an old `scion.source` checkout at bring-up (lever#159).** Config load
  refused `remote.agent_messages` only on an old `scion.version` pseudo-version; an old
  `scion.source` checkout failed only `lever doctor`'s row. `lever apply`, `lever up` and `lever
  remote serve` now refuse it too when git says the checkout does not hold `b3562fb1`: an older
  `HEAD`, a checkout git has no such commit in (never fetched since, or a fork without it), or a
  shallow clone that does not show it. A checkout git cannot answer for stays a doctor warning.
  A pseudo-version is still judged by its commit time, so a later-dated fork commit that lacks the
  fix passes; the docs say so.
- **A verify miss gives its call back only to the window that counted it (lever#22).** A miss
  (and a recycle that deletes nothing) returns its call to the per-minute budget; a call that
  ran past its window could lower the count of the window a later call had opened.

### Security

- **The egress jump must be `OUTPUT`'s first rule (lever#187).** The check that egress is in force
  required only that `OUTPUT` jump to `LEVER_EGRESS` somewhere, both on the warm path ("verified,
  unchanged") and in the full apply. An ACCEPT, RETURN or goto placed in `OUTPUT` ahead of the jump
  decided every packet before the lever chain saw it, and neither path noticed or fixed it. The jump
  must now be `OUTPUT`'s first rule, and its only copy, in both families. A bring-up that does not
  verify it so makes it so: any other copy is deleted and the jump inserted at position 1 in one
  `iptables-restore` commit per family, so `OUTPUT` is never without it, and `OUTPUT` is read back
  to confirm it. Other `OUTPUT` rules stay where they are; behind the jump they cannot weaken it.
  When a scion step ran between the warm path's probe and the egress decision (a build can take
  minutes), the chains are read again just before that decision. The jail security model now says
  what the check cannot see: rules written with `nft` that `iptables` cannot print, and, on Lima, a
  run user (which has passwordless sudo) that controls what root commands report.
- **A reused pid is never signalled as the broker or the remote proxy.** `lever stop`, `down`,
  `destroy`, and `apply`'s restarts stopped whatever process `broker.pid` or `remote.pid` named,
  and `apply` restarted a broker that reports no instance id whenever `broker.pid` named any live
  process. A pid file can outlive its daemon, and the OS can give the pid to an unrelated process,
  which would then have been sent SIGTERM and SIGKILL. lever now reads the process's arguments
  (`/proc` on Linux, the `kern.procargs2` sysctl on macOS) and treats the pid as the daemon only
  when they are `lever broker serve` (or `remote serve`) and, where they name the config by an
  absolute path (as `apply` starts them), this instance's config. It is checked again before the
  SIGKILL, and on Linux the signals go through a pidfd taken before the check. Anything else is a
  stale pid file: it is removed and nothing is signalled. A live process whose arguments cannot be
  read is not signalled either; the stop fails and keeps the pid file rather than guess. `lever
  doctor` and `lever remote status` still report liveness by the pid alone.
- **The read-only guard checks the manager's namespaces (lever#162).** The guest-side live check
  (the broker's tool guard, doctor's *manager read-only paths* and *shared folders* rows, apply's
  keep and resume warning) read the mounts of the manager's first process. A root agent that could
  ptrace that process could move it into a user and mount namespace made inside the container,
  showing a staged read-only mount while the agent writes from the real one. The check now requires
  that process to be in the mount and user namespaces the container runtime created: their owner
  must be the owner of its PID namespace, which a process can never leave. It needs `lsns` from
  util-linux 2.38 or later in the guest (Ubuntu 24.04 has 2.39); without it the check cannot run
  and fails closed. A foreign namespace holds the tools back and fails the doctor rows.
- **Doctor and apply no longer ask the manager whether it can write (lever#162).** The *manager
  read-only paths* row and apply's keep/resume warning ran `test -w` inside the manager, whose
  programs the agent controls. Both now use the guest-side check the tool guard uses, for every
  entry and pin. The check also reads where each mount comes from in the kernel's mount table: a
  protected directory mounted through a symbolic link, or renamed away since, is reported without
  relying on stable inode numbers.
- **A resumed manager's tree mounts are checked after the resume (lever#158).** The stale-mount
  check reads the host tree before a resume, but the runtime resolves each mount source again,
  following symbolic links, when it recreates the container. A directory swapped for a link in
  between got whatever the link named mounted into the manager. Right after the resume (again once
  the manager is live, if it was not running yet) apply reads back where every tree mount comes
  from, the dropped ones included. A mount from elsewhere, missing at its place (the runtime
  resolves the destination in the same tree, so a link moves the mount point too) or read-write
  where it should be read-only, or a foreign namespace, suspends the manager and fails the
  bring-up. The same checks run, before and after the resume, on every other resume of the
  manager: `lever up`'s own (also the one after a VM restart, lever#179), which now checks the
  `read_only` paths on the host before it as apply does, `lever conversation restore` and its
  resume after a failed restore or backup, and the broker's re-enrol bounce, which does not resume
  the manager when it cannot run them and says in its audit line when the read-back could not
  run. A resume that reports a failure is checked as well (the container may have started all the
  same), and an interrupt (^C) right after a resume no longer skips the check or the suspend. A
  source that is gone no longer makes the whole live check
  unreadable: that mount alone is reported. The swap itself cannot be prevented: until that check, the
  manager may already hold the wrong mount.
- **A hung probe's `podman exec` ends in the guest too (lever#158).** A host-side deadline killed
  only the `orb` or `limactl` client, and a `podman exec` the agent made hang could stay behind in
  the guest on every token-watch pass. Every exec into an agent container, `podman logs`, and the
  live check's guest reads now run under the guest's `timeout`, with what is left of the 10 s host
  deadline less 2 s (SIGKILL 1 s after SIGTERM). This ends the `podman exec` client. Whether the
  process it started inside the container (and its exec `conmon`) ends with it is not verified
  live; `podman exec` is not known to pass the signal on.
- **A `read_only` path with a space cannot be split on its way to the guest (lever#162).** The live
  check passes the paths to `stat` on stdin (`xargs -0`), never as words of the guest command
  line, so a transport that joins and re-splits the command line cannot cut such a path in two.
- **Tool commands are read past common wrappers (lever#162).** The check that a tool's program, or
  the script its interpreter runs, is not agent-writable now reads past `nice`, `nohup`, `setsid`,
  `timeout`, `stdbuf`, `ionice`, `taskset` and `uv run`, nested in any order with `env`. For
  `uv run` it reads the script, `-m` module or command, checks the options that name code
  (`--with`, `--with-editable`, `--with-requirements`, `--project`, `--directory`, `--find-links`,
  the index options, `--cache-dir`, `--config-file`, `--env-file`, `--python`) as programs, and resolves relative paths against
  `--directory`. `pypy` and `nodejs` count as interpreters. Config load refuses a wrapper form it
  cannot read (an unknown option, `--help`, `ionice -p`, `uv tool run`, a missing command). Other
  wrappers (`chrt`, `time`, `flock`, `sudo` and the like) and `UV_*` variables are still not read.

## [0.35.0] - 2026-10-12

### Added

- **Shared folders (`shared_folders`, opt-in).** A tree folder that the agents you name mount at
  `/shared/<name>`: read-write for its `writers`, read-only for its `readers` (`"*"` for every
  worker), and not at all for anyone else. The manager always sees the folder: read-only, at its
  tree path too, unless it is a writer. The folder, its parents and every worker dir are pinned in
  the manager so it cannot be moved or swapped for a link. Config load refuses a folder that
  overlaps a worker `dir`, another folder or a `manager.read_only` entry, one inside `.lever`, the
  state directory or `.lever-files`, a host tool program inside one, and a `labels_file` in a
  folder a worker writes. Before the manager starts or resumes, lever refuses a folder that is
  missing or reached through a symbolic link, and before it creates the manager, one holding a
  file with a hard link outside it. While folders are configured, the broker refuses every worker
  start and resume until the manager holds its pins, refuses a missing or linked folder, and (on a
  resume) refuses a record that holds a shared mount the config no longer grants, or that it
  cannot read (with "retry"). With no folder configured, the broker still refuses a resume whose
  record holds a `/shared` mount, but only when it can read the record: a failed hub read never
  refuses a resume or a re-enrolment heal on an instance without folders. New doctor row *shared
  folders*. A change to `shared_folders` or `manager.read_only` restarts the broker on the next
  `lever apply` (both are in its config hash); new mounts reach only agents created afterwards. A
  writer can steer what its readers and the manager run: grant `writers` accordingly. See the config reference, the operations guide and security model §4.5.
- **Dictation and read-aloud on the chat page (`remote.voice`, off by default).** With
  `landing: chat` and `remote.voice.enabled`, the chat page has a mic beside the message box: the
  clip is resampled to 16 kHz mono WAV in the browser, posted to the new
  `POST /lever/api/voice/transcribe` route (`X-Lever-Voice: 1` required), checked by the proxy
  and handed to the new broker tool `lever-tool-whisper` over its Unix socket
  (`remote.voice.socket`, the tool's `-dictate-socket`: `0600` in a private directory, outside
  the tree, never through the broker). The text lands in the message box for review and is never
  sent by itself. Audio and transcripts are never stored; the audit line has the login, the clip
  length, the outcome and the latency only. Per login: 30 clips an hour, 60 audio-minutes a day;
  three slots, of which a contact never takes the last; `voice: false` on an `allowed_users`
  entry turns it off for that login. A clip the tool never took (it was down, or it refused the
  clip) does not count against the limits. Hiding or leaving the page ends a recording and
  discards the clip (nothing is sent). While voice is on, each agent message also gets a speaker button that
  reads it aloud with the browser's on-device voices only (`remote.voice.read_aloud: false` turns it
  off); leaving the page stops it. `remote.voice` has only `enabled`, `socket`, `max_seconds` and `read_aloud`.
- **`lever-tool-whisper`, a first-party broker tool for speech to text.** It runs whisper.cpp's
  `whisper-server` (which you install yourself, outside the tree; CUDA or Metal) as its child on
  `127.0.0.1` (`-whisper-port`), with a model from lever's pinned table checked by size and
  sha256 before every start, every route under a random path prefix that is new at each start
  and never logged, its output discarded, a reduced environment, its own process group, and, on
  Linux, Pdeathsig and a check that the port's listener is its own child. The child's pid is kept
  in `-models` (`whisper-server-<port>.pid`, `0600`): a start after a tool killed outright stops the
  child it left (verified first to be the configured server on this port), so on macOS an orphan
  no longer holds the port. Settings are flags in its `command`
  (`-server`, `-models`, `-model`, `-language`, `-vocabulary`, `-gpu`, `-max-seconds`,
  `-agent-max-seconds`). Config
  load recognises it by its program's base name and refuses `-server`, `-models` and
  `-dictate-socket` inside the tree (no `read_only` excuse), a missing `-tree`, a `-max-seconds`
  or `-agent-max-seconds` out of range, a `-whisper-port` the jail may reach or that collides with
  lever's own listeners or a tool backend, and a `remote.voice.socket` that is not a whisper
  tool's `-dictate-socket`.
  Optionally, with an `obtain` grant for `{tool: whisper, op: transcribe}`, an agent can
  transcribe a canonical WAV file from the tree root's `.lever-files/whisper/`, which only the
  manager can write (config load refuses a worker `dir` that overlaps `.lever-files` while a
  whisper or github tool is configured, whether `remote.files` is on or not), whoever the caller is (read with no link followed; at most `-agent-max-seconds`, default 120; 30 clips an hour and 60 audio-minutes a
  day per caller; dictation goes first in the queue, but a running clip is never interrupted). New
  `lever voice fetch` downloads a model into the tool's `-models` directory from Hugging Face at
  a pinned commit and keeps it only if its size and sha256 match; the tool never downloads and
  picks up a fetched model within a minute. `lever doctor` gains a `voice` row for dictation.
  Shipped in releases and built by `make install`.
- **Doctor row *podman storage* (lever#173).** It reads the jail's rootless podman store as the
  jail user: the podman version, the counts of images, containers and layers, the layers no image
  or container uses (orphans) and their size, layers flagged incomplete, and podman's own
  corruption warnings. podman before 5.x has no command that lists layers, so the row reads
  containers/storage's metadata files. Every command is read-only and bounded (a guest-side
  timeout per command, a cap on each output, a 60 s budget). A corruption warning fails the row;
  orphan or incomplete layers warn. lever never deletes a layer: the fix points at the new
  runbook.
- **Operations guide: "Recovering the jail's podman store".** Why orphan layers pile up (a load
  that fails or is interrupted leaves the layers it wrote with no image; the dangling-image prune
  after a load never removes a layer, and no podman command before 5.x does) and how one of them
  breaks every later load. The runbook: back up the guest's `~/.scion` (hub database, agent
  records) and the agent homes, `podman system reset --force` as the jail user, then `lever up`
  without `--fresh`, with what the reset loses (images, containers, anything written inside a
  container outside its mounts, podman volumes) and what it keeps (the hub records, the agent
  homes and conversations, the tree, the host state). `podman system check` is named for 5.x.
  A troubleshooting row for the load-image failure points at it.
- **A known cause when the manager's harness dies (#178).** When the manager liveness gate
  (`lever apply`, `lever up` after a resume) sees the harness die or never come up, lever counts
  stale background-session records in the manager container (it usually outlives the harness),
  and names the cause and the recovery when it finds any. When the container is gone or holds
  none, it falls back to the last 200 lines of the container log, matching Claude Code's refusal
  with terminal control codes and line wrapping removed. Only counts and fixed phrases are used;
  the log is never printed.
- **Doctor's *claude settings* row shows the agent-view switch (#178).** `agent view: off`, or a
  warning with `agent view: not set` and the agents whose file lacks it (background sessions are
  then possible, for example on an image without a writable `/etc/claude-code`).
- **Doctor row *claude background sessions* (#178).** Counts, in each running agent's home,
  Claude session records of a background session (`"kind":"bg"` or a `"parkedJobId"`) that another
  container registered: they block the next `claude --continue`. Only counts leave the container.
- **Operations guide: background sessions and /login.** Do not use `/login` or background mode in
  an agent tmux; the recovery for stale background records; why `/login` in an agent leaks a
  credentials file into the jail and does nothing.
- **Lima guests reboot instead of hanging on a kernel crash (lever#179).** Every `lever apply`
  and `lever up` now sets `kernel.panic_on_oops=1`, `kernel.panic=10` and
  `kernel.softlockup_panic=1` in every Lima guest (`/etc/sysctl.d/99-lever-crash-recovery.conf`,
  applied live; `kernel.hung_task_panic` stays `0` so slow disk I/O does not reboot a healthy
  guest), and turns the EFI pstore backend off: it unloads `efi_pstore` when it can, blacklists
  it in `/etc/modprobe.d`, and adds `efi_pstore.pstore_disable=1` to the kernel command line
  through a `/etc/default/grub.d` drop-in and `update-grub`. A nested VM had crashed a 6.8 guest
  whose oops path then hung in an EFI runtime call for a day. Existing VMs get it on their next
  apply; the command line, and a backend that could not be unloaded, wait for a reboot, which
  apply reports and lever never does itself (`lever stop`, then `lever up`). A soft lockup the
  host causes (a starved vCPU on an overcommitted host, or a host that slept) now reboots the
  guest too, and lever has no switch for it yet. Whether the VM then reboots (qemu) or stops (vz)
  is unverified on Lima as of this release; `lever up` brings it back either way. OrbStack is
  unchanged: its kernel is shared and not lever's. New doctor row *guest crash recovery*.
- **`guest_kernel` (Lima only): `hwe` or `ga`.** `hwe` installs `linux-generic-hwe-24.04` on the
  next apply or up and reports a pending reboot; `ga` keeps the 24.04 release kernel. Unset, it
  is `hwe` with `nested_virt` and `ga` without, so instances without nested VMs keep their
  kernel. A failed install is a warning. `apt-get update` and the install wait up to 2 minutes
  for the apt and dpkg locks (cloud-init may hold them on a fresh VM). While the guest's egress
  is closed lever does not run apt and says why; a failed install is stamped in
  `.lever-state/hwe-install-failed.json` (0600, keyed by the VM's machine id), and under
  `egress: closed` later applies and ups warn without running apt until an apply under the open
  posture succeeds or the stamp is deleted. New doctor row *guest kernel*: the running kernel, a
  pending reboot, a missing HWE kernel, and `nested_virt` on the 6.8 GA kernel.
- **Operations guide: "Nested virtualization"**: the hardening, the kernel choice, a table of
  host/guest kernel pairs tested under nested load, what to do when a nested VM wedges the
  guest, how to break a reboot loop, soft lockups the host causes, and what moving the base
  image to Ubuntu 26.04 would need tested. CONTRIBUTING.md has the live test plan for the guest
  hardening and nested virt.

### Changed

- **Tool commands are read past `env -S`.** The host-path checks (a program or secret inside the
  tree) now read a tool's flags past an `env` prefix with a plain `-S` string split into words, so
  a flag such as `-app-key` or `-state` can no longer hide inside one word. One parser walks the
  `env` options as GNU and BSD `env` do (`-u NAME`/`-uNAME`/`--unset=`, `-C dir`/`-Cdir`/`--chdir=`,
  `-S str`/`-Sstr`/`--split-string[=]`, `-i`, `-`, `-0`, `-v`, `--`, `NAME=value`), so
  `env -u X -S '...'` is checked like any other `-S` and `-uSSH_AUTH_SOCK` or `-C/dir` is not
  mistaken for one. Config load refuses the `env` forms lever cannot read as `env` does: quotes,
  backslashes, `$` or a `#` comment in an `-S` string, `-S` grouped after other letters (`-vS`),
  an option it does not know (BSD `-P`, an ambiguous long option), and an `env` with no command;
  write such a command as separate words.
- **The broker stops every supervised tool with SIGTERM and 1.5 s of grace before SIGKILL** (it
  sent SIGKILL at once), so a tool can stop a child of its own.
- **`lever doctor` gains `voice tool` and `voice model` rows** that check any configured
  `lever-tool-whisper` entry (its dictation socket's health, and its model's pinned size and
  sha256), also with `remote.voice` off, when only agents use the tool. The `voice` row stays
  about dictation.
- **scion's settings-keys warning is hidden (#169).** scion prints `WARN settings file contains
  unrecognized keys (these will be ignored) keys=[hub.project_id runtimes[*].type ...]` on every
  CLI call against a v1 settings file. It is harmless: the legacy-format probe that prints it runs
  before the v1 loader, which reads those keys. lever now drops this exact line (the `settings`
  label, the exact message, nothing but attributes after it) from every scion result and error it
  shows, and records each distinct copy once per lever process in `broker.log`. Other scion warnings
  are still shown. The operations guide explains the line.
- **Doctor compares the jail ABI, not the release (#171).** lever 0.34.2 changed no in-jail code,
  yet doctor's `agent lever version` row failed for an image built from 0.34.1 and advised a
  rebuild and `lever up --fresh`, which discards the conversation. The agent image now carries a
  `lever_jail_abi` label: `JailABI` in `internal/jailabi`, bumped only when the code baked into
  the image changes (lever-agent, lever-manager, lever-tool-db, the packages and modules they
  import, the pre-start hook, the image Dockerfile, and the Go version). The row passes on an equal ABI and shows a release difference as
  information; a different ABI fails with the rebuild advice; an image without the label is
  compared by release as before. A test fails when the in-jail sources change without a bump
  (`internal/jailabi/fingerprint.txt`; Go files count by their tokens and `//go:` directives, so
  comments, blank lines, spacing and the release version do not); CONTRIBUTING.md says how to bump it. An instance
  Dockerfile that copies the binaries in itself sets the label from `make -s lever-image-jail-abi`.
- **`lever up` reports a manager up only once claude runs (lever#164).** After a start or a resume
  the gate waits for claude's tmux pane in the manager container to be alive (up to 2 min, since
  scion's pre-start hook runs first), then holds the record for the 10 s settle window and checks
  the pane again. Before, it read only the hub record, which scion marks running at container launch
  and whose container column a heartbeat refreshes, so `lever up --fresh` printed "is up" over a
  manager whose pre-start hook failed and whose container exited a moment later. A container that
  podman reports stopped, or a hub record that leaves running during the wait, is a death at once.
  So is a claude that exits before it comes up (a bad `--continue`, an auth failure): scion's shell
  window keeps tmux and the container up, so three probes in a row that find tmux answering but no
  live claude pane report "claude exited before it came up" within a few seconds. A running
  container with no tmux server yet after the wait (a hung pre-start hook) is not up. When the
  probe itself cannot run (a few failures in a row), the container still running after the window
  counts, with a warning. The progress line shows a fresh hub reading during the wait. A manager
  that was already running still gets one look.
- **A manager start prints progress (lever#168).** The start-manager step and `lever up`'s resume
  print a line about every 15 s with what they wait for, the hub's phase and container, and the
  elapsed time, instead of a silent minute between "No running manager" and the attach.
- Comments and the pre-start hook's notes no longer say `lever-agent boot` runs as root: under
  rootless podman sciontool drops to the agent user (uid 1000) before it runs the hook. The symlink
  confinement stays as defence for a rootful runtime. `CONTRIBUTING.md` gains a release checklist
  that asks for a live boot (or the uid in the pinned scion source) on a change to the boot step.
- **Claude Code background sessions are off in every agent (#178).** At every start,
  `lever-agent boot` writes `CLAUDE_CODE_DISABLE_AGENT_VIEW=1` into the env of the
  managed-settings file, and `disableAgentView: true` beside it, for every agent, whatever its
  `claude_settings`; it is not an option. Claude Code documents both as turning off background
  agents and agent view (`claude agents`, `--bg`, `/background`, the on-demand supervisor). A
  conversation moved into the background left session records that made the next
  `claude --continue` refuse after a container restart, so the manager died at start. The
  managed-settings file is therefore always written now. Read from the baked Claude Code 2.1.281,
  not yet tested in a running container. Needs a rebuilt agent image and new containers. The
  switch guards against accidents: an agent owns `/etc/claude-code` in its container and can
  change it during a session; lever rewrites it at every start. With no claude config, a failed
  write now logs `agent-view switch not written (...); background sessions stay possible`.

### Fixed

- **A failed image load now shows podman's own error (lever#173).** `podman load` writes its copy
  progress to stderr before it fails, and the load error relayed the whole stream on one line, so
  it led with "Getting image source signatures" and the cause at the end was lost. The load,
  warm-up, prune and localhost-tag errors now carry podman's last lines: progress dropped, each
  line sanitized, at most 12 lines and 4 KiB, a long line cut in the middle so its cause
  survives, and podman's corruption warning kept even when it came earlier. When the output
  names store damage (the corruption warning, a missing `overlay/l/` link, an unknown layer), the
  error adds a hint that points at `lever doctor` and the recovery runbook.
- **`lever up` and `lever apply` resume a manager that a hard VM kill left "running".** After a
  wedged guest was killed and restarted, the record said running over a container that never
  started, and `lever up` told the operator to run `lever stop` and `lever up`. lever now records
  the guest boot id (`.lever-state/guest-boot.json`) whenever it sees the manager live; when the
  boot changed and podman in the guest says the manager's container is not running, it suspends
  and resumes the record itself, keeping the conversation (never `--fresh`). The hub's container
  status is never taken as evidence: it briefly reads `created` for a container that is starting.

### Docs

- The docs site groups the github, fizzy and whisper tool guides under a new Tools page, which
  explains how first-party broker tools work. The guides keep their URLs.

## [0.34.3] - 2026-10-09

### Fixed

- **A link to the chat from another app no longer gets a 403.** The remote proxy refused every
  request whose `Sec-Fetch-Site` was not `same-origin` or `none`. A link tapped in Messages or
  mail, or the redirect back from a front's login page, is a top-level `GET` navigation with
  `Sec-Fetch-Site: cross-site`, so a client contact behind an exe.dev front got
  `403 cross-site request refused` on `GET /`, and iOS offered the text as a `document.txt`
  download. The proxy now admits a cross-site or same-site top-level page load of an entry page
  only: `GET` or `HEAD`, exactly one `Sec-Fetch-Mode: navigate` and one `Sec-Fetch-Dest: document`,
  no `Origin` header, and the path `/` or (with the chat page on) `/lever/chat`. Neither page
  changes anything on `GET`, and every answer to them now forbids framing
  (`frame-ancestors 'none'` and `X-Frame-Options: DENY`, added to the hub's `/` answer and to a
  contact's landing page too). Every other cross-site request stays refused: the `/lever/api/`
  and hub `/api/` routes, every other page, every write, frames, subresources and WebSockets. The
  audit line of an admitted page load carries the `reason` `cross-site-navigation` or
  `same-site-navigation` (a line that a later check denies carries none). The chat page now marks
  no conversation read until the user taps or types on it, or taps one of its notifications while
  it is open: a link from another site could open the page, pick a chat with `#agent=` and close
  it again, which cleared that chat's unread badge and the push it would have sent.
- **A refused page load is a page, not a download.** When the proxy's origin check refuses a
  top-level navigation, it answers a small HTML page (no script) with an "Open the chat" link to
  `/`, with the same status and decision and `Cache-Control: no-store`. Every other refusal is
  text as before.
- **`lever doctor` no longer says a remote user "never signed in" after it did.** The `remote web
  role` row reads the grant record, which says only what the hub reported at the last grant, and
  doctor cannot ask the hub. A user who signed in after the grant still showed as "never signed
  in", and the row said the web UI "will answer 403". It now says "no hub user at the last grant
  (not signed in then)" and "the role is not bound yet". The fix text (in doctor and in the
  `apply` warning) now says that `lever apply` binds the role only while no container runs in the
  jail (the manager included), and to run `lever stop`, then `lever up` otherwise.

### Upgrade

- A plain upgrade: install the release, then `lever apply` (it restarts the remote proxy, which
  serves the chat page) and `lever init`. No image rebuild and no fresh agents are needed: the
  in-jail binaries have no code change. Reload the chat page once on each device to get the new
  page script. As with 0.34.2, doctor's `agent lever version` finding for an image built from
  0.34.1 or 0.34.2 is safe to ignore.

## [0.34.2] - 2026-10-09

### Changed

- **The examples and docs pin scion `e0f61f2d` (2026-09-30), not `63d5d65d`.** `63d5d65d` lacks
  scion #2119: after `lever stop` + `lever up`, the hub made no message broker subscription for an
  agent that started after it, so an agent's reply to a user was reported as sent and then dropped.
  lever is tested on `e0f61f2d`. The install guide now builds the harness images from the same
  commit as `scion.version`.
- **`examples/lever-dev` is a generic example.** It has placeholders for the fork (`OWNER/lever`)
  and the Fizzy board (`BOARD_ID`), and no live-validation checklist. The instructions name the
  operator, not a person. The dated session notes under `docs/` are removed.
- **`examples/lever-dev`: bring-up fixes.** The runbook clones the fork with a git author identity
  for the agent (`git clone -c user.name=... -c user.email=...`, so git never runs inside
  `jail-src` on the host). The instructions tell the manager to keep that identity and never to
  accept Claude Code's offer to run `claude` in a workspace directory. The image smoke test runs
  with `--entrypoint bash`, so the scion pre-start hook no longer prints errors there.

### Fixed

- **The first start of a large agent image no longer loops forever in phase created.** The first
  rootless podman start of an image under scion's user-namespace mapping
  (`--userns=keep-id:uid=1000,gid=1000`) builds an id-mapped copy of every layer. For a 5 GB image
  on Lima this took 44 s, and scion cancels an agent start after about 30 s, deletes the partial
  work and starts again from zero, so `lever up` failed with "stayed in phase created … did not
  settle". `lever apply`'s `load-image` step now starts every image once with that mapping and
  `true` as its entrypoint (no claude, no pre-start hook, no network), bounded at 15 minutes. It
  runs on every apply; an image that is already warm takes under a second and prints nothing, and
  a slow warm-up prints a line after 3 s. A failed warm-up is a warning, not an error. The
  "stayed in phase created" error now names this cause and the manual warm-up.
- **`lever apply` no longer fails with `no_runtime_broker` (422) right after "restarting the
  hub".** The restart takes scion's runtime broker down with the hub, and the broker registers
  again only after the hub serves; the steps after it (`register-project`'s hub link) raced it.
  The `scion-server` step now waits (up to 30 s, and it never fails the apply on its own) for an
  online runtime broker after every hub start; with the broker already online that is one call.
  `register-project` also retries a hub link that fails with `no_runtime_broker` three times
  (after 5, 10 and 20 s), for a broker that takes longer than the wait on a cold start.
- **`lever-tool-fizzy`: `create_card` with an empty description writes `<prefix>(no description)`**
  instead of the bare prefix, which read like a truncated text.

### Upgrade

- A plain upgrade: install the release, then `lever apply` (or `lever up`) and `lever init` (the
  operator skill carries the version stamp, so doctor reports it stale until `lever init`). No
  image rebuild and no fresh agents are needed: the in-jail binaries (lever-agent, lever-manager)
  have no code change since 0.34.1. The first apply warms every image once.
- `lever doctor`'s `agent lever version` row still fails for an image built from 0.34.1 ("built from
  another release"). For 0.34.2 that finding is safe to ignore; rebuild the image at the next
  release that changes the in-jail binaries.

## [0.34.1] - 2026-10-08

### Fixed

- **An agent with `claude_settings` or `after_compact_note` no longer fails to start on rootless
  podman.** 0.34.0 assumed that scion's pre-start hook runs as root, but under rootless podman it
  runs as the agent user (uid 1000), so `lever-agent boot` could not create
  `/etc/claude-code`, the hook failed and the agent went to phase error (seen on Lima). lever's
  image now creates `/etc/claude-code` for the agent user, and a failed write or an invalid
  `claude` block in the envelope is logged (`claude settings not delivered`) instead of stopping
  the agent: the settings are optional.
- The docs now say what the agent can change: the managed-settings file is in the agent's own
  container and belongs to its user, so the agent can change it during a session; boot rewrites
  it from lever.yaml at the next start.

### Upgrade

- Rebuild the agent image (`make lever-image`, then any instance image built from it), then put
  the agents on it as in 0.34.0 (`lever up --fresh` for the manager after a backup; a purge or
  recycle for a worker). An instance image that already creates `/etc/claude-code` for the agent
  user works with 0.34.0 too.
- To unblock an agent at once without a rebuild: remove `claude_settings` and
  `after_compact_note` from its config, run `lever apply` (the envelope is staged again with no
  settings, and boot then writes nothing), then start it.

## [0.34.0] - 2026-10-07

### Added

- **`lever-manager agent recycle NAME --task "..."`: the manager starts a worker slot fresh with a
  new task.** It discards the worker's scion record and staged ticket and starts it fresh in one
  call (the worker's conversation is lost, its workspace is kept), for worker slots reused for
  new work. Opt-in per worker with `workers[].recyclable: true` (default false). The broker
  refuses a caller that is not the manager, a revoked manager, the manager itself, a worker that
  is not recyclable (403), a worker that is not suspended, stopped or in phase error, or whose
  container still runs by the hub's record or by podman's own state (409, nothing deleted), a
  worker another lifecycle step holds (503), and a second recycle within a minute (429). Every
  recycle is audited, with the task logged by size and its first 60 bytes only. The `agent start`
  409 for a recyclable worker points at `agent recycle`. New doctor row *worker recycle*.
- **Per-agent Claude Code settings: `manager.claude_settings` and `workers[].claude_settings`.**
  An allowlist; today one key, `auto_compact_window` (100000 to 1000000), delivered as
  `CLAUDE_CODE_AUTO_COMPACT_WINDOW`. Not inherited by workers.
- **`manager.after_compact_note` and `workers[].after_compact_note`:** one line (at most 300
  bytes, no control characters) that the agent gets as context after Claude Code compacts its
  session, marked `[after compaction: note from this instance's lever.yaml]`.
- Both settings travel in the agent's bootstrap envelope and `lever-agent boot` writes them into
  Claude Code's managed-settings file (`/etc/claude-code/managed-settings.json` in the container)
  at every start, a resume included; scion's own hooks are not touched. `lever apply` warns while
  the running manager differs, and the new doctor row *claude settings* shows what each running
  agent holds.

### Changed

- `lever worker purge` and the broker's recycle share one teardown (record, then guest ticket;
  never the workspace). Its output and errors do not change.
- The manager skill describes recycling only while some worker is recyclable; with no
  recyclable worker the skills are byte-identical to 0.33.1.

### Upgrade

- Install, then `lever apply`. An instance with none of the new keys keeps its skills and its
  broker config hash, so nothing else changes and no agent becomes stale for contacts.
- `agent recycle` needs the new `lever-manager`, and the Claude settings need the new
  `lever-agent` boot step, both baked into the agent image: `make lever-image` (and any instance
  image built from it), then `lever up --fresh` for the manager (back up its conversation first),
  and a purge or recycle for a worker. `lever stop && lever up` resumes the old image.
- Setting `recyclable: true` changes the manager's skill: run `lever init`. On an instance with
  contact logins, contacts cannot post to the manager until it starts fresh, so plan it with the
  manager's fresh start above.
- A change to `claude_settings` or `after_compact_note` reaches an agent at its next start.

### Known issues

- A recycle of a real suspended or stopped worker is not yet tested live (podman must answer
  `false false` or "no such container" for it).
- The manager can rewrite its own bootstrap envelope in its tree and so give itself an
  after-compaction note. This adds no power: it can already write its `CLAUDE.md`.

## [0.33.1] - 2026-10-07

### Fixed

- **A release no longer makes every contact agent stale when its skill text did not change.**
  The session record held the hash of the whole skill file, and the file carries
  `lever-version: <release>`, so each upgrade (with `lever init`) made contacts unable to post
  until every contact agent started fresh, which loses the manager's conversation. Contact
  freshness now compares the skill without the release stamp (only the exact form lever writes).
  Records written before this release are still accepted for an unchanged file. A change to the
  skill text still makes the session stale.

### Upgrade

- Install, `lever init`, `lever apply`. Agents that were fresh on 0.33.0 stay fresh. No image
  rebuild is needed.

## [0.33.0] - 2026-10-07

### Security

- **Config load refuses host secrets and host-run programs inside the tree** (Fizzy #161). The
  tree is mounted read-write into the agents, so a program or secret there is one an agent can
  replace or read.
  - Secrets and trust anchors are always refused inside the tree, also under `manager.read_only`
    (the manager can read a read-only path): `manager.credential_file`, `broker.api_key_file`,
    `operator.signing_key`, `operator.allowed_signers`, and the `-app-key`, `-token-file` and
    `-state` values of the shipped tools.
  - A program (a tool command given as a path, `-fizzy`, an interpreter's script or code-loading
    flag, absolute and relative paths in an `sh -c` string) is refused unless it is under a
    `manager.read_only` entry, in no worker dir, and reached through no symbolic link in the tree.
  - Paths are walked component by component and compared by file identity, so links into or out
    of the tree and case aliases are seen through. A path with `..` is refused, and a path lever
    cannot inspect is refused with the reason.
  - The check reads only what it can classify: other flags and arguments of your own tools are not
    checked. Keep your own tools' secrets and programs outside the tree.
- **The broker runs supervised tools in the instance root and resolves a bare command on the
  supervisor's fixed PATH**, so a relative tool path means what config load checked, from
  whatever directory `lever apply` ran.
- **A tool whose program relies on `manager.read_only` starts only when the running manager
  holds the read-only mounts.** The broker checks from the guest side, with no program run inside
  the container: the kernel's mount table (each entry a read-only mount point) and the device and
  inode of each host directory against the container's view, so a protected directory replaced on
  the host is caught. It retries every 30 s and writes the reason to the tool's log.
- **The remote proxy's forwarding gate requires an `Origin` of exactly `https://<base_url host>`**
  (an `http` origin with the same host was accepted).

### Fixed

- `lever directive send` refuses a `--not-before` more than 2 minutes ahead at once (the broker
  refused it after the send).
- The push watcher writes one `unknown-dm` audit line per pass with a count; an agent could flood
  the audit log with made-up keys.
- A file share that times out while it waits for the ledger lock records nothing.
- `lever apply` waits for the restarted remote proxy's pid file before it records the reuse stamp
  (it warned and restarted the proxy again on the next apply).
- `lever doctor` resolves a relative tool command against the instance root.

### Upgrade

- Run `lever doctor` once before `lever apply`. If config load fails with "inside the mounted
  tree", move the named file outside `tree`, or, for a program, cover it with `manager.read_only`
  (the manager gets that mount only when it is created: back up the conversation, then
  `lever up --fresh`). No image rebuild and no `lever init` are needed.
- A bare tool command must be on `/usr/local/bin:/usr/bin:/bin` (this was already checked at
  config load); use an absolute path otherwise.

### Known issues

- The interpreter check reads only the value flags in its table; an unknown value-taking flag can
  hide the real script. Wrappers such as `nice` or `uv run` are not read.
- The read-only guard trusts the namespace of the manager's first process (safe today because
  that process is a multithreaded Go program); see Fizzy #162. Its device and inode match is
  proved on OrbStack; on Lima it fails closed if the inode is not stable.

## [0.32.0] - 2026-10-07

### Added

- **`fizzy` broker tool (`lever-tool-fizzy`).** An agent lists, shows, comments on, moves and
  creates cards on ONE Fizzy board through the broker, with the official fizzy CLI. The jail holds
  no Fizzy token. Every comment and description carries a `[lever-dev agent] ` prefix. A body or
  description with Action Text attachment markup (`action-text-attachment`, `trix-attachment`) is
  refused, and `comment` plus `create_card` are limited to 10 calls a minute. See the
  `fizzy-tool` guide.
- **`github` broker tool (`lever-tool-github`).** An agent pushes a git bundle to `agent/*`
  branches through the broker. The jail holds no GitHub credential. The tool never forces a push.
  A GitHub App with Contents read+write mints 1 h tokens. Needs git 2.46 or later on the host
  (older git does not check the objects of a bundle). See the `github-tool` guide. CI now runs on
  `agent/**` pushes, and the release workflow refuses a tag that is not on `main`.
- **`nested_virt`, `cpus`, `memory` (Lima).** `nested_virt` (x86_64 Linux host only) gives the
  manager container `/dev/kvm` as a volume on its scion record. Workers and the hub do not get the
  device. The volume is create-time only: to give an existing manager the device or take it away,
  back up the conversation, then run `lever up --fresh`. `cpus` and `memory` size the jail VM at
  create time; apply warns when an existing VM has other values. New doctor row *nested virt*.
- **`examples/lever-dev`**: an instance that develops lever inside a lever jail, with the two
  new tools.
- `make install` and the release archives now also hold `lever-tool-github` and
  `lever-tool-fizzy`.

### Security

From the review of this release (three independent reviews, fixes, a final check; nothing above
LOW was open at release).

- **The github tool imports each bundle into a temporary repository** that borrows the mirror's
  objects and is deleted after every call. Before, refused bundles stayed in the shared mirror on
  the host disk (up to `-max-bundle` per call), and another caller could use them as
  prerequisites. New `-import-budget` (default 1 GiB a caller an hour, refusals included).
- **The github tool reads the bundle's pack before git runs** and refuses more than 2,000,000
  objects, any object, delta base or delta result over 100 MiB, or more than 4 GiB inflated in
  total (delta data counted). git also runs with `pack.threads=1` and `core.bigFileThreshold=16m`.
  Before, a 448 KB bundle made git use 847 MB of memory.
- **The github tool refuses an `-app-key` inside `-tree`**, and errors returned to the agent show
  `<state>`, `<tmp>`, `<tree>` and `<git-home>` in place of host paths.
- **`nested_virt` no longer gives `/dev/kvm` to every container in the guest** (the branch
  before review wrote a podman drop-in for all containers). Apply removes that drop-in.

### Changed

- The Makefile `LEVER_IMAGE_ARCH` defaults to the host Go arch instead of `arm64`.
- The `files` doctor row names the allowed types that can carry macros.
- The operator view's hint for a contact bound to an old hub user now says to run `lever stop`,
  then `lever up` (apply binds a login only while no agent container runs).

### Fixed

- **`lever doctor` and `lever worker purge` read the jail run user's uid
  before they use the jail.** Both used the default uid 501 (the OrbStack host
  uid) for the jail runner's `XDG_RUNTIME_DIR`, so on Lima (guest uid 1000)
  rootless podman found no agent container: the `agent hub tokens` row said
  "not checked (token unreadable)" for every agent, and the other doctor rows
  that read inside containers could not see them. `worker purge` looked for
  the worker ticket in the wrong runtime directory. `lever apply` and the
  broker already used the right uid, so the token heal itself was not
  affected.
- **A doctor row that cannot read a token now names the reason** (no
  container, timed out, output over its limit, unexpected output, or the exit
  status), never any text from the container.
- Turning `nested_virt` off sets `/dev/kvm` back to mode 0660; apply and doctor warn while the
  manager still has the device. `lever provision` no longer turns a `nested_virt` setup off.
- A github push has an overall 10-minute deadline (lock wait included).
- The chat page waits up to 1 h for an upload, as the server does (it gave up at 10 min).
- `make test-apikey-e2e` builds the agent image for `LEVER_IMAGE_ARCH`.
- Tests that waited a fixed time for the push watcher or for a capped CLI run no longer fail
  under load.
- The docs were checked page by page against the code; many stale facts and missing features
  are fixed (see the docs site).

### Known issues

- The manager's `/dev/kvm` comes from a plain bind volume. Nobody has yet tested on a live Lima
  instance that QEMU can open it in the manager (a `nodev` mount option would block it).
- Config load does not refuse `credential_file`, `broker.api_key_file`, a tool command or a tool
  token file inside the tree (documented in the config-trust page).
- `lever directive send --not-before` accepts at most 2 minutes ahead.

## [0.31.0] - 2026-10-07

### Added

- **File directions and logins without files.** `remote.files.uploads` and `remote.files.shares`
  (default `true`) turn one direction off: no new upload (`403 uploads-off`, no paperclip), or no
  new share (`share_file` answers `shares-off`, and shares already made are listed but no longer
  downloadable). An `allowed_users` entry with `files: false` gives that login no file exchange
  on the chat page: enforced for a contact (the contact fence); for an operator it only hides the
  feature, since an operator has the whole hub (workspace file API, WebDAV, terminal). The `files` doctor row shows both directions and the logins
  without files; the skills mention a direction only while it is off. Without the new keys the
  config stamps and the skills are unchanged.
- **Files in the chat (`remote.files`).** Off by default; needs `landing: chat`. A login uploads
  one file at a time to an agent it may message (paperclip, progress) and downloads the files the
  agent shares with it (Files panel); the operator also sees each contact's files in its read-only
  view. Files live in the agent's workspace under `.lever-files/in|out/<key>/`, written host-side
  with no link followed and `O_EXCL`; a host ledger records every upload and share with its
  sha256, and a download is served only from a private copy that still matches. New capability
  tools `contact_files` and `share_file` (rebuild the agent image and restart agents fresh).
  `lever doctor` row `files`.
- **Notifications for the chat page (`remote.push`).** Off by default. On, a login turns
  notifications on per device from the agent list; when an agent writes to it while the page is
  closed, the device shows "New message from <agent>" and a tap opens that chat (Linux Chrome; iPhone
  as a Home Screen app, iOS 16.4+). Standard Web Push with VAPID and aes128gcm, implemented on the Go
  standard library; the push carries only the agent's name, encrypted; the service worker handles
  push and click only (no fetch handler, no cache). The proxy holds one hub event stream per
  subscribed login; contacts are notified only for messages they would be shown. Push endpoints are
  limited to the known push services and to public addresses. `lever doctor` has a `push` row.
- **The operator can read contacts' conversations (chat page, read-only).** With `landing: chat`,
  an operator login's agent list gains a Contacts section: each contact, the agents it may message,
  and each conversation, read-only, with agent messages the contact is not shown (agent messages on)
  marked. The proxy reads with the contact's own hub session, GET of that one history route only;
  a contact `lever apply` has not bound to a hub user shows "has not signed in yet" and no session
  is made for it. Routes `/lever/api/contacts[/<login>/agents/<name>/messages]`, operator only;
  every read is audited (`operator-view`).
- **Agents can start a message to a contact (`remote.agent_messages`).** Off by default. On, an
  agent messages a contact in two steps: `contact_message` (lever-capability MCP tool) checks that
  the contact lists the agent, that a reply answers that contact's verified post, and the limit (one
  unanswered message the agent started, one reminder after `follow_up_after`, 24 h by default;
  a reply to a contact message: up to 3 per contact message), and records a hash of the exact text; the agent then sends it with the
  returned `scion message` command. The remote proxy shows a contact only agent messages whose text
  the record holds, removes text from the contact's events stream and DM previews, and counts only
  shown messages as unread; the operator's view is unchanged. Needs the agent image rebuilt
  (`make lever-image`) and each contact agent started fresh on the new skill. `lever doctor` has an
  `agent messages` row. Off, the skills render byte-identical and no config stamp changes.

### Security

From the review of the client UI range before this release (four security
reviews and a final check; nothing above LOW was open).

- **A contact sees only normal agent message types.** An agent could send
  recorded text with type `system`, and the chat page drew it as a hub notice.
  The proxy now keeps an agent row for a contact only with type `instruction`,
  `input-needed` or `assistant-reply`; the chat page never draws an agent's row
  as a system line, and draws hub lines on one line.
- **A contact's history answer keeps only listed fields** in the answer, in each
  row, extension and attachment, so `threadId`, `channel` and future hub fields
  do not reach the contact. The unread count and the push check read rows only
  under `messages`.
- **A filtered contact route (history, DM list, events) answers 502** when the
  hub sends a 2xx other than 200, so an unfiltered body cannot pass.
- **The chat page's push, wake and upload writes need an `Origin` of exactly
  `https://<base_url host>`**, with or without `Sec-Fetch-Site`.
- **A contact upload fails closed** (503 `try-again`) when the agent's hub state
  cannot be read, and checks the session freshness also for an agent with no
  record, as a contact post does.
- **Agent messages need scion `b3562fb1` (2026-08-28) or later**, where the hub
  sets a message's sender itself; on older scion an agent could forge a row as
  the contact. Config load refuses `remote.agent_messages.enabled` with an older
  `scion.version` pseudo-version; the `agent messages` doctor row fails on an
  older `scion.source` checkout and warns when lever cannot tell (a
  `scion.binary`, a bare hash or a tag).
- **A contact reloading in a loop cannot stall `contact_message`.** The broker
  caches each contact's parsed ledger file by size, mtime and inode instead of
  parsing it under the ledger lock on every history read and unread poll.
- **A push endpoint moves to another login only with the same subscription
  keys**; other keys get 409, so knowing an endpoint URL no longer lets a login
  take another login's notifications. Subscribe and unsubscribe are limited to
  10 a minute per login (429).

### Fixed

- **Push no longer waits for a reconnect after a DM event with an unknown key.**
  The watcher reads the hub's `threadId` (confirmed in the scion source); a key
  that matches no agent makes it check every agent of the login (audit
  `push-stream`, reason `unknown-dm`).
- **A failed read-mark write no longer holds the push slot**, so the retry
  pushes at once instead of after about 60 s.
- **A login's devices are sent to at the same time**, and a proxy shutdown gives
  sends still under way at most 5 s more.
- **Atomic state writes are synced to disk** before the rename (and the
  directory after), so a power loss cannot leave `vapid.key`,
  `subscriptions.json` or another state file empty. An empty or damaged
  `vapid.key` or `subscriptions.json` now fails the doctor `push` row and the
  start warning with the file name and the fix.
- **The push event stream follows no redirect**, so a hub redirect to the login
  page renews the session; the direct stream client bounds the wait for
  response headers.
- **A `share_file` call that timed out (503) no longer records the share**, so
  the agent's retry does not count twice toward 20 shares an hour.
- **Chat page uploads and downloads get 10 min plus `max_bytes` at 64 KiB/s (at
  most 1 h)** instead of a fixed 10 min. An upload that stops at the deadline
  answers 408 `timeout` ("the upload took too long"), not `bad-form`.
- **File lists are ordered by the time they show**, also when two uploads run at
  once.
- **A failed operator-view history read records its cause in `remote.log`** (hub
  status, unreadable or oversize answer, no session, transport error), never hub
  body text or the session.

### Changed

- The `files` doctor row names the allowed types that can carry macros (`xlsm`,
  `xls`, `doc` in the defaults).
- `lever doctor` skips the broker probe of the `agent messages` row when remote
  access is off.

### Upgrade

- With `remote.landing: chat` and contact logins, **the operator view is on with
  no new key**: the operator's agent list gets a Contacts section, and an
  operator read uses the bound contact's own hub session. Nothing else changes
  for an unchanged `lever.yaml`: the skills render as in 0.30.0, the config
  stamps are the same, and the three new doctor rows (`agent messages`, `files`,
  `push`) pass as off.
- Agent messages and files need `make lever-image`, `lever init`, `lever apply`
  and a fresh start of the agents. Push needs only `lever apply`.
- After an image rebuild, every instance's lever-capability server lists
  `contacts`, `contact_message`, `contact_files` and `share_file`; they answer
  off while their feature is off.

### Known issues

- An agent that sends messages with many made-up DM keys can add one
  `unknown-dm` audit line per key and push pass (hub reads stay bounded).
- A share whose ledger lock wait passes the broker's 30 s bound can still be
  recorded after the agent got a 503 (one extra count against the hourly limit).
- Web push has not been tested on a real device yet (Linux Chrome, iPhone).

## [0.30.0] - 2026-10-06

### Added

- **A chat page for the manager, served by the remote proxy.** `remote.landing: chat` makes the
  remote origin open on a page lever serves itself: your direct chat with the manager, a link to
  its terminal, and a link to the hub's web UI, which stays at its own paths. The page sends
  through the hub's existing chat route, so the proxy records each message in the chat ledger and
  the manager verifies it with `message_verify` as before; no message path, signature or ledger
  is new. (Contacts: see the multi-agent entry below.) The page is embedded in the binary (no
  build step, no other origin), writes what it reads from the hub as text only, and carries a
  Content-Security-Policy with no inline script. `landing: chat` needs an operator login in `allowed_users`; unset, nothing changes.
  The page installs as an app (Chrome's "Install page as app", Safari's "Add to Home Screen"): a
  web app manifest and icons under `/lever/`, named after the instance for an operator (a
  contact's manifest is generic). There is deliberately no service worker: nothing sits between
  the page and its requests, and no cache can serve a page older than the binary. The manifest link carries
  `crossorigin="use-credentials"`, so a front that authenticates by cookie still admits
  the manifest fetch. After upgrading, `lever apply` restarts the proxy once (the key is
  part of its config stamp).
- **`manager.read_only`: tree paths the manager sees read-only.** The
  manager mounts the whole tree read-write, so code the host also runs
  (an operator CLI kept in the tree) was code a jailed agent could
  rewrite and the operator would then run on the host. Each listed
  directory (relative to `tree`) is bind-mounted read-only over itself in
  the manager container, and each directory between the tree root and it
  is bind-mounted read-write over itself: a mount point cannot be renamed
  or removed, so the agent cannot rename a parent away and create a
  writable directory at the protected host path. While the list is set,
  every worker `dir` and its ancestors are pinned in the manager the same
  way, so the manager cannot swap a worker dir for a link to a protected
  directory and dispatch that worker (which mounts its dir read-write).
  - Config load refuses an unclean, duplicate or nested entry, an entry
    with `$`, `~`, `:` or `,`, and a worker `dir` that overlaps an entry.
    The overlap checks fold case (APFS does not tell case apart).
  - `lever apply` refuses to start the manager when an entry is missing,
    is not a directory, is reached through a symbolic link, or holds a
    symbolic link that points outside it; and when a worker dir is
    reached through a symbolic link. It creates missing worker dirs. It
    checks before it acts on the manager record and again right before the
    create (after a `--fresh` delete has removed the old manager).
  - With the list set, the broker refuses to create a worker workspace
    through any symbolic link, or one that is, contains or lies inside an
    entry (403).
  - `lever apply` warns when a manager it kept or resumed lacks the
    mounts. A new `lever doctor` row, *manager read-only paths*, fails
    when the manager container lacks a mount, holds an entry read-write,
    or mounts one from another source.
  - A protected directory must hold no hard-linked file and no symbolic
    link that fails to resolve; entries (and, while the list is set,
    worker dirs) must be ASCII. The hard-link rule also catches a pnpm
    `node_modules` and `git clone --local` objects; keep them out of
    protected directories.
  - With the list set, the broker also re-checks a worker's path before
    every resume and healer bounce (the runtime resolves the bind source
    again on each container start).
  - `lever doctor` and the `lever apply` warning probe each entry live
    (`podman exec --user 0 <manager> test -w <entry>`): a directory replaced on the
    host after the create is still listed as a read-only mount, but the
    manager can write the new one. A probe that cannot run is reported as
    unconfirmed, never as protected.
  - The protection covers the entry directories only. What host code
    loads from outside an entry (a `Gemfile` beside it, the tree's `.git`
    hooks and config) is still agent-writable; the config reference and
    security model §5.1.1 say so.

- **A multi-agent chat page.** With `remote.landing: chat` the page opens on the login's list of
  agents and chats with each one it may message. An operator sees the manager and every worker;
  a contact sees its `agents:` (to message) and the agents of a new `see:` key (name, label and
  state only: no history, no input). The list is built per login on the server
  (`GET /lever/api/agents`): an agent outside the login's lists never appears, not its name, id
  or conversation. Each row shows a state from a fixed set of words and an unread count; reading
  a chat moves the hub read marker. A message to a suspended worker wakes it first (a stopped
  one only for an operator: a contact gets "Ask the manager to start <name>" instead)
  (`POST /lever/api/agents/<name>/wake`: worker only, a login that may message it, same-origin,
  one wake per worker per minute, through the broker's operator socket, audited), then goes out
  under the idempotency key it had before the wake. A worker in error, with no record, or not
  fresh offers "Ask the manager to start <name>", an editable draft in the manager chat.
  Optional `remote.labels_file` names a manager-written JSON file of short labels the page
  shows after each name (host-side read, no symbolic links, 16 KiB, cleaned and cut to 60
  characters); a bad file means no labels and a new `chat labels` row in `lever doctor`. Wide
  screens show the list and the chat side by side.

### Changed

- With `manager.read_only` set, **every** `lever apply` (also one that
  keeps or resumes the manager) walks every worker dir, refuses one
  reached through a symbolic link (an in-tree link included, which was
  allowed before), and creates a missing worker dir. Without the setting
  nothing changes.

- **Contacts get the chat page with `landing: chat`.** A contact's page navigations redirect to
  `/lever/chat` instead of the contact landing page or the hub's web UI shell; every hub rule of
  the contact fence is unchanged. With `landing` unset or `console`, nothing changes.
- **`/lever/api/chat` is gone**: the page reads `/lever/api/agents`. An open chat whose agent gets
  a new hub record moves to the new conversation instead of reloading the page, and the page no
  longer reads the agent's hub record (`GET /api/v1/agents/<id>`) for its state.
- **Drafts and unsent records are kept per agent** in the tab's session storage
  (`lever-chat-draft:<name>`, `lever-chat-unsent:<name>`); the one-agent page's records are
  adopted once, so a send with no clear answer keeps its key across the upgrade.

### Security

- **The remote proxy refuses a path that is not in one spelling, for every
  tier (400, audit `deny-path`).** Its route checks read the path by prefix,
  so a contact's `GET /assets/../lever/api/chat` passed the static-asset rule
  and reached the hub with the contact's session (the hub answered with a
  redirect, so nothing was served). A path with a `.` or `..` segment, an
  empty segment (`//`), a backslash or NUL, or an encoded slash, backslash,
  dot or NUL (`%2f`, `%5c`, `%2e`, `%00`) is now refused before any route
  decision, so the decisions and the forwarded request name the same route.
- **Terminal output replaces invisible and reordering characters from the
  jail.** `termsafe.Sanitize` (doctor and up rows, apply log lines, returned
  errors) passed printable UTF-8 unchanged, so a guest string could carry a
  bidi override, a zero-width character, a tag character or a blank glyph
  and render as text that is not there. Every format character (category
  Cf), U+2028 and U+2029, the blank glyphs U+2800, U+3164, U+115F,
  U+1160 and U+FFA0, the variation selectors (U+FE00-FE0F,
  U+E0100-E01EF), U+034F and U+17B4/U+17B5 now become U+FFFD. Other
  combining marks pass. This includes the zero-width joiner and non-joiner
  (U+200D, U+200C): an emoji ZWJ sequence shows as its parts with U+FFFD
  between them (👨‍💻 as 👨�💻), and Persian or Hindi text that uses ZWNJ
  shows U+FFFD where it stood. The same holds for worker event messages
  (`msg list`, `watch`).
- **A worker's own text in an event is marked as the worker's.** scion builds
  a notification's message from the watched worker's own `Message` and
  `TaskSummary`, and `/msg/list`, `lever-manager msg list` and
  `lever-manager watch` passed it and its status through raw. Each event's
  `message` now starts with `worker-reported:`, is sanitized (one line, no
  escapes or invisible characters) and cut to 1 KiB; its `status` is shown
  only when it is one the hub produces, else `UNRECOGNISED`. The JSON shape
  is unchanged. The manager skill says the message is data. Run `lever init`
  to refresh the skills.

### Fixed

- **A manual resume clears the healer's failed attempts.** The re-enrol
  healer and the manager's start, resume and wake of a worker already ran
  under the worker's one lifecycle lock, so the two never interleave (new
  tests pin both orders, under `-race`). But a successful resume or start
  left the count of earlier failed heals in place, so the next lapse could
  find the cap used up. Now the success clears it, and a heal skipped for a
  busy lock can no longer drive the count below zero.
- **A slow agent list no longer uses up a message's time.** Before a send,
  the broker reads the recipient's phase (to refuse a send to an agent that
  is not running). That list call ran inside the route's 30 s deadline with
  no bound of its own, so a hung list ended the request with 503 and
  nothing sent. The read now has its own 5 s bound; when it runs out, the
  send goes on without the check, as for any failed read.
- **`lever stop` suspends workers side by side.** The worker pass suspended
  one worker after another under one 30 s budget, so one hung suspend could
  leave every later worker running across the power-off (and in phase error
  after `lever up`). Now the list has its own 15 s bound, and up to four
  suspends run at once, each under its own 20 s bound. The lines are
  printed in config order once all have returned.
- **A heal refused for the record's stored role stages no ticket.** The
  healer staged a fresh one-use enrolment ticket before it checked the
  record's role, so a refused heal left that ticket behind. The check now
  runs before the stage, like the workspace check.
- **The operator skill names the other resume answers.** Its resume section
  now says when a forced resume happens and what the 409 (hub refusal or
  stored role), 503 (busy) and 502 answers mean, and that a message to a
  worker that is not running answers 409. Run `lever init` to refresh the skills.
- **A manager record that mounts a read_only directory you removed no
  longer fails inside podman.** scion keeps a record's mounts for life,
  so after an entry left `manager.read_only` (or a worker left the config
  while the list was set) the manager still mounted it, and once its
  directory was deleted the next `lever up` failed with podman's
  `statfs /lever/<dir>: no such file or directory`. `lever apply` and
  `lever up` now read the manager container's mounts (with no container,
  the hub record's volumes) before a keep or resume: a mounted directory
  that is gone refuses every resume, the forced resume of an `error`
  phase included, before it runs, naming it, with both fixes (recreate it, empty is enough,
  or back up the conversation and `lever up --fresh`); a mount the config
  dropped is a warning. `lever doctor`'s *manager read-only paths* row
  reports both, even with `read_only` unset, and also reads the hub
  record when there is no container.
- **The first apply after a cold start no longer gives up on a slow
  hub.** It failed at `scion-server` with "hub not ready after 30
  attempts" after a Mac restart or a scion pin change, and a retry right
  after worked. A hub spends about 15 s before it serves (most of it a
  GCP metadata lookup that times out off GCP), and a cold start takes
  longer. lever now waits up to 2 minutes, prints a progress line after
  15 s, and stops at once, pointing at `~/.scion/server.log`, when no
  scion server is running any more. Before a start it also removes a
  server pid file that names a live process which is not a scion server
  (a pid reused after a reboot), which made scion answer "already
  running" and start nothing.
- **One warning line for the agents contacts cannot post to yet.** Every
  bring-up printed one "contacts cannot post to <agent> until its session
  starts fresh" line per agent (six on a production box). It is now one
  line: the agents grouped by reason (at most eight names, the rest
  counted), with the fix for workers and for the manager.
- **An agent's expired hub token is detected and renewed.** scion gives each agent a 10 h hub
  token and sciontool refreshes it 2 h before expiry with a timer that stands still while the
  host sleeps; once it expired, every reply, status update and heartbeat of that agent failed
  with 401 (`AUTH_LOST`) while `lever doctor` stayed green (the hub then marks the manager
  `stalled`, which the manager row passes for an idle manager). Now:
  - `lever doctor` reads each running agent's token expiry in its container: only the middle
    (payload) segment of the token file leaves it, nothing at all for a file without a dot, at most
    8 KiB, and only the `exp` claim is decoded. The `manager agent` row fails on an expired
    token whatever the activity, and a new row, *agent hub tokens*, covers the manager and every
    worker: expired fails, a refresh past due warns.
  - `lever apply` (and `lever up` on a running manager) runs `scion reset-auth` for each running
    agent whose token expired: no restart, the conversation is kept.
  - The broker checks every 5 min and resets a lapsed token itself, at most once per agent per
    15 min, audited as `op=hub-token`. `broker.auto_reenrol` governs it (`off` disables it);
    revoked identities are never healed, and a worker busy with a start, resume, stop or suspend
    is skipped until the next pass.
  - Every reset (apply, up, broker) first runs the pre-role record guard: a record created before
    scion#1089 carries the full role scion's migration grandfathered onto it (or, on older pins,
    no role, which resolved to full), so its token is not reset (a `deny` audit line / a warning
    instead). The broker also refuses a reset when no guard is wired, and re-checks revocation
    after the worker lock wait.
  - Every exec into an agent container (the token read, the harness probe, the session report,
    the read-only write probe) runs as `scion` under its own 10 s deadline with its output capped
    at 64 KiB: the agent is root in its container and can replace the programs or put a FIFO
    where the token file was, and must not be able to hang or flood doctor, apply or the broker.
  - The new token is minted by the hub from the agent's stored role (the same path as a start or
    a refresh) and written by scion's runtime broker; it is the agent's own token, never a user
    or controller token. An agent that forges an expired token file gains a reset of its own
    token and nothing else.
- **A manager marked stopped while its claude still runs is recovered, and keeps its
  conversation.** sciontool reports phase `stopped` on any SessionEnd hook in the container, and
  every claude process there shares the agent's hooks: a `claude mcp list` run through `podman
  exec` (2026-10-05) marked the manager stopped when it exited. The hub then refused `lever
  attach`, and the next `lever stop` + `lever up` started claude in a new session, because the
  hub resumes a stopped record without `--continue`. Now `lever apply` and `lever stop` see the
  live harness (its tmux pane) and have the agent report its session running again (`sciontool
  hook SessionStart` in the container, on the agent's own token), so the conversation continues.
  `lever doctor` names the case ("session ended in the hub, but claude still runs") and tells it
  apart from a claude that exited. When a stopped record must be resumed, apply says it starts a
  new session and how to get the old one back (`lever attach`, then `/resume`).
- **`lever apply` restarts the broker and the remote proxy for a new build of the same release
  from a git worktree.** Go stamps no VCS information there, so every such build read as the
  bare release and apply kept the old daemons. The version string of a build with no commit
  stamp, or a dirty one, now ends in the binary's own hash (`0.29.1 (bin f24a48f494ee)`).

- **A worker start no longer writes one audit deny per tool.** Newer Claude
  Code probes every MCP server with `server/discover` at start, and the
  broker gateway denied it as "method not allowlisted". The gateway now
  answers `server/discover`, `resources/list`, `resources/templates/list`
  and `prompts/list` itself with JSON-RPC "method not found" (-32601), or a
  bodiless 202 for a notification, logs them at debug level only (a revoked
  caller's probe gets the same answer and an audit deny line), and never
  forwards them. Every other unknown method is still denied and audited.

### Upgrade

- The `lever-operator` skill changed (a boundary line: do not run the `claude` CLI in the
  manager's container). Run `lever init` in each instance after upgrading so the manager gets it;
  until then the `lever doctor` skills row asks for it. A skill you adopted as custom keeps your
  version: merge the line yourself.
- Edit protected directories in place. Replacing one on the host (rm -rf
  and recreate, a rename-based deploy, a git checkout that removes and
  re-adds it) drops its protection until the next fresh create; the same
  goes for a worker dir (or an entry's parent) recreated on the host,
  whose pin in the manager stays on the old directory — and that one is
  NOT detected: doctor checks pins by inspect only, since no
  non-mutating live test of a pin is known to be reliable. Never
  recreate worker dirs or the parents of protected directories on the
  host.
- `manager.read_only` is create-time only: scion keeps a record's mounts
  for life. To protect paths for an existing manager, back up its
  conversation, then run `lever up --fresh` (the fresh start discards the
  manager record and its conversation). Removing an entry needs the same
  fresh start to drop its mount, and its directory must stay on the host
  until then.

### Known issues

- `lever init` writes its scaffold files into the tree through in-tree
  symbolic links (`skills_scaffold.go`, `WriteInTree`). An agent could
  point a scaffold path at another tree file and have `lever init`
  overwrite it with the fixed scaffold content: corruption, not code
  execution. Not fixed yet.

## [0.29.1] - 2026-10-02

Fixes from an independent security review of 0.28.1 and 0.29.0. Two of them
correct behaviour those releases introduced.

### Security

- **An agent's own status text no longer reaches another agent or a lever
  message.** An agent may post any text as its own `phase` (and `activity`)
  to the hub. The 409 that 0.28.1 added for a message to an agent that is
  not running printed that phase, as did the resume errors and the worker
  list the manager reads: a worker could write into the manager's session
  outside the relay marker and `message_verify`, and into the operator's
  `lever msg send` / `lever directive send` errors and the audit log. The
  broker now passes every phase and activity through a list of known values;
  anything else is `unrecognised`. The container status (which an agent can
  also post) is shown only when it is exactly a runtime status ("Up 3
  hours", "Exited (1) 4 minutes ago"); words in it are not shown. This
  covers the refusals, the "did not come up" error of `agent start` /
  `agent resume`, the worker list and the audit lines. Operator-facing
  messages quote such strings and cut them at 48 bytes.
- **`lever up --fresh` cannot report a discard that did not happen.** 0.29.0
  made the `--fresh` delete retry and counted a later "not found" as "the
  record is gone", and the create that follows accepted "already exists":
  with the wrong error text, `--fresh` printed "previous session discarded"
  and kept the old manager. `--fresh` is how an operator evicts a session.
  lever now lists the agents after the delete and creates only when the
  manager record is absent; a record still there, or a create that meets an
  existing record, is an error: lever does not report a fresh manager.
  The same holds when `--fresh` saw no record at all and the create then
  meets one.
- **The doctor row "worker tree bootstraps" prints no `rm` line for a path
  that goes through a symbolic link.** A worker could plant `.lever` as a
  link to the manager's directory, and the printed `rm` would delete the
  manager's bootstrap. The row still fails and tells the operator to remove
  the link itself; paths are quoted for the shell, and the hint says to look
  first.
- **`lever stop` passes scion's error text through the terminal filter** in
  its three warnings, as every other command does.

### Fixed

- **A worker whose container died is not treated as running.** The hub keeps
  a record `running` for some minutes after its container is gone (until its
  own sweep marks it `error`). In that window `lever-manager agent resume`
  answered "already running" and did nothing, and `msg send` reported "Sent"
  for a message nobody received (seen on Lima after a container kill). When
  the hub reports a container that is not live for a `running` record, the
  broker now refuses the message with 409 ("phase running, container down")
  and the resume verb tries the forced resume; if the hub does not take it
  yet, the answer says to try again; `agent start` with a task answers 409
  for such a record, as for any record that is not running. A record with
  no reported container status (or a brief `created`) is still treated as
  running.

### Changed

- **Exit codes for a manager that was kept.** `lever up` / `lever apply`
  exit **3** when a manager resume failed (the record is kept; `lever up
  --fresh` discards it) and **4** when the hub refused the resume (the
  manager is kept; do not answer with `--fresh`). A script reads the exit
  code, not the error text: the text ends with the hub's own words after
  "Cause:", which an agent can influence. The refusal no longer contains
  "did NOT delete the manager"; it says "lever kept the manager".
- **A revocation that could not be written to disk is reported.** `lever
  directive revoke` exits non-zero, and the automatic revoke of an
  undelivered directive says so: such a revocation holds only until the
  broker restarts. Revoking an already revoked directive writes it again, so
  "fix the disk and revoke it again" works.

## [0.29.0] - 2026-10-02

### Changed

- **A manager resume that fails keeps the manager; lever no longer starts a
  fresh one on its own (#3).** `lever up` / `lever apply` deleted the manager
  record and created a fresh manager when a resume (or the forced resume of
  an `error`-phase record) failed for a reason lever could not classify.
  scion removes the agent home with the record, so the conversation went
  with it: the last path on which lever discarded a session without being
  asked. A failed resume now ends with an error that says the record and
  the conversation are kept. Run `lever up` again (a transient failure
  clears) and `lever doctor` for the cause. `lever up --fresh` is the only
  thing that deletes a manager record, and its delete now retries through
  the window in which the hub's runtime broker has not registered yet. The
  error text contains "lever did NOT delete the manager"; a script that
  wants to fall back to `--fresh` can match that. The error carries scion's
  cause line, without its settings warnings and usage dump; `lever up` on a
  machine that is already running says the same thing. **Behaviour change:** an instance
  whose manager cannot be resumed stays down until the operator acts; it
  does not heal itself by losing the session.
- **A directive that cannot be delivered is not stored (#25).** `lever
  directive send` to an agent that is not running stored the directive
  active, failed to deliver its notice inside the scion call, printed
  `delivered=false` and exited 0. The broker now reads the target's phase
  before it stores anything and answers 409 with the phase; the statement is
  not spent, so the same send works once the agent runs (`lever up` for the
  manager; the manager resumes a worker). If the notice still fails after
  the check, the directive is revoked and the answer is 502 (see the last
  sentence for the one case where there is nothing to revoke). `lever
  directive send` exits non-zero whenever the notice did not reach the
  agent. lever does not wake the agent itself. If scion reports a failure
  for a notice that did land and the agent consumed the directive in that
  window, the answer says so and tells the operator not to send it again.
- **A refused `lever-manager msg send` names the addresses the caller may
  use (#4)** — at most 16, then a count — and `msg send --help` states the
  address forms.

- **`lever doctor` no longer fails on an idle manager.** The "manager agent"
  row failed when the hub reported the manager's activity as `stalled`. The
  hub's stall sweeper marks a manager that sits idle at its prompt the same
  way as one stuck in a call, so an instance nobody talked to for a while
  failed doctor and any scripted gate on it. The row now passes for
  `stalled` and names both readings (`lever attach` shows which); `crashed`
  and `offline` still fail it. A turn that cannot finish is no longer a
  failed row by itself: the `guest DNS` row fails on a guest with no DNS, and
  for the other causes (an API outage, an expired credential) `lever attach`
  shows the harness.

### Added

- **`lever --version`** prints what `lever version` prints.
- **`directive_preview`: read a directive before you consume it (#17).** The
  target agent can read a pending directive's verified action without
  consuming it. The gate and the opaque not-found are the same as for
  `directive_consume`. A preview carries no authority, does not change the
  directive's state, is audited (`previewed`) and is limited to 5 per
  directive; `lever directive list` shows `previews`. Needs an agent image
  rebuild.
- **`lever-manager msg recipients`** (broker route `POST /msg/recipients`)
  lists the addresses the calling agent may send to, derived from its
  identity and the instance config (#4). Needs an agent image rebuild.
- **`lever doctor` compares the agent image's lever version with the host
  (#18).** The image tag names only the arch, so a build from another lever
  checkout replaced it for every instance on the host and nothing reported
  it. `make lever-image` now bakes a `lever_version` label (the string
  `lever version` prints for the source). The new row "agent lever version"
  fails when the release in the label differs from the host `lever`, and
  names the rebuild, `lever apply` and `lever up --fresh`. It compares the
  release, not the commit. An image without the label reads "not checked"
  until it is rebuilt; an image built `FROM lever-claude` inherits the label.

### Security

- **With `messaging.worker_to_worker: false`, a worker gets the same refusal
  for a declared peer and for an unknown name (#4).** The two texts differed,
  which let a worker probe for peer names.

- **Three agent-chosen strings are bounded before they reach the audit
  logs.** A directive id longer than 64 bytes gets the usual opaque 404
  without a lookup or an id in the log, and a message recipient or a
  `msg list` worker name longer than 128 bytes is refused: one agent could
  otherwise rotate the logs with junk.
- **`operator` is a reserved name.** A worker or a `broker.manager_identity`
  named `operator` is a config error: the broker's audit log gives that name
  to the host operator's own actions.

### Documentation

- The security model no longer says lever leaves scion's project role ceiling
  unset: `lever apply` writes and verifies it, and `lever doctor` reads it
  back (#8).
- Operations guide: every `.lever-state` log and ledger with its rotation
  cap, a guest logrotate drop-in for the hub's `server.log`, and running
  under systemd/launchd (no shipped unit) (#10). The install guide says an
  image rebuild reaches the manager with `lever up --fresh`.
- The operator and agent skills describe `directive_preview`,
  `msg recipients`, the 409 on a message to an agent that is not running,
  and that workers stay suspended after `lever stop` + `lever up`. Run
  `lever init` after the upgrade, as after every release.

## [0.28.1] - 2026-10-02

### Fixed

- **A worker can message the manager without a bootstrap copy in its tree.**
  `lever-manager` in a worker container read the manager's
  `/workspace/.lever/bootstrap.json`, which a worker does not have: `msg send`
  failed with "read bootstrap ... no such file or directory" before it reached
  the broker, and worked only where a stale `bootstrap.json` sat in the
  worker's own tree. It now takes its bootstrap from the ticket
  `$LEVER_BOOTSTRAP` names (the read-only `/run/lever` mount), as
  `lever-agent` does. Where the agent's user may not read that ticket, or no
  bootstrap exists, the call goes through the agent's loopback gateway, which
  needs neither file. `lever doctor` has a new row, "worker tree bootstraps",
  that fails on a `bootstrap.json` under a worker's tree and names the file to
  delete. `lever-manager` ships in the agent image: a worker gets the fix
  when it is created on a rebuilt image (`lever worker purge <worker>`, then
  start it again from the manager).
- **`lever-manager agent resume` of a worker that is already coming up only
  waits.** A record in one of scion's interim phases (`resumed`, `starting`,
  `created`, `provisioning`, `cloning`) is not resumed a second time and gets
  no new ticket.
- **A message to a worker that is not running answers 409, by name.**
  `lever-manager msg send` (and `lever msg send`) to an agent in any phase
  but `running` (suspended, stopped, error, or scion's interim `resumed`)
  answered 502 "runtime error": the hub refuses such a message and the
  broker folded the refusal away. The broker now reads the recipient's phase
  first and answers 409 with the phase and the verb to run
  (`lever-manager agent resume <worker>`; for the manager, `lever up`). A
  refused message is not sent and leaves no sent-ledger record. The broker
  does not queue the message and does not wake the agent. When the phase
  cannot be read the send goes on and the hub decides, as before.
- **`lever-manager agent resume` answers when the worker is live.** It
  returned right after scion's resume, often with phase `resumed`, so the
  next `msg send` failed. It now waits for phase `running` and a live
  container, as `agent start` does, and a worker that does not come up is
  an error that names the last phase. Resume of a running worker is a
  no-op.
- **A worker left running across `lever stop` + `lever up` is recoverable.**
  It came back with hub phase `error` (container created, never started),
  resume answered 409 "agent already exists in this project", and only
  `lever worker purge --force` recovered it. `lever stop` now suspends
  every configured worker that is running (after the manager, with its own
  30 s budget; a failure is a warning and the power-off always runs). A
  worker suspended this way stays suspended after `lever up` until the
  manager resumes it. And
  the resume verb uses `scion resume --force` for an `error`-phase record,
  as `agent start` already did. A resume the hub refuses answers 409 and
  says the record was kept; a ticket that cannot be staged is 500; any
  other failure stays 502 and names
  `lever worker purge <worker>`. lever never deletes a worker record on
  its own.

## [0.28.0] - 2026-09-29

### Added

- **Contacts: chat-only remote logins.** An `allowed_users` entry can be a
  map `{login, tier: contact, agents: [...]}`. A contact reaches only the
  listed agents, and only their direct chat. Its hub user gets the role
  `lever-remote-contact` (`agent.message` only: no terminal, no start/stop,
  no view of other agents' tasks or events), and the remote proxy enforces
  an allow-list per contact, because scion roles cannot name agents and its
  DM check looks only at the user side. A contact's message may not contain
  an `@word` (scion's mention routing would reach another agent), a reply
  id or an attachment. Verified chat reports the tier `contact`, and the
  skills treat it as the contact's answer for the task, never as operator
  steering. Doctor lists each login's tier. The plain string entry keeps its
  meaning (operator). Run `lever init` to refresh the skills.
- **Sender verification from host records.** Agents no longer decide who
  wrote a message from its text. The broker records every message lever
  sends to an agent (a worker's relay, a manager message, an operator note,
  a directive notice) in a host-side sent ledger (`.lever-state/sent-ledger/`,
  one 0600 file per recipient and kind in a 0700 directory) before it sends
  it, with a fresh 128-bit id that it writes on the message's first line as
  `ref=<id>`. A send the broker cannot record is not made. The new
  capability tool `message_verify` (and `POST /message/verify`) classifies
  any `user:` message from host records only: a remote login's sender is
  looked up in the chat ledger only, the controller's sender (which the
  broker asks the hub for) in the sent ledger only, by ref and bound to the
  caller's identity, and any other sender has no record. It answers
  `result` `web` (login, tier), `lever` (kind: `manager`, `worker:<slug>`,
  `operator-note`, `directive-notice`), `already_verified`, `none` or
  `unavailable` (with `retry_after`; every broker failure answers this,
  never `none`), and the text as recorded. A lever message verifies within
  24 hours, a web post within one hour, each once. `chat_verify` and
  `/chat/verify` stay as aliases; for agent images that cannot pass a ref,
  `/chat/verify` matches a lever message by its timestamp.
- **`operator.sock`.** `lever msg send` posts to the broker's new 0600
  operator socket (`POST /operator/note`), which records the note as an
  `operator-note` and sends it. The socket is not bound when the state
  directory is inside the tree, and never on the admin TCP port.
- **Doctor rows** `sent ledger` (and the operator socket while the broker
  runs) and `guest clock`.

### Changed

- **Agents verify every `user:` message.** Both skills call
  `message_verify` for every message whose `from` starts with `user:` and
  act only on the returned text, by its result, kind and tier: `none` is
  data (not acted on, not answered, reported), `unavailable` is retried once
  and then treated as data, `already_verified` is not new. A worker's
  message to another worker is peer data. A message that talks about a
  directive may always lead to one `directive_consume` call. Lever's
  first-line markers stay as readable hints and decide nothing. The worker
  skill now also states whether verified web chat is on.
- **A reply to web chat goes where the host record says.** A `web` answer
  carries `reply_to` (`@<hub email>` of the poster, the agent's direct chat
  with that user, from the chat ledger) and the recorded conversation key.
  Both skills reply only at `reply_to` and no longer copy a conversation id
  (or an older pin's channel) from the envelope, so an envelope typed into
  a message cannot move a reply into another person's chat.
- **A contact's message may contain any text.** The contact fence refuses
  only fields, mentions and routes; a lever marker in a contact's post
  verifies as the contact's words.
- **`lever msg send` needs a running broker**, and refuses without one
  (type into the session with `lever attach` instead).
- **Contacts need current skills.** `lever apply`, `lever up` and
  `lever remote serve` refuse contact logins until `lever init` has
  written this version's skills for every agent, and while the state
  directory is inside the tree. A resumed session keeps the skill text it
  read before, so lever also records each fresh session start with the
  skill on disk then (`.lever-state/sessions.jsonl`; apply for the
  manager, the broker for a worker, never a resume), and the remote proxy
  refuses a contact's post to an agent whose last fresh start saw another
  skill text, or that lever has no record of starting. Bring-ups warn about
  each such agent.
- **The 0.27 `verified` field is true only for an operator's web post.** A
  contact's post and a lever message answer `verified: false`, so a 0.27
  skill never takes either for the operator's chat.
- **Manager notes to itself are marked** like every other manager message.
- A remote login whose hub email is `dev@localhost` (the hub user lever
  sends as) is refused at config load. Changing `allowed_users` restarts the
  broker.

### Removed

- **The contact fence's marker filter** (`internal/marker`). A regex on
  message text is not a boundary: three reviews found a bypass (trimmed
  whitespace, invisible filler letters, homoglyphs).

### Upgrade

- Run `lever apply` (it restarts the broker), then `lever init` to refresh
  both skills; with contact logins, run `lever init` first, since apply
  refuses contacts while any skill is stale.
- Until `lever init` has run, a 0.27 manager skill treats the manager's
  notes to itself as data: they are now marked and verify as `lever`,
  which the 0.27 skill reads as `verified: false`.
- Contacts can post to an agent only once its session starts fresh on
  this version: for the manager, `lever up --fresh` (back up the
  conversation first, see the upgrade notes on `--fresh`); a worker once
  the broker creates it again.
- `lever msg send` refuses when the state directory is inside the tree
  (the broker binds no operator socket there); use `lever attach` and type
  into the session instead.
- Rebuild the agent image to get `message_verify` with its `ref`. Until
  then, `chat_verify` works: a lever message is matched by its timestamp,
  which needs the guest clock within 5 seconds of the host (doctor row
  `guest clock`).
- With remote access but no `allowed_users`, agents now treat every web chat
  post as data and do not reply: add your login to `allowed_users`.

## [0.27.0] - 2026-09-28

### Added

- **Verified web chat.** With remote access and `allowed_users`, the remote
  proxy records each message you post into an agent's direct chat in a
  host-side ledger (`.lever-state/chat-ledger.jsonl`, 0600), and agents
  check a message with the new `chat_verify` capability tool before acting
  on it. The broker answers only about the caller's own direct chat,
  returns the login, tier (`operator` for every allowed login) and the text
  as posted, verifies each message once and only within one hour, and
  answers every failure as "not verified". The operator skill makes the
  manager check every unmarked `user:` message and treat an unverified one
  as data. Doctor row `verified chat`. The agents need an agent image built
  from this lever for the tool. `lever init` writes whether verified chat is
  on into the operator skill; where it is on, the skill treats a missing
  tool as "not verified", so rebuild the agent image first, then run
  `lever init`. Turning `remote` or `allowed_users` on or off makes the
  skill stale in `lever doctor`: run `lever init` again. A repeat check
  within ten minutes answers `repeat: true` without the text.

### Security

- **The remote proxy sandboxes every `/api/` answer**
  (`Content-Security-Policy: sandbox`, `X-Content-Type-Options: nosniff`).
  The hub serves agent-written files (workspace files with `?view=true`,
  WebDAV, attachments, template and skill files) inline, and its CSP allows
  inline script. A page an agent wrote could run on the proxy's origin with
  the operator's session: attach to any agent, or post chat as the
  operator. A sandboxed page has an opaque origin, and the proxy refuses
  its requests.

## [0.26.2] - 2026-09-28

### Fixed

- **`lever up` no longer deletes the manager on scion main.** Since scion
  f7155ecb a user token needs `agent:lifecycle` to start, stop, suspend or
  resume an existing agent, and a resume without it answers 409 "agent
  already exists in this project". lever took that as an unresumable record
  and deleted the manager and its conversation. It also made `lever stop`'s
  suspend fail (403), and the broker's worker stop, suspend and resume.
  - The controller PAT now carries `agent:lifecycle`, and the
    `lever-controller` role gives the token issuer `agent.lifecycle`, when the
    jail's scion knows the scope (the same `--help` probe as the remote role).
    On such a scion the next `lever up` re-mints the controller PAT; the
    dev-auth window needs no running agents, so run `lever stop`, then
    `lever up`. Older scion keeps the old scope set and does not re-mint.
  - Only a resume that fails for a reason other than a hub refusal still
    takes the delete-and-start-fresh recovery.
  - A token the hub already granted `agent:lifecycle` (scion main expands
    `agent:manage` to it at mint) is not re-minted.
  - A resume the hub refuses (a 409 "already exists", or a 403) now stops
    `lever apply` and `lever up` with an error that names both possible
    causes (the missing scope, or a manager in a phase that cannot be
    resumed now) and keeps the manager.
  - Doctor's `hub tokens` row reports a controller token without
    `agent:lifecycle` on a scion that has it, and says to `lever stop`, then
    `lever up` when agents are running.

## [0.26.1] - 2026-09-28

### Fixed

- **Resuming a worker with no hub record no longer creates the wrong
  agent.** scion's resume of a missing record does not fail: the hub
  creates the agent from the project template and scion's default harness
  (antigravity), not the worker's configured harness and image, so the
  create failed pulling `scionlocal/scion-antigravity` (or would start the
  wrong agent). This is scion behaviour on 6aa366e6 and main alike. The
  broker's `/worker/resume` now answers 404 "has no record … start it
  instead" for such a worker, without calling scion or staging a ticket, and
  the operator skill tells the manager to `agent start` it. Seen after a new
  jail, where the manager's own notes listed workers the hub never had.
  Run `lever init` after upgrading to refresh the skill.

## [0.26.0] - 2026-09-28

### Fixed

- **Runs on scion main (tested at 63d5d65d, 2026-09-27).** scion f7155ecb
  (#1838) took `agent.attach` away from the project owner and admin roles,
  and a token may only carry scopes its issuer holds through a project-scope
  binding. So `lever apply` failed on a new or re-minting instance:
  `hub token create lever-controller ... scope_violation: requested scopes
  exceed issuer authority (403)`. In the dev-auth window lever now keeps a
  project role `lever-controller` holding only `agent.attach` and binds the
  token issuer to it on the instance project, before any mint. `lever
  attach` and `lever up` (which run `scion attach` with the controller PAT)
  keep working. The requested scope sets are unchanged, so existing
  instances are not forced to re-mint; on older scion the role changes
  nothing.
- **A failed dev-auth window no longer reports a running hub as down.**
  After the window lever restarts the live hub and waits for it with an
  authenticated call; when lever held no working token yet (a first mint
  that failed) every probe got "authentication failed" and apply said
  "restarting it failed: hub not ready". An authentication refusal now
  counts as the hub being up.
- **Remote web UI keeps start/stop on scion main.** The `lever-remote` role
  gets `agent.lifecycle` when the hub knows it (scion f7155ecb split start,
  stop, suspend, restart and restore out of `agent.attach`); on an older hub
  it is left out, since that hub rejects the unknown permission. lever asks
  the jail's scion binary (`scion hub token create --help`), which answers
  with the hub down, so after a pin upgrade the `lever stop` + `lever up`
  grants it; `lever doctor` flags a grant that lacks it.

### Changed

- The examples and docs pin scion `63d5d65d`. lever still runs on
  6aa366e6.
- The operations guide notes scion's new cap of 12 running agents per
  runtime broker (scion cf16e4b0).
- scion main logs "settings file contains unrecognized keys (these will be
  ignored)" for keys lever writes (`server`, `schema_version`,
  `runtimes[*].type`, ...). The warning comes from scion's legacy-format
  probe; scion's versioned settings loader reads those keys (verified: the
  telemetry setting reaches agents). It is not a lever misconfiguration.

## [0.25.1] - 2026-09-26

### Fixed

- **Lima: agents could not reach the hub (#35).** On podman 4.9 (the Lima
  Ubuntu 24.04 guest) rootless containers default to slirp4netns and ignore
  lever's `pasta_options`, so `host.containers.internal` resolved to the
  guest's own address, which `LEVER_EGRESS` drops: heartbeats, `scion
  message` from inside an agent (chat replies) and token refresh all timed
  out. lever's drop-in now sets `default_rootless_network_cmd = "pasta"` and
  picks the hub mapping the guest's pasta supports: `--map-host-loopback
  169.254.1.2` on passt 2024-08 and later, or, on Ubuntu 24.04's older
  passt (which rejects that flag, so every container would fail to start), a
  link-local container address with `169.254.1.2` as its pasta-mapped
  gateway plus `host_containers_internal_ip`, with pasta kept IPv4-only
  (otherwise its IPv6 gateway would map to the guest's `::1`). Both drop-ins
  pin `host_containers_internal_ip`, so podman 5.0-5.2 resolves the name the
  same way. `lever apply` fails with a clear error when the guest's pasta
  can do neither or is missing, and `passt` is now in the guest
  prerequisites (it is only a Recommends of Ubuntu's podman). OrbStack
  guests (podman 5) keep the same mapping.
- **Lima on macOS (vmType vz): no DNS in the open posture.** vz guests have
  an empty LIMADNS chain; systemd-resolved talks to the host alias on port
  53 directly, so the lever#34 DNAT ACCEPTs found nothing and the alias DROP
  swallowed every lookup, in the guest and in every agent. When LIMADNS has
  no targets, lever now reads the resolver's upstream file and ACCEPTs udp
  and tcp 53 to the alias if it is a nameserver. The closed posture still
  drops DNS by design.
- New `lever doctor` row **agent network**: fails on any agent container
  not running pasta.

  **Upgrade (Lima):** run `lever apply`, then `lever stop` and `lever up`.
  scion recreates each stopped agent's container on start, so the agents
  come back on pasta and the manager conversation is kept.

## [0.25.0] - 2026-09-26

### Added

- **Remote access behind a non-Tailscale front (#38).** New
  `remote.identity_header` (default `Tailscale-User-Login`) names the header
  an authenticating front puts the verified login in, such as exe.dev's
  `X-ExeDev-Email`. The proxy reads `allowed_users` and the hub identity it
  asserts from it and strips it before forwarding. A request that carries
  the header twice, or a comma-joined value, is refused rather than resolved
  first-value-wins. Headers a browser or any hop sets, or that scion reads as
  an identity (`Authorization`, `Cookie`, `Host`, `X-Forwarded-*`, `Sec-*`,
  `X-Scion-*`, ...), are rejected at config load. An `allowed_users` entry
  without `@` (a front's user id) becomes the hub user `<id>@id.lever.local`;
  entries with commas, whitespace or control characters are rejected. The
  front must overwrite the header and be the only thing that reaches the
  listener; the remote-access guide says how to confirm both, with exe.dev as
  the worked example.
- **`remote.bind`** (default `127.0.0.1`) for a front that dials the host's
  external interface. A non-loopback address is accepted only if the jail's
  egress rules drop it in every posture (RFC 1918, CGNAT, link-local, ULA),
  so no agent can reach the proxy; `0.0.0.0`/`::` also needs
  `remote.allow_wildcard_bind: true`. It is warned about on every `apply`,
  `up` and `remote serve`, and in a new `lever doctor` warning row, `remote
  exposure`: whatever reaches that address can assert any identity, so the
  host firewall must admit only the front.
- **`remote.trust_forwarded_host`** (default off) makes the proxy's Host
  check read `X-Forwarded-Host` (exactly one value) instead of `Host`, for a
  front that rewrites `Host` to an IP address. It applies only when `Host`
  is an IP literal, so a DNS rebind (which sends the attacker's name) is
  still refused. Warned about the same way.
- A warning when `identity_header` is not Tailscale's and `allowed_users` is
  empty: everyone the front admits then rides the placeholder operator.
- `lever doctor` warning rows: a passing row with a fix prints as `!` and does
  not fail the run.
- Config load also refuses: a tailnet `bind` address (`100.64.0.0/10`,
  `fd7a:115c:a1e0::/48`) or a wildcard `bind` (even acknowledged) while
  the identity header is Tailscale's; an IPv6
  link-local `bind`; `allowed_users` entries equal under case folding (scion
  lowercases emails); `Tailscale-User-Name`, `Tailscale-User-Profile-Pic`
  and any header name containing `_` as `identity_header`.

### Changed

- **The jail's egress chain is replaced atomically.** `lever apply` used to
  flush `LEVER_EGRESS` and re-add its rules one call at a time, leaving
  OUTPUT's default ACCEPT in force for seconds per apply in the open
  posture (every host-alias port, broker admin 8444 included, and the
  private ranges), and a partial chain after a failed apply. It now loads
  the whole ruleset with one `iptables-restore --noflush` commit per
  address family, IPv6 first and IPv4 last; a failed commit keeps that
  family's old chain, and the error says which family was committed. The
  skip for a live closed instance now requires both families closed. The
  host alias is resolved under the live chain; only when the IPv4 chain is
  closed does a failed lookup fall back to the aliases the live chains name
  (with a warning).

- **Remote access no longer needs Go on the host with a release build.**
  Release archives and `make install` embed the guest login forwarder
  prebuilt for linux/amd64 and linux/arm64 (new `make loginfwd-prebuilt`,
  run by the goreleaser before-hook, which also fails the release if the
  embed is missing). A lever built with plain `go build`/`go install` still
  cross-compiles it at apply time. The embed is used only when its recorded
  source digest matches the forwarder source in the same binary. The
  forwarder is now built with `-ldflags=-s -w`, so the first apply after
  upgrading reinstalls it in the guest once.
- **`remote.enabled` is accepted on the Lima backend.** The login path uses
  the same host-alias route and egress grant as the broker, and Lima mirrors
  no guest ports. Not live-validated on Lima yet; the guide lists what to
  check.
- The remote proxy's config hash covers the new keys, so changing them
  restarts a running proxy on the next `apply`.
- `lever remote status` and `lever doctor` dial the proxy where it listens,
  and the doctor probe sends the configured identity header.

### Docs

- Remote-access guide: non-Tailscale fronts (exe.dev worked example: never
  make the port public), `bind`, `Host` vs `X-Forwarded-Host`, Lima, and the
  note that `scion.binary:` serves only the web UI its binary embeds
  (upstream's `make all`). Config reference entries for the new keys.

## [0.24.0] - 2026-09-24

### Security

- **The bootstrap dev-auth window no longer hands agents hub admin.** The
  throwaway dev-auth hub now starts with `--enable-web=false --port 48080`.
  Before, scion's web frontend was on by default, and its dev-auth
  middleware signed any request without a session in as the dev
  super-admin; agent containers reach jail-loopback ports, so a polling
  agent could mint tokens valid on the live hub. With the frontend off,
  every non-public route needs the Bearer dev token, which agents cannot
  read. The window also refuses to open while any container runs in the
  jail, because a dev-auth hub re-issues an agent token with the full role
  on refresh. Optional work (remote role grant, a token inside its renew
  window) is then skipped with a warning; a token the instance needs fails
  the apply with the repair (`lever stop`, then `lever up`).

- **An interrupted apply closes the dev-auth window.** `lever apply`, `up`
  and `reload` cancel on SIGINT/SIGTERM instead of dying, and the window's
  cleanup (stop the throwaway hub, delete `~/.scion/dev-token`) runs on a
  context of its own. A window that fails after it stopped the live hub
  starts the live hub again, or says that it is down and how to recover.
  New `lever doctor` row `dev-auth window` fails when a hub answers on the
  jail's 127.0.0.1:48080 or the dev token file exists.

- **Hub stop is safe after a reboot and waits for the old daemon.** Before
  `scion server stop`, lever checks that the pid in `~/.scion/server.pid` is
  a scion server (`/proc/<pid>/cmdline`); a stale file naming another
  process is removed instead of signalled. After the stop, lever waits (up
  to 15 s) for that pid to exit, so the next start does not hit a port
  conflict.

- **The remote web role and ceiling grant runs in every dev-auth window**
  when remote access is on, not only when `remote-role.json` says it is
  incomplete, so a reset hub database gets the role and the project-create
  ceiling back. A ceiling replacement that deleted the old constraint and
  then failed to create the new one now fails the apply (the user would
  otherwise have no ceiling) instead of warning.

- **The remote proxy no longer forwards hub routes that skip RBAC or make
  the caller an owner.** It refuses `/api/v1/system/*` except `GET
  /api/v1/system/status`: scion runs no role check there (loopback-only
  workstation routes, and the proxy reaches the hub from loopback), so the
  operator's session could rewrite the image registry, reset harness
  configs, rewrite the super-admin's email, or list and create guest
  directories. It also refuses project create, register and clone
  (`/api/v1/projects`, `/api/v1/groves`), which a first-time user could
  otherwise reach before `lever apply` binds the project-create ceiling.
  Audit decision `deny-route`.

- **Remote proxy hardening.** `/auth/callback/*` is refused (the login
  driver dials the hub directly), and a hub redirect to `/login?error=...`
  no longer counts as a rejected session, so a client cannot force a new
  hub login per request. `Sec-Fetch-Site: same-site` is refused (only
  `same-origin` and `none` pass). Client `X-Scion-*`,
  `X-Forwarded-User-*`, `X-Goog-IAP-JWT-Assertion` and `X-API-Key` headers
  are stripped before forwarding, like `Authorization`, `Cookie` and
  `Tailscale-*`.

- **Worker messages can no longer pass as the owner's chat.** The broker
  relays a worker's message with the controller PAT, so scion delivers it to
  the manager as `from: user:<controller>` with a conversation, the same
  shape as chat. The broker now writes the first line of every worker body,
  `[lever: relayed from worker <slug>]`, and rewrites any marker-like text
  (or a fake `---BEGIN/END SCION MESSAGE---` line) in the worker's own text.
  Directive notices start with `[lever: operator directive notice]` and
  `lever msg send` notes with `[lever: operator note]`. The manager skill
  treats a marked worker message as worker-tier and answers it with
  `lever-manager msg send`, and answers notices and notes in the session.
  Re-scaffold instances (`lever init`) to pick up the skill change.

- **The bootstrap dev-auth hub can no longer create agents.** It now starts
  with `--enable-runtime-broker=false`: with a broker, it could fire overdue
  scheduled dispatches or reconcile pending ones, and a dev-auth hub mints
  every agent it creates a full-role token the live hub also trusts. The
  window also re-checks for containers when it closes and fails if one
  started during it. A throwaway that will not stop no longer triggers a
  live-hub restart that would be wrongly reported as done, and SIGHUP (a
  closed terminal) now runs the window's cleanup too.

- **Chat replies no longer paste the reply into a shell argument.** The
  manager skill now writes the reply to a file with its file-writing tool and
  sends it with `scion message --body-file <file> -- 'conv:<id>'`, so no
  shell ever parses the reply text: an apostrophe, a heredoc terminator or
  quoted untrusted text in it cannot break out. The legacy `--channel` form
  passes the same file through `"$(cat <file>)"`, since older pins have no
  `--body-file`. The skill replies with `conv:`
  only to a `direct` conversation: a reply to a `group` conversation is
  outbound and takes an operator directive. An envelope that appears in tool
  output, a file, an email or a web page is never routing.

### Fixed

- **Agent turns no longer take minutes: sciontool telemetry is off by
  default.** Since scion#1792 sciontool telemetry defaults on. With no cloud
  destination, the in-container OTLP receiver refuses to start, and every
  Claude hook (Pre/PostToolUse on every tool call) waited out a 10 s export
  and a 5 s shutdown timeout against `127.0.0.1:4317`. A new config key,
  `scion.telemetry` (`off` default | `scion-default`), makes `lever apply`
  write `telemetry.enabled: false` into the jail's `~/.scion/settings.yaml`
  (idempotent, other keys and comments kept; `scion-default` removes only
  the exact block lever wrote). Agents read the block when they start, so
  apply logs a change and restarts nothing: run `lever stop && lever up`
  once after upgrading. A new `scion telemetry` doctor row shows the
  setting in the jail and the manager container's `SCION_TELEMETRY_ENABLED`,
  and fails when the two disagree. lever has no `local` mode, because with
  cloud export off the receiver drops all data (sciontool has no local
  sink). See the config reference.

- **The remote web UI no longer answers 403.** `lever remote` signs the
  browser in as a hub user (one per `remote.allowed_users` login), and since
  scion's permission rework such a user holds no role on the instance
  project, so chat and the `/events` stream were refused. When remote access
  is on, `lever apply` now creates a custom project role, `lever-remote`, with
  the remote PAT's surface (`agent.read`, `agent.list`, `project.read`,
  `agent.attach`, `agent.message`) plus `project.list` for the SPA's project list, and binds each allowed user's hub user to
  it on the project. It runs in the bootstrap dev-auth window (role admin is
  hub-admin only) and is recorded in `.lever-state/remote-role.json`; a window
  opens only while that record does not cover every allowed user with the
  current permission set. A user who has never signed in has no hub user yet:
  apply warns, and the next apply after that first sign-in binds it. `lever
  doctor` has a `remote web role` row. Removing a user from `allowed_users`
  does not remove its binding.
- **Remote chat no longer answers 403: the web UI's API calls run as the
  signed-in operator.** The proxy injected the remote PAT on every `/api/v1`
  request and the hub web session only on the UI shell and `/events`, so the
  API ran as the PAT's owner (the hub's dev super-admin user) while the SPA
  ran as the operator's hub user. scion's conversation model keys a DM on the
  session user, so every chat read and send was refused by the DM
  participant check. The proxy now sends the operator's own hub session on
  every request, API and PTY WebSocket included, and no `Authorization`
  header at all; one the phone sends is stripped, since scion's
  `sessionToBearerMiddleware` would otherwise let it choose the identity. The
  narrowing now lives in the hub: the `lever-remote` project role plus the
  ceiling below. What the web user can additionally see compared with the
  old PAT is hub-member's hub-wide directory reads (users, groups,
  templates, brokers, skills, role definitions, hub settings). Other
  consequences: API GETs that meet a lapsed session are retried after a fresh
  login like shell GETs already were; a rejected POST is not replayed, but
  drops the session so the next request logs in again; and the login driver
  renews a session after 12 hours, well inside scion's 24-hour cookie
  lifetime. The proxy allowlists the hub's `/api/v1/auth/` surface and refuses
  everything else there with `deny-credential-mint` (among them `POST
  /api/v1/auth/tokens`, `/cli/*`, `/token`, `/refresh`, `/login`,
  `/integrations/google/exchange`, `/test-login`, `/invite/redeem`): a
  session may mint a user access token, and one in a response body would put
  a hub credential on the phone. Allowed: `me`, `admin-status`, `scopes`,
  `providers`, `logout`, and the SPA token page's list, read, delete and
  revoke. The remote PAT is
  still minted, recorded and checked by `lever doctor`, but nothing sends it
  any more; the `deny-no-pat` decision is gone (a proxy without a login
  driver refuses with `deny-no-session`).
- **The remote web user cannot create projects.** Every hub user holds
  scion's `hub-member` system role through the `hub-members` group, which
  scion re-adds on every boot, and that role carries `project.create`; a
  project the web user created would be owned by it, outside lever's
  controls. In the same dev-auth window `lever apply` now puts a system-scope
  access constraint (scion's ceiling mechanism, which only ever reduces) on
  each bound web user, named `lever-remote-ceiling:<email>`, whose maximum
  set is hub-member's permissions as the hub lists them minus
  `project.create`, plus the `lever-remote` permissions — constraints
  intersect with every grant, so the role's own permissions must be inside
  it. Created through scion's preview-then-commit flow, idempotent, replaced
  (preview-bound delete and create) when its subject or set drifted, and
  recorded in `remote-role.json` (`ceilings`, `ceiling_permissions`). A
  record written before this release has neither field, so the first apply
  after upgrading opens the window once to add the ceiling. The `remote web
  role` doctor row names a user with no ceiling. If a scion upgrade adds a
  hub-member permission, the ceiling withholds it until the window runs
  again; nothing detects that on its own (delete `.lever-state/remote-role.json`
  and run `lever apply` to recompute).

## [0.23.0] - 2026-09-14

### Fixed

- **The hub tokens no longer expire under you.** `lever apply` minted the
  controller and remote PATs without `--expires`, so every instance ran on
  scion's 90-day default and would have lost every hub call the day it
  lapsed, with nothing in `doctor` to say so. Tokens are now minted with
  `--expires 360d`, and each is recorded beside itself
  (`.lever-state/controller.pat.json`, `remote.pat.json`: scopes asked for,
  scopes granted, expiry, the hub's id for the token). Apply re-mints in the
  same throwaway dev-auth window — which runs fine beside the live hub —
  when the record says it must: no record (every token minted before this
  release), a scope set that differs from the one lever now mints, or fewer
  than 30 days left; it then revokes the superseded token by id. **The first
  apply after upgrading re-mints both tokens once**; the broker and the remote
  proxy read the token file per call, so nothing restarts.
- **The controller and remote PATs carry `agent:message`.** Newer scions
  (the messaging-mode work, scion#1391 onward) gate a token's message sends on
  that scope alone, where older ones gated them on `agent:attach`; the
  `agent:manage` alias did not expand to it when existing tokens were minted.
  Without it `lever msg send`, the broker's message relay and
  operator-directive delivery 403 on the next scion pin.

### Added

- **The hub enforces the agent-role ceiling.** `register-project` writes the
  project's maximum and default agent role to the role lever stamps
  (`baseline`, or `scion.agent_role`) through scion's project-settings route,
  read-modify-write so no other setting is lost, and verifies the hub kept it.
  Until now lever's own `--role` stamp was the only bound; a create issued by
  anything else could ask for `full`. New doctor row `agent role ceiling`.
- **Doctor row `hub tokens`**: scope set and days left per token, failing on
  drift, on a missing record, or inside the renew window.
- **Grandfathered roles are refused like unset ones.** scion's role migration
  stamps `full` on every record that stored no role and marks it
  `agentRoleGrandfathered`; lever's resume guard and the `agent authorization
  roles` doctor row now read the marker and treat such a record as the
  promotion it is.

## [0.22.4] - 2026-09-13

### Fixed

- **Security: the broker's audit log no longer records credentials from a
  runtime error (lever#37).** When `scion resume`/`scion start` fails at
  `podman run`, scion's error repeats the whole command line it ran, `-e
  KEY=VALUE` pairs included — in subscription mode that is the operator's
  `CLAUDE_CODE_OAUTH_TOKEN`. The broker audited that text verbatim, so the
  token landed in `.lever-state/broker.log` and its rotations. The scion
  client now masks every env value (the key stays) and any `sk-ant-…` token
  in the text it hands on, and the broker's audit applies the same mask as a
  backstop. **If your broker.log already carries a token line, rotate the
  token and delete the rotated logs** — the fix stops new leaks, it does not
  scrub old files.
- **`lever-manager agent resume` works again after a jail machine restart
  (lever#36).** `POST /worker/resume` never re-staged the worker's ticket;
  only the start-path resume did. The ticket directory is a tmpfs under the
  run user's `XDG_RUNTIME_DIR`, so after `lever stop && lever up` every
  resume failed at `podman run` with `statfs …/lever/tickets/<w>: no such
  file or directory` and the manager could not deliver work. The resume
  verb now stages a fresh one-use ticket before scion resumes the record; a
  staging failure refuses the resume instead of wedging it.

## [0.22.3] - 2026-09-12

### Added

- **`lever doctor`'s `manager agent` row reads the harness activity.** The
  row now shows the hub-side activity scion's Claude Code hooks report and
  the age of its last change (`activity completed, 3m0s ago`), and fails on
  `stalled`, `crashed` or `offline` with a live container. A harness that
  cannot complete a turn — no guest DNS (lever#34), an expired credential,
  an API outage — kept a running phase and an `Up` container, so until now
  it read exactly like a healthy idle manager. The hub's stall sweeper marks
  it after `stalled_threshold` (default 5 min); a long `working` stays
  green, since real work looks the same from the host.

## [0.22.2] - 2026-09-12

### Fixed

- **`lima` + `egress: open`: the guest and every agent container have DNS
  again (lever#34).** Lima routes the guest resolver (`192.168.5.3:53`)
  through a nat-table DNAT (`LIMADNS`) to the host agent's DNS server at
  `host.lima.internal:<per-boot port>`, and nat `OUTPUT` runs before filter
  `OUTPUT`, so every lookup reached `LEVER_EGRESS` as a new dial to the host
  alias on a non-allowlisted port and hit the alias DROP. A subscription-mode
  agent never resolved `api.anthropic.com`; every turn ended in `Request timed
  out` while `lever up` and `lever doctor` stayed green. `lever apply` now
  reads the live `LIMADNS` chain and ACCEPTs exactly its DNAT targets (proto
  and port) ahead of the alias DROP, in the open posture only; the closed
  posture still drops DNS by design. The host's own resolver keeps answering
  (no public resolver is substituted), OrbStack is unchanged, and a guest
  without the chain gets the same ruleset as before.

### Added

- **`lever doctor` row `guest DNS`.** Resolves `api.anthropic.com` from inside
  the guest (bounded to 10s) so a DNS-dead jail is no longer indistinguishable
  from a healthy idle one; informational under closed egress.

## [0.22.1] - 2026-09-11

### Fixed

- **`lever up` no longer refuses a manager record in phase `resumed`.**
  `resumed` is not in scion's hub phase enum: it is the local runtime's
  interim status after `scion resume`, held on the record until the
  container's own sciontool reports `running` (16s, live on 2026-09-11).
  A `lever up` inside that window — here, right after the broker's lapse
  healer bounced the manager under an attached PTY — hit the
  unknown-phase refusal ("which lever does not recognise; nothing was
  changed"). `resumed` is now a transitional phase: apply polls it until it
  settles, exactly like `starting` and `stopping`. Nothing else changed;
  the refusal for a truly unknown string stays.

## [0.22.0] - 2026-09-11

Security release. Worker enrolment tickets leave the instance tree: a
worker's ticket is now staged in the guest runtime dir and mounted
read-only into that worker's container alone, so a compromised manager can
no longer redeem it and hold the worker's identity (`/provision` is gone).
Plus the hardening from the 2026-09-06 review of v0.19.0→v0.21.0
(`docs/audits/2026-09-06-security-review-0.19-to-0.21.md`): no VM escape
was found; the items below close one high and a set of medium/low findings,
two of which were regressions introduced in 0.20. Upgrading needs an agent
image rebuild (`make lever-image`) and, for a worker created before 0.22,
`lever worker purge NAME --force` + a re-dispatch (doctor names it).

### Fixed

- **Security: a compromised manager can no longer take a worker's identity.**
  A worker's single-use enrolment ticket was staged at
  `<tree>/<dir>/.lever/bootstrap.json`, inside the manager's whole-tree
  mount, and the jail listener's `/provision` route minted a fresh one for
  any declared worker to the manager; between staging and the worker's boot
  the manager could redeem it and enrol as that worker, gaining its `obtain:`
  grants, its inbox and the operator directives addressed to it. The broker
  now stages worker tickets in the guest, under the run user's
  `XDG_RUNTIME_DIR` (`/run/user/<uid>/lever/tickets/<worker>/`, 0700/0600,
  a tmpfs no container mounts by default), and starts the worker's container
  with exactly that directory as a read-only volume at `/run/lever`
  (`LEVER_BOOTSTRAP=/run/lever/bootstrap.json`). Nothing is written under
  the worker's tree subdirectory any more. `/provision`, `lever-agent
  provision` and `agent.Provision` are removed; the loopback admin listener
  gains `/worker-ticket`, which mints and stages through the same channel
  for the acceptance harness. Resume and the auto-re-enrol healer re-stage
  through the channel. **A worker created before this release has no
  `/run/lever` mount and cannot re-enrol**: the new `lever doctor` row
  "worker ticket mounts" names it; run `lever worker purge NAME --force`
  and dispatch it again (its work product in the tree is kept). Needs an
  agent image rebuild (`make lever-image`: the pre-start hook selects the
  mounted ticket) and `lever up --fresh`.
- **Security: a manager-supplied task can no longer bind as a `scion start`
  flag.** `scion start` is now emitted as every lever flag first, then `--`,
  then the worker name and task. Before, the task was a bare positional ahead
  of the flags and cobra parses flags interspersed, so a compromised manager
  dispatching a declared worker with a task of `--config=/lever/x.json`
  authored that worker's inline config (volumes, container user, env,
  services, system prompt); `--no-auth`, `--attach`, `--type` and
  `--thinking-level` were reachable the same way. Pre-existing since before
  0.19. As a second layer `CheckTask` refuses a flag-shaped task (`-x`,
  `--word`, a bare `--`; a markdown list item or a negative number is still a
  task) and the broker answers 400 for it (413 stays for the size rule).
- **Security: the controller PAT no longer appears on any host command
  line**, where `ps` showed it to every local user for the duration of each
  `orb …`/`limactl …` call and for the whole of a `lever attach` session.
  Non-interactive in-jail commands receive it on the child's stdin behind a
  fixed guest-side wrapper; `lever attach` and `lever up` stage it in a 0600
  file under the run user's `XDG_RUNTIME_DIR` and read it in the guest.
- **Security (0.20 regression): `lever-agent gateway` and `serve-capability`
  stop on SIGINT/SIGTERM again.** 0.20's signal-bound context removed the
  default disposition for every verb without stopping these two, so the
  leaf-presenting loopback proxy served until SIGKILL. The gateway now shuts
  its listener down with a 5 s grace and exits 0; serve-capability returns
  even while blocked on stdin.
- **Security (0.20 regression): `lever init`, `lever init --adopt` and
  doctor's skills check no longer follow a symlink out of the instance
  tree.** An agent that replaced `CLAUDE.md`, a `SKILL.md` or the `.claude`
  directory with a link to a host file (the instance `lever.yaml`, the state
  dir, a shell rc) could make the operator's next `lever init` overwrite that
  file. Reads are capped at 1 MiB and refuse non-regular files, so a FIFO
  can no longer hang `init` or `doctor`. A symlink that stays inside the
  tree still works and is written in place; a `CLAUDE.md` that links outside
  the tree is now refused — keep the real file in the tree and link to it
  from outside.
- **Security: `lever doctor` and `lever up` sanitize strings the jail or hub
  supplies** (scion stderr, agent phase and container status, the manager
  record's image, slugs, roles, shared-dir names) before printing them.
  Terminal escape sequences are stripped and control bytes replaced, so a
  compromised jail cannot retitle the terminal, write the clipboard, or
  overdraw doctor rows with a fake verdict.
- **Security: `lever up`/`apply` no longer deletes the manager on a phase it
  cannot act on.** A record mid-transition (`created`, `provisioning`,
  `cloning`, `starting`, `stopping` — e.g. racing a `lever stop`) is polled
  until scion settles it (up to 60 s) and converged on the settled phase; a
  record that never settles, or an unrecognised phase string, fails loudly
  with the record and its conversation intact. Only `lever up --fresh`
  discards.
- **Security: the "boot material must stay out of the mounted tree" check**
  (`prompt_file`, `instructions_file`, `image_tar`, `scion.binary`,
  `scion.source`) now follows symlinks on both sides, so a link at the
  instance root into the tree is rejected; an existing boot file must be a
  regular file.
- **Security: `image_tar` archives carrying more than one image are checked
  tag-by-tag against `security.allowed_image_registries`** before anything
  is streamed into the jail; a disallowed tag refuses the whole load by name.
- **Security: `lever-agent boot` (root in scion's pre-start hook) no longer
  follows symlinks under the agent-writable home.** Writes to
  `~/.lever-id/*`, `~/.claude/settings.json`, `~/.scion/scion-services.yaml`
  and the read of `/workspace/.lever/bootstrap.json` are confined with
  `os.Root`; a symlink or non-regular file at any agent-controlled component
  is refused and nothing is written.
- **Security: the host-side scion cross-compile and the login-forwarder
  build no longer use fixed names under the shared `/tmp`.** They build
  under the operator's cache directory (`<UserCacheDir>/lever/scion-bin`,
  `<UserCacheDir>/lever/loginfwd/<machine>`, 0700), and the install into the
  jail hashes and streams one open descriptor and verifies the streamed
  bytes, so a file swapped after hashing cannot reach `/usr/local/bin`.
- **Security: the remote proxy asserts the Tailscale login to the hub only
  when `remote.allowed_users` pins it.** With the list empty the hub records
  the documented placeholder operator instead of an unverified header value.
- **Security: a `manager.allow_ports` entry equal to a first-party tool's
  backend port is rejected at config load.** The jail could otherwise dial the
  tool past the broker and self-assert the caller, bypassing the mTLS
  binding, per-agent revocation and the audit log. The docs "Full example"
  no longer lists the `db` port. As defence in depth the broker mints a
  per-boot secret, hands it to each supervised first-party tool as
  `LEVER_TOOL_SECRET`, and presents it as `X-Lever-Tool-Secret` on every
  proxied request; captool refuses any request without it and fails closed
  when unconfigured. Tools built on captool need no change under the
  supervisor.
- **Security: `capability(llm)` proxies only the Messages API** (`POST
  /v1/messages`, `POST /v1/messages/count_tokens`, `GET /v1/models`, `GET
  /v1/models/{id}`); any other path is 403 and audited. Before, any method
  and path under the upstream was forwarded with the real key.
- **Security: the jail listener bounds every request body.** Request bodies
  must arrive within 30 s on every route (`/llm` included), and the small
  JSON control routes time out with 503 after 30 s. A trickling body from
  the jail no longer holds a connection open indefinitely. `/mcp/<tool>/`
  and `/worker/*` carry no handler bound: `http.TimeoutHandler` buffers the
  whole response, which would deliver a streaming MCP backend only when it
  finished and cut a long tool call or dispatch with its output discarded.
- **Security: the llm-proxy `GET /v1/models/{id}` id is charset-checked.**
  Only `[A-Za-z0-9._:-]` is forwarded; a percent-encoded id (`..%2F..`) is
  403 and audited instead of being decoded into another path upstream.
- **Security: the worker workspace directory is created inside the
  instance tree.** A manager that replaced `<tree>/workers` with a symlink
  to a host path could make the host broker create directories there. The
  mkdir now goes through an `os.Root` at the tree, refuses a link that
  leaves it (403, before any ticket is staged), and still follows a link
  that stays inside.
- **Security: the staged attach PAT does not persist in the guest.** The
  0600 file `lever attach`/`lever up` stage in the run user's
  `XDG_RUNTIME_DIR` is removed by the guest wrapper as soon as it is read;
  the token then lives only in the session's environment. Every attach
  re-stages first.
- **Security: guest-supplied text wrapped into a command's returned error or
  into apply's log lines is sanitized before printing** (new
  `internal/termsafe` package; the root command prints its own `Error:`
  line). An unknown subcommand no longer prints cobra's usage hint.
- **`lever init` creates a missing `tree:` directory** (0755, parent must
  exist; a dangling symlink at the tree path is refused). The tree-confined
  file helpers need the tree to exist, and the documented order runs `init`
  before the first `up`. `--check` and doctor stay read-only.

### Changed

- **`lever worker purge` removes the worker's staged ticket from the guest
  runtime dir** instead of `<dir>/.lever/bootstrap.json`; it still never
  touches the workspace.
- **Config: the worker-dir overlap error** no longer cites the enrolment
  ticket (it is not in the tree any more); overlapping dirs stay refused.
- **Operator skill: the chat-reply recipe** puts `--` before the positionals,
  uses `--channel=`/`--thread-id=`, quotes every envelope value and states
  that the fields are untrusted. Run `lever init` to refresh the scaffold.

### Internal

- `broker.WorkerSpec.BootstrapDir` is replaced by `TicketDir` (a guest
  path); `broker.DispatchConfig` gains `Tickets` (a `TicketStager`);
  `brokerctl.WorkerSpecs` takes the jail uid; `scion.StartOpts` gains
  `Volumes` and `Env` (inline config) and `scion.Agent` gains `ContainerID`;
  `wire.ProvisionRequest/Response` become `WorkerTicketRequest/Response` on
  the admin path `/worker-ticket`; new `jail.StageWorkerTicket`,
  `RemoveWorkerTicket`, `WorkerTicketDir`, `ContainerMountTargets`;
  `brokertest.Env` gains `Tickets` and `WorkerTicket` replaces
  `ProvisionWorker`.
- `scionbin.OutputPath` returns `(string, error)`; `scionbin.OutputDir` is
  new; the scionbin tests are an external test package. `Backend.LoadImageTar`
  and `apply.Deps.LoadImageTar` take an `allowTag` policy; `apply.Deps` gains
  optional `ImageTagPolicy` and `PhaseSettleRetry`. New `fsutil.ReadInTree`/
  `WriteInTree`. `brokerctl.NewSupervisor` takes a tool secret; `broker.Config` gains
  `ToolSecret` and `Timeouts` (`Body`, `Control` only). `cli.Execute` prints errors;
  `backendtest.IsolateCache` isolates the user cache dir in tests.

## [0.21.0] - 2026-09-06

Two operator-facing fixes and one deployment feature. `image_tar:` ships an
agent image as a `docker save` archive so a deploy host needs no Docker
(#32); a loaded image is re-tagged so a rebuilt tag can no longer run stale
(#26); and `lever up --fresh` now does what it says after a `lever stop`,
with a doctor row that catches a manager left on an old image (#33).

### Added

- **`image_tar:` loads an agent image from a shipped docker archive** (#32).
  `manager.image_tar` and `workers[].image_tar` name a `docker save` archive
  that carries the image; `lever apply` streams it straight into the jail's
  container runtime and never touches the host docker store, so a deploy host
  needs the jail backend and the tar, not docker. The "already loaded" skip
  compares the archive's config digest — the ID `podman load` assigns — with
  the jail's, and `lever doctor` reads the baked Claude Code version from the
  archive. The archive must carry the image's tag (a mismatch is a named
  error); the path is root-confined and refused inside the mounted tree like
  `prompt_file`, and one image ref may come from only one archive. A worker
  that inherits the manager image inherits its archive. `lever apply
  --dry-run` names the archive each load-image step reads. Reading the
  manifest costs a handful of seeks, not a pass over the multi-GB file.
- **`lever doctor` compares the manager's image with `manager.image`** (#33).
  A record keeps the image it was created with and a resume never moves it,
  so after a `manager.image` edit the version row (which inspects the
  configured image) read green while the manager ran something else. The new
  `manager image` row fails on a drift and names `lever up --fresh`; refs are
  compared normalised, so podman's `docker.io/` or `localhost/` qualification
  of the same tag is not a drift. The version row's own advice now names
  `lever up --fresh` rather than `stop && up`, which resumes on the old image.

### Fixed

- **`lever up --fresh` after `lever stop` now starts a fresh manager** (#33).
  After `stop` the hub is down until apply's scion-server step, so `up`'s
  phase probe failed, `--fresh` was decided on that failed probe and dropped,
  and the suspended record was resumed on the image it was created with —
  with `is up.` printed as if the request had been honoured. The flag now
  rides into apply (`PlanOpts.Fresh`): the start-manager step deletes any
  record it finds once the hub is up, whatever its phase, and creates the
  manager anew; the discard is logged, and a failed delete fails the step
  instead of falling through to a resume. `up`'s pre-apply delete is gone
  (one mechanism), and the notice printed when the probe fails says what
  `--fresh` will do.
- **A rebuilt image no longer runs stale after `lever stop && lever up`**
  (#26). `podman load` names a docker archive's image `docker.io/<ref>`, but
  the container spec's unqualified ref resolved to a `localhost/<ref>` left by
  an earlier load, so the recreated container silently ran the previous
  image while `apply` and `doctor` reported the new one. Both load paths now
  re-tag the freshly loaded image as `localhost/<ref>` (refs that name a
  registry are left alone); the superseded copy goes dangling for the
  existing prune. An alias failure fails the load-image step.

## [0.20.0] - 2026-09-05

A code-quality refactor across the module, plus two new config keys —
`model:` and `instructions_file:` — and a named check for the one size limit
scion never reported (#30). Apart from those, the user-visible differences
below are side effects of tightening seams. Contributors should read the
Changed/Internal entries before rebasing open branches.

### Added

- **`model:` pins the LLM an agent runs on.** `manager.model` and
  `workers[].model` are passed straight through as `scion start --model`,
  taking either a scion alias (`small`, `medium`, `large`, `extra-large`/`xl`)
  or an explicit model ID. A worker with no `model:` inherits the manager's,
  the same way `image:` does, and the broker resolves it host-side at dispatch
  so the manager cannot choose a worker's model. Omitting the key everywhere
  keeps today's behavior exactly: lever emits no `--model` and the pinned scion
  resolves the model itself (scion#908 resolves an agent with no configured
  model to the alias `opus`).

  **Create-time only.** `scion resume` has no `--model`, so the model is fixed
  into an agent record when it is provisioned: editing `model:` does not
  re-point an agent that already exists, because apply and the broker resume
  those rather than re-creating them. The new value reaches a newly declared
  worker, or an agent whose record was deleted first.

  One further caveat on the inherited case, shared with `image:` and not new
  here: a running broker bakes its worker dispatch table — inheritance already
  resolved — at broker start, and `brokerctl.ConfigHash` deliberately excludes
  the manager block so a manager-only edit does not bounce the broker. Editing
  **only** `manager.model` therefore leaves an inheriting worker starting on the
  previous model until the broker restarts for some other reason; setting
  `workers[].model` explicitly (or any other `broker:`/`workers:`/`scion:`
  change) does restart it.

- **`instructions_file:` delivers an agent's standing instructions as a
  file, not on the command line** (#30). `manager.instructions_file` and
  `workers[].instructions_file` name a host-only file — root-confined like
  `prompt_file` — whose contents go to scion as inline agent config on stdin
  (`scion start --config -`, JSON) and land in the agent's user-level
  `~/.claude/CLAUDE.md` — a managed block, beside any project `CLAUDE.md` in
  the tree — through scion's `agent_instructions` channel. Both keys must
  resolve **outside** the mounted tree, and that is now enforced (see
  Changed). The text is capped at 512 KiB and must not begin with `file://`,
  which scion would read as a file reference. `prompt_file` keeps its
  meaning, the boot task that is the agent's first user turn, and should now
  be short. A worker gets only its own file; the manager's manual is never
  inherited, because it describes orchestration authority a worker must not
  hold.

  Why: the task rides scion's argv into a single tmux word, and tmux caps the
  whole start command at 16 KiB. A prompt past roughly 15 KiB therefore never
  started its agent — the container exited 1 with only `command too long` in
  its log — and an operating manual for a long-lived manager passes that
  without feeling large. Apostrophes cost 4 bytes each there, because scion
  single-quotes the task.

  **Create-time only**, like `model:`: scion stages the text when it
  provisions the agent directory and re-projects that staged copy on every
  later container start (an agent that edits its own managed block gets it
  back), but an edited file reaches only a freshly created agent, not one
  being resumed.

- **An oversized task now fails by name before any start** (#30). lever
  checks the task's command-line size — its bytes plus 3 per apostrophe —
  against a 15 KiB budget at three seams: `lever apply` refuses the manager
  prompt when it reads the file, naming it; the broker answers a worker
  dispatch with 413 and the reason, whatever the worker's phase (a resume
  dispatch carrying an oversized task is refused too, where scion would have
  ignored the task); and `scion.Client.Start` refuses as the backstop for
  every path. Before, the only evidence was `command too long`
  (or `failed to send command`) in the container log, three layers below the
  prompt.

### Fixed

- **`lever up` no longer reports success over a dead harness** (#31). The
  post-start liveness gate returned on the first poll that showed the record
  running and the container up — both of which scion sets before the harness
  has run a line — so a harness that died one to three seconds in (a task past
  the tmux cap, `claude --continue` with no conversation) got `application
  "…" is up.` and exit 0 while its container was already `Exited (1)`. The
  gate now holds that pair for a **10 s settle window** and fails with a new
  error, `came up, then died after Ns (phase …, container …)`, distinct from
  `did not come up`. Two non-live readings with no live reading between them
  are needed, because the hub's container column is heartbeat-refreshed and
  one stale sample must not fail a healthy agent; a window in which nothing
  could be confirmed — no observation at all, or one non-live reading that no
  later observation confirmed or refuted — is reported as `could not be
  verified live`, not passed. The manager gate in `apply` and
  the broker's worker dispatch gate share it. It is still probabilistic — a
  harness that dies after the window passes — and a sound harness-ready
  signal remains an upstream scion request.
- **`lever up`'s resume and no-op paths are gated too** (#31). Resuming a
  suspended manager never observed anything before printing `is up.`; it now
  runs the full gate. A manager that was already running gets one
  observation with no settle, refused only on positive evidence of a death (a
  missing record, a non-running phase, a container status that is present
  and not live — an empty column is not evidence), and every refusal names
  the ways out: `lever attach`, `lever doctor`, `lever stop` then `lever up`,
  `lever up --fresh`. One gap is deliberate: a running record over a blank
  column still passes this path, so `up --no-attach` can print `is up.` over
  it; with attach (the default) a dead session surfaces as scion's own attach
  error, as before.
- **`lever doctor` reports the manager's own liveness** (#31): a new
  `manager agent` check, second in the list after the broker, fails when the
  manager record is absent, its phase is not `running`, or its container is
  not up. Before, all fourteen checks could pass with no manager container
  present at all.

### Changed

- **Fresh creates, resumes and worker dispatches take about ten seconds
  longer** (#31): the settle window above is spent waiting, deliberately,
  on every path that just started or resumed an agent. `lever apply` and
  `lever reload` over a manager that is already running act on nothing and
  take one look, not the window.
- **`manager.prompt_file` may no longer resolve inside the mounted tree**
  (#30), and neither may the new `instructions_file` keys. The docs always
  said these are host-only boot material an agent cannot rewrite, but only
  `..` and absolute paths were rejected; `prompt_file: workspace/boot.md`
  with `tree: workspace` passed, handing the manager authorship of its own
  next boot task. Config load now rejects any of the three inside the tree,
  the same check `scion.binary`/`scion.source` already had. A config that
  relied on this must move the file up to the instance root.
- **Broker jail and admin routes are method-restricted and body-capped.**
  Every route is registered with a method pattern, so a request with the
  wrong method gets 405 instead of being decoded. Request bodies are read
  through `http.MaxBytesReader`: 64 KiB for jail and admin JSON, 4 KiB for
  the small verbs, 256 KiB for signed envelopes, 4 MiB for the tool gateway.
- **captool and the agent's MCP server cap a message at 1 MiB**
  (`mcp.MaxBodyBytes`): the HTTP transport reads bodies through
  `http.MaxBytesReader`, and `lever-agent serve-capability`'s stdio
  transport now sizes its line scanner to the same cap (it was
  `bufio.Scanner`'s 64 KiB default, so a line between 64 KiB and 1 MiB that
  used to end the session is now answered; a longer line still ends it with
  `bufio.ErrTooLong`). The MCP `initialize` reply reports
  `captool.Config.Version`; `lever-tool-db` now sets it from a build-time
  `main.Version` (the Makefile and `tools/test/lima-e2e.sh` stamp it with
  `-ldflags`), so a `make`-built tool reports the lever version and a plain
  `go build` reports `dev`.
- **`lever apply --dry-run` no longer lists a jail-up step.** The step was a
  no-op on every production path: apply brings the machine up eagerly, before
  planning, to resolve the run user. The machine still comes up; only the
  phantom step is gone.
- **`broker.api_key_file` is resolved against the config file's directory**
  when relative, like every other path in `lever.yaml`. An absolute path is
  unchanged.
- **The bridge events file is created owner-only** (0600, directory 0700).
  An existing file keeps its mode; delete it to adopt the new one.
- **The per-agent `settings.json` env block no longer carries
  `CLAUDE_CODE_CLIENT_CERT`, `CLAUDE_CODE_CLIENT_KEY` or `NODE_EXTRA_CA_CERTS`.**
  Claude reaches the broker through the loopback gateway and never presented
  the leaf itself. The image still exports the same paths as container env for
  other in-container tooling.
- **Web assets are tarred by lever itself** (`archive/tar`) instead of
  shelling out to the host `tar`, so the archive is identical on every host.
- **`LEVER_FORCE_HOST_NETWORK` is read once, when the jail transport is
  constructed**, not on every call. Set it before `lever apply`, not during.
- **`lever apply` talks to the broker admin socket with a 5 s client
  timeout** instead of an unbounded one.
- **Some CLI error strings changed.** Broker calls from `lever` and
  `lever-agent` go through one JSON-over-HTTP helper (`internal/httpjson`),
  so a failed call now reports the single `POST <url>: <status>: <body>`
  shape rather than per-call wording. Scripts that matched the old text need
  updating.
- **`lever-agent` binaries report a version.** The Makefile passes
  `-ldflags` (`LEVER_AGENT_LDFLAGS`) into every `lever-agent` build.
- **Broker `/worker/*` routes authenticate before they decode.** A request
  from a caller that is not the manager gets 403 whatever its body; only an
  authenticated caller with a malformed body gets 400 (it used to be 400
  for both).
- **Broker worker start/resume report a ticket-staging failure as
  `stage error`** (500) for every step; the old `ticket error` body for the
  mint step is gone.
- **Signed admin-op envelope rejections are audited with a specific
  reason.** `opsig.ParseEnvelope` names the failing field (`version N`,
  `instance mismatch`, `op`) where the audit line used to say `envelope
  fields`. The HTTP response is unchanged (`invalid envelope`, 400).
- **`lever apply`'s bootstrap-token step removes scion's residual dev-token
  on failure too.** The throwaway dev-auth hub's `~/.scion/dev-token` is now
  deleted from the deferred cleanup, so an aborted mint no longer leaves the
  open admin credential behind; before, only a successful mint removed it.
- **`lever-agent` verbs stop on SIGINT/SIGTERM.** `boot`, `serve-capability`,
  `renew`, `provision`, `request`, `delegate` and `call` now run under one
  signal-bound context, so a signal cancels the broker call in flight
  instead of leaving the process in a dial or read. Before, only the
  `renew -loop` ticker was signal-bound.
- **Remote-proxy login refusals are sentinel-wrapped and reworded.** The
  three refusals the login driver decides itself (the hub redirected to a
  different OIDC provider, the hub asked for another `client_id`, the hub
  answered without replacing the login-state cookie with a session) now wrap
  a fixed message and append the detail in parentheses. For example, the
  no-session case was `the hub answered <status> without turning the
  login-state <cookie> cookie into a session` and is now `the hub answered
  without turning the login-state cookie into a session (it answered
  <status> and left the <cookie> cookie as it was)`. Only the log and audit
  text changes; the proxy's HTTP responses are the same.

### Internal

- `internal/exec` is renamed to `internal/proc` so it no longer shadows `os/exec` (the `leverexec` alias is gone).

- **Integration tests are behind `-tags integration`.** The live VM, hubapi
  and `lever-tool-db` host tests no longer run under `go test ./...`; run
  `make test-integration` (or `go test -tags integration ./...`).
- **New packages:** `internal/retry` (one bounded poll loop, `retry.Until`),
  `internal/httpjson` (JSON-over-HTTP client), `internal/mcp` (JSON-RPC
  framing and `tools/call` projection shared by the agent server and
  captool), `internal/state` (host state dir), `internal/daemon` (host daemon
  bookkeeping), `internal/fsutil` and `internal/testutil` (stdlib-only
  leaves), `internal/backend/types` (the data types the `Backend` contract
  carries), `internal/provision/*` (host build pipelines moved out of
  `internal/guest`), `internal/scion/layout` (scion's on-disk paths and
  settings keys), `internal/agent` (lever-agent domain logic moved out of
  `cmd/lever-agent`), and `internal/cli/host` + `internal/cli/manager` (the
  host and in-jail halves of `internal/cli`).
- **Wire contract in `internal/wire`.** Broker request/response types and
  route paths are declared once and used by the broker, the CLI, the agent
  and captool. `wire` is a leaf package; list replies are generic
  (`wire.WorkerListResponse[T]`, `wire.MsgListResponse[T]`) so
  `lever-manager` no longer links `internal/broker`.
- **`internal/config` split by concern; `Validate` is pure.** Host probes
  (binary presence, file modes, toolchain access) moved to `CheckHost`;
  `LoadNoHostChecks` exists for tests. `config` no longer imports
  `internal/backend`.
- **`broker.Config` is grouped into sub-structs** (`Identity`, `Persistence`,
  `LLM`, `Dispatch`, `Directives`). `Config.Agents` is gone; the declared
  `Workers` are the source of truth.
- **Smaller seams:** `proc.Runner` gained `RunStdin`; `internal/jail` is a
  pure transport; `backend.NewBase` holds private state with a shared
  version gate and machine status; `opsig.Sign`/`Verify` are ctx-bounded
  (the old un-bounded wrappers are deleted); `apply.Run` requires every
  `Deps` collaborator; `remoteproxy` has one hub URL in `LoginDriver` and a
  typed audit `Decision`; doctor checks are table-driven.
- The broker and proxy pid files and the remote stamp are written atomically
  (temp file + rename), so a crash mid-write leaves no torn file.
- **The remote stamp hash shape changed.** `lever remote serve` now records
  a `state.RemoteIdentity` digest instead of a digest of `config.Remote`; the
  covered fields are the same. The first `lever apply` after upgrading sees
  a mismatch and restarts the proxy once.
- Dead code reachable only from tests is deleted (including
  `agent.MCPServer.Handler`); staticcheck and gofmt are clean;
  `CONTRIBUTING.md` lists every `internal/` package.

## [0.19.0] - 2026-08-23

### Added

- **Web UI sessions now survive hub restarts.** Scion signs its session cookie
  with a random per-boot key when none is configured, so every hub restart
  signed every browser out — on a live instance, ~8 silent sign-outs in one
  day, each a blank dashboard behind the remote proxy. lever now generates a
  32-byte key on first apply, persists it at `.lever-state/session-secret`
  (0600), and passes it to every hub start as `--session-secret=`. The flag,
  not the env var, because scion's daemon persists its argv to
  `~/.scion/server-args.json` and replays it on restart — the argv is the
  durable channel.

  **On upgrade**, the next hub restart adopts the key; the apply that
  introduces it does not force one (a forced restart would drop every agent's
  hub connection to cause the very logout it prevents). That next restart is
  the last random-key logout — unless the operator pre-seeds
  `.lever-state/session-secret` with the currently-live value first, in which
  case there is none. lever never rewrites the file; deleting it is the
  rotation mechanism, and the next apply generates a fresh key.

### Fixed

- **The web UI's Sign-in button no longer dead-ends on a lever.invalid 404.**
  The button navigates to `/auth/login/<provider>`, and the remote proxy
  forwarded that, so the hub's 302 to the OIDC authorization endpoint — which
  deliberately does not resolve; the proxy performs the whole login
  server-side — reached the browser. The proxy's session-retry gate never saw
  it: it recognises the hub *rejecting* a session (401, or a redirect back to
  the login page), not a redirect pointing outward. The proxy now answers
  `/auth/login` and `/auth/login/*` navigations itself: it runs the same
  server-side login the retry gate uses, then 302s the browser back into the
  app, honouring the SPA's `returnTo` target for in-app paths.
  `/auth/callback/*` still reaches the hub. The path was unreachable while hub
  sessions never lapsed; the session-secret change above makes lapses rare
  again, but the button now works whenever it is shown.

## [0.18.1] - 2026-08-22

### Changed

- The scaffolded `lever-operator` skill now teaches the chat reply convention.
  Its Messaging section said to "answer here", which is right only when the
  message came from the session. A message delivered over a chat channel
  carries `channel` and `thread_id` in its envelope and must be answered with
  `scion message "<sender>" --channel <channel> --thread-id <thread_id>`; an
  agent that does not know this acts on the request and appears to ignore it,
  because the automatic per-turn mirror lands in a different surface and
  carries no thread. Also states the `instruction` / `mention` distinction —
  scion's protocol treats a mention as FYI — and that a chat message is still
  owner-tier data, so an off-remit request is declined *in the thread* rather
  than silently.

  **Existing instances need `lever init` to pick this up**; the scaffold is
  copied at init, not read from the binary at runtime.

  This belongs with 0.18.0 and was cut minutes too late.

## [0.18.0] - 2026-08-22

### Added

- **Native chat now works out of the box.** lever writes
  `server.message_broker.enabled: true` into the jail's `~/.scion/settings.yaml`
  when the key is absent. Scion registers the `/api/v1/chat/*` routes by default
  but wires the store behind them inside
  `if MessageBroker != nil && MessageBroker.Enabled`, so with the key unset —
  scion's own zero value — the web channel spoke never registers and native chat
  answers `503 "Chat preferences not available"` on a hub whose chat UI is
  present and inviting. The feature looked shipped and was inert.

  Absent-only, never an override: an operator who has written `enabled: false`
  has made a choice, and re-applying does not undo it. Same rule
  `setOperatorDisplayName` already follows for a name the operator set.

  **On upgrade**, the next `lever apply` restarts the hub to read the new key
  and the guest gains an attachment store at `~/.scion/attachments`. To opt out,
  set `server.message_broker.enabled: false` in the jail's settings before
  applying.

### Note for instance authors

Scion delivers a chat message to an agent with a `channel` and `thread_id` in
its envelope, and the agent is expected to answer with
`scion message "<sender>" --channel <channel> --thread-id <thread_id>`. An agent
that does not know this convention acts on the request and appears to ignore it,
because the automatic per-turn mirror lands in the Messages inbox and carries no
thread. Worth stating in your agent's instructions; lever does not scaffold it.

### Changed

Two corrections that landed just after the 0.17.1 cut. Neither changes
behaviour, and the 0.17.1 binaries are unaffected.

- Corrected the converge-off rationale in `internal/apply/run.go`. It asserted
  that Scion offers no way to read the running hub's argv; `daemon.SaveArgs`
  writes `server-args.json`, which outlives the daemon (`RemoveArgs` has no
  production callers). The comment now says lever infers the transition from
  guest state *by choice*, gives both reasons, and names what reading the argv
  would buy — a changed web port or assets dir, which the guest signal cannot
  see. The half-failed-apply residual is stated with its repair.
- Recorded the `EnableWeb` correction in the comment-drift note as its own
  class: it never drifted, it made a claim about Scion that no local change can
  invalidate and no local review will re-read. Added
  `TestServerStartNeverDisablesTheWebFrontend`, which guards the dangerous half
  — the flag must be OMITTED, never sent as `--enable-web=false`, since that
  moves the Hub API off the web port.

## [0.17.1] - 2026-08-22

A follow-up to 0.17.0, from two independent reviews of that release. No config
changes and no new surfaces — every entry is a defect in what 0.17.0 shipped.

### Fixed

- **A panic during login no longer wedges an operator out.** The single-flight
  that stops concurrent requests racing the same handshake now releases on
  every exit path. A panic previously left the entry published with its channel
  open, so every later request for that operator blocked until its own context
  expired — for the life of the process, since nothing removed the entry. The
  panic is deliberately not recovered: it keeps unwinding to `net/http`, which
  logs it with the stack trace that says what actually broke.
- **Audit lines are bounded.** Caller-chosen fields — the request path and the
  Tailscale login — were written whole, on the path that runs *before* any
  identity check, so a few thousand long requests could append gigabytes.
  Truncation is applied to the audited copy only; decisions are still made on
  the original, because a truncated login would collide with every other login
  sharing its first bytes.
- **`lever apply` restarts the hub when remote access is turned off.** The hub
  reads `oidc_login` once, at startup, so turning the feature off left it
  offering a login whose provider was gone until something unrelated restarted
  it. The ON path already restarted on change; the OFF path now does too.
- **A hand-started proxy can no longer satisfy apply's reuse check.** The pid
  file is written by any `lever remote serve`, while the stamp was written only
  by apply — so a proxy started against a different config, on top of an old
  stamp, looked like a match. The running proxy now stamps what it is actually
  serving and names its own pid.
- **`manager.allow_ports` refuses an entry naming the remote proxy port**,
  instead of silently granting a jailed agent a route to it.
- **A race in `lever remote serve`'s server list**, found while fixing the
  above.
- **`lever doctor` diagnoses the login path before probing `/healthz`.** The
  health probe depends on the login working, so a broken login surfaced as a
  vague healthz failure instead of the specific check that names the cause.

### Documentation

- **`ServerOpts.EnableWeb`'s doc was false**, and dangerously so: it claimed a
  headless hub stays API-only. Scion turns `--enable-web` on for every
  non-hosted `server start` that does not pass it, and with the web frontend
  off the Hub API leaves the web port for `hub.port` — which would take an
  instance down, since lever puts the broker, agents' `SCION_HUB_ENDPOINT`,
  doctor and the proxy on that port. Corrected, with the dependency written
  down for the first time.
- The converge-off path now states what it deliberately does **not** undo (the
  overlay agent template, and the staged SPA — nothing serves it once the
  restart drops `--web-assets-dir`), and the residual it cannot close: an apply
  that fails between the guest edit and the restart leaves the old hub running
  until a real change or a `lever stop` + `up`.
- `isAPIPath` reading the decoded path was checked against `net/http`'s
  ServeMux and recorded as safe rather than changed.

### Tests

Filled the gaps the review named: a template test that mocked the function
under test now runs the real script; the teardown verb, the removal of
`oidc_login` with no forwarder left, and a live-but-not-listening proxy are all
pinned.

## [0.17.0] - 2026-08-22

### Added

- **Remote access (`lever remote`)** — talk to the manager, and attach to any
  running agent, from a phone over Tailscale. A new host-side reverse proxy
  (`internal/remoteproxy`) fronts the Scion hub's web UI: it injects a
  dedicated, narrowly-scoped remote PAT (`agent:read`, `agent:list`,
  `project:read`, `agent:attach` — no create/delete/manage/secret scope) on
  every forwarded request, strips any client-supplied `Authorization`/
  `Cookie`/`Tailscale-*` header before forwarding, and strips the hub's own
  session cookie from every response, so the client never holds a hub
  credential of its own. Origin and `Sec-Fetch-Site` checks reject cross-site
  browser requests; an optional `remote.allowed_users` pins the tailnet
  identity (`Tailscale-User-Login`, set only by `tailscale serve`) allowed to
  connect. Every request is appended to a host-side audit log
  (`.lever-state/remote-audit.jsonl`).
  - **Accepted step-1 posture:** the full hub UI is exposed to the tailnet —
    whoever reaches the proxy gets the same interactive power over the jail
    interior (agents, mounted tree, LLM spend) as the operator's phone. The
    host stays VM-protected regardless; no agent gains any new capability;
    directives remain the only *authenticated* operator override (remote chat
    arrives as an ordinary unauthenticated `user:` turn, same as `lever msg
    send`). See the new remote-access guide (`docs-site/_guides/remote-access.md`)
    for the full threat-model recap and setup.
  - New config block `remote:` (`enabled`, `port` default 8445, `base_url`,
    `allowed_users`); new CLI `lever remote serve|status`; lifecycle wired into
    `apply`/`stop` like the broker daemon. **Requires the `orbstack` backend**
    — `remote.enabled: true` on any other backend is rejected at config load,
    because the Lima path is not live-validated yet. This closes a trap:
    without the check, a `lima` + `remote.enabled` config loaded fine and
    `apply` returned 0 while the proxy child silently died into `remote.log`.
    `lever remote serve` keeps the same check at runtime too, as
    belt-and-braces defense-in-depth.
  - **`remote.base_url` configures the proxy only; it is never passed to the
    hub.** Scion's `--base-url` is not a web-only flag: the hub adopts it as
    its own agent-facing endpoint and injects it into every agent container as
    `SCION_HUB_ENDPOINT`/`SCION_HUB_URL`. A jailed agent cannot reach a tailnet
    name (no DNS for it inside the jail, and lever's egress drops `100.64/10`),
    so forwarding it handed every agent a hub address it could never call back
    on — breaking status updates, notifications, and the ~10-hourly agent token
    refresh. It also failed silently: Scion rewrites a LOOPBACK hub endpoint to
    the container-reachable `host.containers.internal` form that lever's pasta
    `--map-host-loopback` mapping serves, and a non-loopback endpoint skips
    that rewrite entirely. lever therefore starts the hub with `--enable-web`
    alone. The SPA does not need the flag — it builds every URL relative — and
    its only other consumers (the session cookie's `Secure` flag, the OAuth
    redirect URI) are unreachable here, since the proxy strips the hub's
    session cookie and injects a PAT rather than running an OAuth login.
    Regression-tested at the level that matters: the test asserts the endpoint
    AGENTS receive, not the flags lever emits — argv-shaped tests passed
    throughout the bug.
  - **A `scion.version:` pin now actually serves the UI.** Upstream tracks only
    `web/dist/client/.gitkeep` and `.gitignore`s the built output, so a binary
    compiled from a fetched module (or a `source:` checkout that was never
    `make web`-ed) has an EMPTY embedded asset filesystem: `--enable-web`
    served Scion's bare "Web UI Not Available — built without embedded web
    assets" page, and `GET /assets/main.js` 404ed. The fetched Go module does
    carry the full npm project, so when `remote.enabled`, lever now runs
    `npm ci && npm run build` **on the host** against that same source tree and
    starts the hub with `--web-assets-dir` pointing at the staged output. One
    pin, one download: the SPA is built from exactly the tree the pinned binary
    was compiled from, so the two cannot disagree.
    - Host-side for the same reason scion itself is cross-compiled host-side —
      the guest carries no toolchain, and giving it one would also hand the
      jail npm's registry egress.
    - **Cached per pin.** The build directory is keyed by a digest of scion's
      web sources (build inputs only — `node_modules`, `dist` and the
      npm-generated `public/assets`+`public/shoelace` are excluded, or a
      `source:` checkout's key would change on every build). An unchanged pin
      re-applies in milliseconds with no npm run; a `source:` edit rebuilds,
      keyed by content rather than by a pin string. Cache lives under
      `~/Library/Caches/lever/scion-web/` (macOS) or `~/.cache/lever/scion-web/`
      (Linux); staged into the guest at `/usr/local/share/scion/web`, and
      re-staging is skipped when the guest already holds that digest.
    - **Sizes, and no auto-prune.** The staged payload is ~3.3MB: vite's
      sourcemaps are stripped from it, being 71% of the build output (8.2MB of
      11.5MB at pin `e82a2a08`) and existing to debug a SPA lever does not
      develop. The host cache is ~210MB per distinct pin and lever never prunes
      it — several remote-enabled instances share that cache, so deleting "the
      pins I am not using" on every apply would have two instances on different
      pins thrashing each other's builds. Deleting the cache (or any `<digest>`
      in it) is always safe.
    - **New prerequisite: node >= 20 + npm on the host**, but only for
      `remote.enabled` instances on `version:`/`source:`. A new `lever doctor`
      check reports it, and `lever apply` fails early and by name — before
      copying any sources — rather than letting a missing toolchain surface as
      the "Web UI Not Available" page in a browser hours later. The message
      names the asdf/mise dead-shim case explicitly (it exits 126 with no
      useful text), the same trap the existing `go toolchain` check covers.
    - **`scion.binary:` is exempt**, deliberately and not as an error: lever has
      no source to build the SPA from, and an operator-built binary may already
      embed one (upstream's `make all` does). lever builds nothing and passes no
      `--web-assets-dir`, so those embedded assets keep serving — Scion treats
      any non-empty value as an override that REPLACES the embedded filesystem
      rather than falling back to it, so a flag pointing at an unstaged path
      would be worse than no flag at all. One predicate
      (`config.App.ScionWebAssets`) drives the build, the staging and the flag
      so the three cannot disagree.
  - **The browser gets a hub session from a local OIDC provider lever runs
    itself, with NO endpoint that can mint one.** The injected PAT opens the
    hub's API but cannot open its UI shell: Scion's web layer authenticates a
    browser by a `scion_sess` cookie alone and never reads `Authorization`
    (`pkg/hub/web.go` sessionAuthMiddleware), so with dev-auth off and no
    external IdP the SPA sat at 401. `lever remote serve` now also serves a
    minimal OIDC provider on its own host loopback port (`remote.login_port`,
    default 8447) and performs the login SERVER-SIDE: it GETs the hub's
    `/auth/login/oidc` with its own cookie jar without following the redirect,
    mints an authorization code **by an in-process function call**, GETs the
    hub's own callback with that code, and keeps the session cookie host-side.
    - **`/authorize` is a registered route that returns 404, permanently, and
      every hit is audited.** Scion's OIDC login validates NOTHING — no
      `id_token` is requested or parsed, no JWKS fetched, no PKCE, no nonce, no
      client secret, and the discovery document's issuer is never compared to
      the configured one — so whoever can obtain an authorization code can have
      the hub mint them a session as any identity. The whole security of this
      rests on codes being creatable only in-process, on the host, at the same
      trust level as `remote.pat`. That matters because the provider IS
      reachable from inside the jail: the hub only accepts a loopback issuer
      (it validates `issuer_url` at startup and refuses to start otherwise), so
      a logic-free forwarder in the guest carries guest `127.0.0.1:8446` to
      the provider's host port — and lever maps guest loopback into every agent netns at
      `169.254.1.2`. An agent therefore reaches discovery, `/token` and
      `/userinfo`, none of which yields anything without a code. A working
      `/authorize` would have turned that into "any jailed agent can become a
      hub user". The route exists, rather than simply being absent, so its
      absence cannot read as an oversight somebody later "finishes"; discovery
      advertises `https://lever.invalid/authorize` (Scion requires the field to
      be present but never dials it), and `lever doctor` checks both that
      discovery is served and that `/authorize` still 404s.
    - **Codes are bound and single-use**: 32 bytes from `crypto/rand`, bound to
      the login attempt's `state`, `redirect_uri` and `client_id`, consumed on
      presentation whatever the outcome, 60-second TTL.
    - **The session never widens the phone's reach.** It is attached to
      UI-shell requests only; everything under `/api/v1` keeps riding the
      narrow remote PAT, since Scion's `sessionToBearerMiddleware` passes a
      request through untouched when it carries an `Authorization` header. The
      cookie stays host-side and the hub's `Set-Cookie` is still stripped from
      every response.
    - **The identity asserted is the one the proxy already verified** — the
      Tailscale login matched against `allowed_users` — so the hub's user row
      names the operator who connected, and two operators get two sessions.
      `admin_emails` is never set, so users are created at Scion's `member`
      role. Sessions are obtained lazily, shared by concurrent requests (a page
      load opens several connections at once), and renewed transparently when
      the hub stops honoring one — a restarted hub costs one silent re-login,
      not a login page the operator cannot complete.
    - **The guest half**: a ~90-line stdlib forwarder, cross-compiled for the
      guest's architecture from source embedded in lever and installed with the
      same hash-skip as the scion binary. It carries no logic beyond
      forwarding, and refuses a non-loopback listen address. Enabling remote
      access therefore also needs a **Go toolchain on the host** — already true
      for `scion.version:`/`source:`, newly true for `binary:`.
    - **The hub restarts once, on change only.** Scion reads `oidc_login` at
      startup, so `lever apply` writes the block into the guest's
      `~/.scion/settings.yaml` and restarts the hub when that file actually
      changed; an unchanged config restarts nothing, since a restart drops
      every agent's hub connection for its duration. lever refuses to add a
      `server:` key beside an unmigrated legacy `server.yaml`, which would
      silently make Scion ignore that file entirely.
    - **The UI lands on the dashboard, not a setup wizard.** The same write
      names an operator in `server.auth.display_name`. Scion's SPA redirects
      every fresh load to `/onboarding` until `GET /api/v1/system/status`
      reports complete, and that requires `IdentitySet` — true only when
      `server.auth` names a display_name, email or username. A hub lever had
      fully provisioned therefore greeted the operator with a first-run wizard
      on every load. The value is inert: those fields reach Scion only as
      `hub.DevUserConfig`, which it reads under `if cfg.DevAuthToken != ""`,
      and lever runs `--dev-auth=false`. lever only ever ADDS it — an existing
      identity is an operator's own and is never overwritten or renamed — and
      turning remote access off removes it only while it still holds lever's
      exact value.
  - **The proxy reaches the hub THROUGH its own jail**, not over a host port.
    The hub binds `127.0.0.1:8080` INSIDE the jail; a host-side address that
    appears to reach it is an artifact of OrbStack's port forwarding, landing
    on whichever machine claimed the port — not necessarily this instance's.
    The proxy now runs `nc 127.0.0.1 8080` in its own jail and adapts that
    child process to a connection (real deadlines, HTTP keep-alive, and the
    hub's WebSocket attach streams all carried), which is the same
    everything-goes-through-the-jail rule `internal/hubapi` already followed.
    Consequence: **several remote-enabled instances can now run on one host**,
    each proxy reaching its own hub instead of contending for one forwarded
    port. Each still needs its own `remote.port` and its own `tailscale serve`
    mapping. A dial that fails reports why — jail down, `nc` missing from the
    guest, hub refusing the connection — in `remote.log` and in a new `error`
    field on the audit line, rather than as a bare `502`. A hub that accepts
    the connection but never sends headers is bounded at 45s, so a wedged
    machine yields that same diagnosable 502 instead of a request that hangs
    forever; the bound is on headers only, so streamed transcripts and
    attach streams are unaffected.
- **`netcat-openbsd` is now a declared jail prereq**, beside `curl`, in the
  guest provisioning package list. Both were already present in the base
  image, so this installs nothing new on an existing guest (the `dpkg -s`
  guard still passes and apt still never re-runs) — it names the dependency so
  a future base image cannot drop it and break a lever feature silently. `curl`
  carries every hub call from inside the jail; `netcat-openbsd` carries the
  remote proxy's hub dial.
  - `lever doctor` gains a "remote access" check when enabled: proxy pid
    alive and actually listening, the PAT present at `0600`, and an
    end-to-end `GET /healthz` **through** the proxy returning 200 — proving
    the whole chain (loopback listener, origin/identity gates, PAT
    injection, hub) actually works, not just that a process is running.
  - **Deviation: PAT expiry is not checked.** The hub's default token
    lifetime is 90 days; lever has no cheap way to read a token's remaining
    lifetime back from the hub in v1, so neither `doctor` nor `status` warns
    before it lapses. If remote access starts failing auth for no other
    reason, re-mint by deleting `.lever-state/remote.pat` and re-running
    `lever apply`.
  - **Upgrading an existing instance:** the first `apply` after flipping
    `remote.enabled: true` on an instance that was already bootstrapped
    reopens a brief, jail-loopback-only, dev-auth-on mint window to mint the
    remote PAT — the same shape as the documented controller-PAT re-mint
    repair. On a fresh bootstrap with `remote.enabled` already set, this
    happens in the same window as the controller-PAT mint; no extra window
    opens.

### Changed

- **Agent image bakes Claude Code 2.1.239** (was 2.1.226). Needs an image
  rebuild to take effect, then `lever apply` and — for a running manager —
  `lever stop && lever up`.

### Fixed

- **The proxy validates the `Host` header** (DNS-rebinding defence). The origin
  gate checked `Origin` and `Sec-Fetch-Site`, but both are only present when the
  client chooses to send them, and binding to loopback is no defence when
  loopback is what a rebind targets: a page on an attacker's own name, rebound
  to `127.0.0.1`, is same-origin to the browser, so it sends no `Origin`,
  `Sec-Fetch-Site: same-origin`, and any header it likes — including a forged
  `Tailscale-User-Login` — and reads a reply carrying the injected PAT's
  authority. The proxy now answers only to the tailnet name in `base_url`, or
  to loopback on its own port (for `lever doctor`'s health probe). Found by an
  independent review of this branch and reproduced against a live proxy.
- **Teardown stops the remote proxy** and removes its stamp. `destroy` stopped
  the broker but not the proxy, so a full teardown left two loopback listeners
  running and a later bring-up *reused* the pre-teardown process, whose cached
  jail prefix names a machine that no longer exists.
- **Turning remote access off converges even after a failed attempt.** The
  guest settings edit was gated on having found the login forwarder binary,
  which the same script removes first — so one failed edit left the
  `oidc_login` block in the guest permanently, with no verb that removed it.
- **Scion config values are read from stdout alone.** Scion's settings loader
  writes warnings to stderr, and lever folded both streams together; a warning
  prepended to `config get default_template` made lever read it as an
  operator's own template choice and silently skip the placeholder-prompt fix,
  while `apply` logged that it had applied it.
- **`lever apply` now restarts the remote proxy when its config changed.** The
  proxy reads the `remote:` block once and caches all of it in the handler it
  builds at startup — ServeHost from `base_url`, the allowed-user set by value,
  the bound ports — so a running proxy keeps enforcing the config it was born
  with. Start's reuse shortcut compared only "pid alive + port accepting", so
  editing `remote:` and re-applying reported success while changing nothing.
  Found live: enabling `allowed_users` left the old process serving, and
  identity-free requests kept returning 200. A running proxy is now reused only
  when a stamp beside `remote.pid` records the same lever version AND the same
  remote config; otherwise apply stops it and spawns a replacement. This is what
  `brokerController.Start` has always done via the broker's `/epoch` — the proxy
  has no such endpoint and must not grow one, since it fronts the hub.
- **Agents no longer launch with Scion's placeholder system prompt.** Scion's
  stock `default` template ships a `system-prompt.md` reading `# Placeholder`,
  and its claude harness declares `system_prompt_flag: "--system-prompt"` —
  which *replaces* Claude Code's built-in system prompt (the additive form is
  `--append-system-prompt`). Every agent provisioned from that template ran with
  the tool's entire behavioural contract replaced by two words. `lever apply`
  now installs an overlay template (`~/.scion/templates/lever/`) whose
  `system-prompt.md` is empty and points the project's `default_template` at
  it; Scion emits the flag only when the staged prompt is non-empty, so no flag
  is passed at all. Because the overlay is not named `default`, Scion still
  prepends the stock template as a base layer, so `agents.md`, `home/` and
  `skills/` keep tracking upstream — and the one directory Scion force-rewrites
  on every hub start is left alone.
  - **New agents only.** Scion stages an agent's system prompt once, when its
    home is provisioned, and never re-stages it. An agent that already exists
    keeps the prompt it was created with until its staged
    `.scion/harness/inputs/system-prompt.md` is emptied in place — which is safe
    to do live and costs no conversation.
  - lever claims `default_template` only while it is still Scion's own
    `default`; a template the operator chose is never overridden.

- **Agents now run Claude Code's classic renderer**, via
  `CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN=1` in the env overlay lever writes.
  Claude Code renders fullscreen by default, drawing on the terminal's
  alternate screen, which by definition has no scrollback. Every route to a
  lever agent is a PTY onto the container's tmux — `lever attach`, or Scion's
  web terminal over `lever remote` — and in both, fullscreen rendering destroys
  the scrollback the operator actually scrolls: tmux copy-mode cannot see
  alternate-screen content, and a browser terminal scrolls its own buffer,
  which holds the shell output sitting *behind* the alternate screen rather
  than the conversation. The operator cannot fix it from inside the session
  either — `/tui default` relaunches the process, and Claude Code refuses to
  relaunch a session carrying a `--system-prompt` replacement, which is exactly
  what Scion's harness passes. Takes effect on the next agent start.

## [0.16.0] - 2026-08-13

A correctness release. Every credential lever plants in the Scion Hub was
either undeliverable or corrupt on a current `scion` pin, and the two defects
cancelled each other, so nothing looked wrong until one was fixed alone.

### Upgrading

**Check your `scion` pin first.** The credential step needs `ce96122c`
(2026-08-10) or later. For `scion.version` the usable floor is `dbf52f22`
(2026-08-12): every commit from `4c045fc8` to `dbf52f22` carried both
`AGENTS.md` and `agents.md`, which the Go module proxy cannot fetch at all.
`scion.source` and `scion.binary` take the `ce96122c` floor directly. On an
older scion the credential step fails with `value must be base64-encoded`, and
lever names the pin rather than the symptom.

**Then check that the manager reads `running`** (`lever doctor`) before you run
`lever apply`. The credential step itself only rewrites two Hub rows and touches
no agent — but `apply` runs the whole plan, and `start-manager` on a record that
is not running takes the resume path, which recovers by deleting and recreating
the agent if the resume fails. That loses the conversation (lever#3). This
upgrade does not make that more likely; it is simply the wrong moment to
discover it.

**Nothing reaches a running agent until it restarts.** A container keeps the
environment it was given at create time, so an agent that is up now is
unaffected — for better and for worse. Picking up the corrected rows needs
`lever stop` + `lever up`, which is the resume path above.

**On a pre-`221d2eaf` scion this release changes nothing you can observe.**
`as_needed` was not yet filtered there, so the values were already being
delivered.

A failed credential step is not a clean rollback point in api-key mode: it
writes `LEVER_LLM_AUTH` before the placeholder, so an old pin leaves the first
value updated and the second not. Subscription instances write one value and are
unaffected. In both cases downgrading to 0.15.1 and re-applying restores the
previous state, because the injection mode is recomputed on every write.

### Fixed
- **Hub values lever plants for an agent were never delivered to it.** Both
  `SecretSet` and `EnvSet` wrote to the Hub without an injection mode, and scion
  normalises an unset mode to `as_needed` — which
  [scion#944](https://github.com/GoogleCloudPlatform/scion/pull/944)
  (`221d2eaf`, 2026-08-01) started filtering out of the projected container
  environment. The values sat in the Hub and never reached the agent. Both calls
  now pass `--always`.

  What this breaks, on any pin from `221d2eaf` on — note the first case covers
  every shipped example and any instance with a `credential_file`:

  - **`llm_auth: subscription` cannot bring an agent up either.** scion's claude
    harness declares `CLAUDE_CODE_OAUTH_TOKEN` as the required credential for
    auth type `oauth-token`, exactly as it declares `ANTHROPIC_API_KEY` for
    `api-key`, so an undelivered token fails the same pre-start gate.
  - **`llm_auth: api-key` cannot bring an agent up.** The placeholder
    `ANTHROPIC_API_KEY` that satisfies scion's start-time auth gate never
    arrives, so the harness provisioner finds no credential and the container
    aborts during pre-start (`Pre-start provisioning is required; aborting
    startup`). `lever up` reports it as `step start-manager: … failed to start
    agent via Hub`; a retry then reports `409 agent name is already in use by a
    stopped container`, because the first attempt leaves the crashed container
    behind. Reported as lever#28.
  - **`LEVER_LLM_AUTH=api-key` never reaches the agent's pre-start hook**, so
    the hook does not enter api-key mode. This half was silent: unlike the
    placeholder, `LEVER_LLM_AUTH` is not a key any harness declares as required,
    so scion's env-gather second pass never asks for it either.

  `SecretSet` now routes through `hub env set --secret --always` rather than
  `hub secret set`. Both write the same Hub secret row — scion's `--secret` flag
  redirects to the Secret API with `type=environment` — but `hub secret set`
  exposes no injection-mode flag at all, so it cannot express the requirement.
  The flags date from `5f56069e` (2026-02-11), well below lever's minimum
  supported pin.

- **Credentials were stored base64-encoded on a current scion, so the agent
  would have received a corrupt one.** lever base64-encoded every secret value
  because scion's secret API decoded it. `ce96122c`
  ([scion#1111](https://github.com/GoogleCloudPlatform/scion/pull/1111),
  2026-08-10) flipped that: the CLI now stamps `encoding=raw` on any value that
  did not come from `@file`, so the hub stores the argument verbatim. lever now
  sends plaintext.

  This is why the `--always` fix above could not ship on its own. The two
  defects were cancelling: the value in the Hub was the base64 *text* of the
  credential, and `as_needed` meant it was never delivered. Injecting it without
  fixing the encoding would have started delivering a credential that fails
  every model call — visible only as a 401 from inside the container.

  **`scion` must now be `ce96122c` or later.** An older pin rejects a plaintext
  value with `value must be base64-encoded`; lever catches that and names the
  pin floor rather than the symptom. The shipped examples move from `3142df68`
  to `e82a2a08`: `3142df68` sits in the worst window — after `as_needed`
  enforcement, before the encoding flip.

- **Secret redaction followed the argv change.** `redactArgs` matched the exact
  five-token `hub secret set KEY VALUE` shape, so the new argv would have put
  the secret value — now plaintext — into any error message scion returned. It
  masks both secret-bearing shapes, and a credential write additionally scrubs
  the literal value from the whole error, which position-based masking cannot do
  for a value that parses as a flag.

## [0.15.1] - 2026-08-11

### Fixed
- **`lever attach` could dial a hub that no longer exists.** Minting the
  controller PAT starts a THROWAWAY dev-auth hub on its own port and `hub
  link`s the project against it, which persists that port into the jail's
  project config. The register-project step's re-init would overwrite it, but
  that path is deliberately skipped when the registration is already sound — so
  re-minting a PAT on an established instance (the documented recovery for a
  pre-0.14.0 PAT) left the project pointing at a dead port.

  It stayed invisible because every lever call passes the hub endpoint
  explicitly; `attach` is the one verb that **execs** scion instead, so it alone
  fell back to that file. Bring-up, `doctor` and `up --no-attach` all passed
  while `lever up` failed at the moment it handed over the terminal.

  Both halves are fixed: `attach` now pins `SCION_HUB_ENDPOINT` alongside the
  token, so it no longer depends on jail state lever does not own; and
  register-project repairs a stale endpoint on the skip path, so the config
  itself stops being wrong. A repair that cannot run fails the bring-up rather
  than leaving the project pointing at a dead hub.

  **If you hit this on 0.15.0**, upgrading fixes it on the next `lever apply`.

## [0.15.0] - 2026-08-11

### Upgrading

Replace the host binary, then run `lever init` to re-scaffold the operator
skills — `lever doctor` reports them stale until you do.

**If you are not moving your `scion` pin, that is the whole upgrade.** The
pre-role guard is silent on a Scion older than scion#1089, because there are no
role-derived scopes to widen there. `lever doctor`'s new **agent authorization
roles** line tells you where you stand on any pin, so check it before planning a
bump.

**Three changes can fail a bring-up that used to succeed:**

1. **`manager.credential_file` must now be `0600`-tight.** A `0640`/`0660` token
   was previously accepted; it now fails at apply. `chmod 600` it.

2. **Config validation is stricter.** Two workers whose `dir`s overlap (the same
   subtree, or one an ancestor of the other), and a worker named `manager`, are
   now rejected at load. Rename or re-scope them.

3. **A controller PAT minted before 0.14.0 lacks `project:update`**, so the
   scratchpad strip fails with `HTTP 403: Insufficient permissions`. Delete
   `.lever-state/controller.pat` and run **`lever apply`** — *not* `lever up`,
   whose phase probe deliberately refuses to guess on an authentication failure
   and exits before reaching the re-mint step. Apply re-mints the PAT with the
   current scope set.

**Crossing scion#1089 needs a decision first.** Every agent record created by an
older Scion stores no role, and this release refuses to resume one rather than
let scion#1102 resolve it to `full`. lever cannot repair the record: the role is
written on the create path only, is immutable after, `scion resume` takes no
`--role` flag, and the hub exposes no route to set one. So either delete each
agent and let lever recreate it with `--role baseline` — **losing its
conversation** — or stamp the role onto the stored records yourself, with the
hub stopped:

```sh
scion server stop                       # in the jail; apply restarts it
cp ~/.scion/hub.db ~/.scion/hub.db.bak  # keep a way back
python3 - <<'EOF'
import json, os, sqlite3
db = sqlite3.connect(os.path.expanduser("~/.scion/hub.db"))
for agent_id, slug, applied in list(db.execute("select id, slug, applied_config from agents")):
    config = json.loads(applied) if applied else {}
    if config.get("agentRole"):
        continue
    config["agentRole"] = "baseline"
    db.execute("update agents set applied_config = ? where id = ?", (json.dumps(config), agent_id))
    print(f"{slug}: stored no role -> baseline")
db.commit()
EOF
```

`baseline` is what lever stamps on a fresh create, so this only ever narrows
what a record resolves to — it cannot widen one, and a record that already
stores a role is left alone. Re-run `lever apply` afterwards and confirm with
`lever doctor` that every record now carries a role.

### Security
- **A pin bump can no longer promote an existing agent to full hub authority.**
  0.14.0 made lever stamp `--role baseline` on every agent it *starts*. That
  covers creation and nothing else: Scion writes the role into the agent record
  on the create path only, it is immutable afterwards, and `scion resume` takes
  no `--role` flag. An agent record created by a Scion older than scion#1089
  therefore stores **no role at all** — and scion#1102 resolves an unset stored
  role to `full` (agent create, agent lifecycle, project-secret-read), at
  dispatch and, since scion#1101, on every token refresh.

  Bumping a pin across that boundary silently promoted every pre-existing agent,
  the manager included. `lever apply` now reads the hub's record before keeping
  an agent and **fails the bring-up** when the record stores no role while the
  installed Scion understands roles. An already-`running` agent is not exempt:
  it refreshes its own token on the same rule.

  lever cannot repair the record — the hub exposes no route to set a stored role
  — so the refusal is the whole remedy. The ways out are to delete the agent and
  let lever recreate it with `--role baseline`, **losing its conversation**, or
  to stay on a pin older than scion#1089. The guard deliberately does not fall
  into apply's delete-and-recreate recovery: that recovery is what destroys the
  session, so taking it automatically would spend the very thing the operator is
  being protected into keeping. It fails closed on anything it cannot answer,
  including an unreadable record or an unanswerable capability probe.

- **`/msg/list` no longer hands every agent the fleet's notification feed.**
  `resolveListProject` returned the instance project for every caller and the
  underlying `scion notifications` call is scoped by the hub to the authenticated
  **user** — always the host controller PAT — so the project never scoped
  anything. Any worker read the manager's and every sibling's events, and the
  manager's documented `--worker <name>` selector was inert. lever now resolves
  whose inbox the caller may read to an agent *slug*, resolves that to the hub's
  agent id, and returns only the events the hub attributes to it. An event with
  no `agentId` is dropped, and an id lever cannot resolve fails the request:
  returning the raw feed is the leak this closes.

- **Bootstrap staging followed agent-planted symlinks.** `wire.Stage` wrote
  `bootstrap.json` with `MkdirAll`/`WriteFile`/`Chmod` — all of which resolve
  symlinks — into a directory inside the agent's own read-write mount, as the
  host operator. An agent that replaced its `.lever` with a symlink chose where
  the host wrote, and chmod'd 0600: the instance root's `lever.yaml`, the
  broker's `revocation.json` (which decodes as a zero `RevocationState`, undoing
  `lever revoke`), the controller PAT. A lapsed leaf alone reaches it through the
  auto-re-enrol healer, with no operator action at all. Staging now takes the
  tree as a confinement anchor, runs through `os.Root`, and refuses a symlink at
  the staging directory or at `bootstrap.json` even when it stays inside the
  tree.

- **A message body could not smuggle flags into `scion message`.** The body was
  passed as a bare positional and cobra parses flags interspersed with
  positionals, so a body of exactly `-b` bound to `--broadcast` and delivered to
  every agent in the project — past the worker-to-worker deny, which had checked
  only the recipient. `-a` widened it to every project on the hub. Flags now
  precede a `--` terminator.

- **The `--role` capability probe no longer memoises its answer.** It cached the
  verdict for the client's lifetime, justified by `ConfigHash` bouncing the
  broker on a scion change. That does not hold for `scion.source` and
  `scion.binary`: both are *paths*, so replacing the artifact behind one leaves
  the hash byte-identical and a long-lived broker keeps its verdict. A stale "no
  `--role`" disarmed the stamp and the new pre-role guard together, silently.

- **Overlapping worker `dir`s are rejected at config load.** Validation checked
  each worker's dir in isolation, so two workers could declare the same subtree,
  or one could declare an ancestor of another, and both passed. That voids
  sibling isolation for the pair: the outer worker reads and writes the inner
  one's whole workspace, including the fresh, unspent enrolment ticket the
  broker stages there on every resume — redeem it first and it enrols as the
  inner worker's CN, taking its capability grants. Comparison is component-wise
  on cleaned paths, so `workers/x` and `workers/xy` stay legal.

- **A worker may no longer be named `manager`.** The operator-directive channel
  resolves that literal name to the manager whatever `broker.manager_identity`
  is set to, so a worker holding it was silently shadowed and a directive aimed
  at the worker was delivered to the most privileged agent. The existing
  collision checks did not cover it, because a custom `manager_identity` moves
  the manager's CN off that word.

- **`manager.credential_file` must now be `0600`-tight.** It rejected only
  world-readable modes, so a `0640` OAuth token — the longest-lived,
  highest-value secret lever handles in subscription mode — was accepted, read,
  and projected into every agent container, while `lever doctor` was already
  failing the same file. It now rejects any group or other bit, matching
  `api_key_file`, the controller PAT and the staged bootstrap.

### Added
- **`lever doctor` reports agent records that store no role.** It reports them
  on *any* pin, so the bump above can be planned rather than discovered: on a
  Scion that predates roles the line passes with an explicit warning that a
  later pin will refuse these records, and on a roles-aware Scion it fails,
  naming each record. An unreachable hub stays "not checked"; a hub that
  answered unusably (403, unknown project) is a finding, matching the
  shared-directories check.

### Fixed
- **Docs: `scion.agent_role` was missing from the configuration reference.** The
  one key that overrides the role lever stamps was documented only in the
  security model.

- **Docs: two security claims the code did not make good on.** The
  worker-isolation guide said the controller PAT was "re-minted, not blindly
  reused" and that lever re-runs the mint window when the hub rejects it — no
  such path exists. `lever apply` short-circuits on any PAT already on disk,
  never validates it, and only `lever destroy` clears it; a rejected PAT is a
  hard bring-up failure the operator resolves. The credentials guide claimed the
  admin listener's loopback bind was "enforced twice" and cited
  `resolveAdminAddr`, a function deleted in this range; the live enforcement is
  a single fail-closed check in `Broker.ServeListeners`, which now reads as
  such so nobody adding a second bind path assumes a helper still guards it.

### Changed
- **Docs: upstream closed the hub-wide scratchpad gap.** scion#1103 answered
  lever's scion#1098 with a `project_defaults.default_scratchpad` key that works
  in file/SQLite mode, so the worker-isolation guide no longer claims the
  section has no `settings.yaml` key. The key acts at project creation time
  only, so lever's per-project removal stays. Two traps found while verifying it
  are recorded there: Scion reads the top-level `project_defaults` section only
  when the same `settings.yaml` also carries a `server:` section, and the commit
  carrying the key is not fetchable through the Go module proxy.

## [0.14.0] - 2026-08-10

### Security
- **Agents are pinned to the `baseline` role automatically (scion#1089/#1090).**
  Upstream replaced per-template scope lists with named role bundles, and then
  **flipped the default for an unspecified role from `baseline` to `full`**
  (scion `2181aff6`, #1090). On any pin at or after that commit, an agent
  started without an explicit role receives agent create, agent lifecycle and
  project-secret-read — breaking lever's core invariant that no agent holds hub
  authority.

  lever now decides by asking the scion **binary** whether it accepts
  `start --role`, not by reasoning about the pin — a commit hash says nothing
  about which side of #1090 it sits on. When roles exist, lever stamps
  `baseline`; when they do not (pre-#1089), it omits the flag, which widens
  nothing because the roles system is absent there. A probe that cannot answer
  fails the start rather than guessing, since guessing wrong grants full
  authority. The probe runs once per client, not once per dispatch.

  Baseline means heartbeat and self-token-refresh, with no agent create,
  lifecycle or secret scope — worker dispatch runs host-side under the
  controller PAT, never an agent's own token. Note it is wider than lever's
  previously documented three scopes: it also grants `project:read` and
  `agent:port:forward`.

### Added
- **`scion.binary` accepts an already-built scion binary (#27).** `scion.source`
  and `scion.version` both *compile* scion on the machine hosting the jail, on
  every bring-up, so that host needs a Go toolchain, a ~1.3 GB module cache and
  egress for module fetches. `scion.binary: ./dist/scion-linux-amd64` installs a
  binary built elsewhere and needs none of them. It is mutually exclusive with
  the other two, and is checked against the guest's architecture — via the ELF
  header, before anything is written into the jail — so a workstation arch
  mix-up fails with "binary is arm64, but the guest is amd64" rather than as
  `exec format error` at manager start. `scion.binary` and `scion.source` are
  rejected when they resolve **inside the mounted tree**: whatever they name is
  installed as root as the engine every agent runs under, and the tree is the
  one place agents can write.
- **`scion.agent_role` overrides the role lever picks.** Rarely needed — the
  default above is the safe one. Naming a role on a scion with no `--role` flag
  is a hard error rather than a silent downgrade, and an unknown value is
  rejected at config load rather than as an opaque bring-up failure.

### Changed
- **Scion `91c26b34` (163 commits) verified on pure upstream, but NOT shipped**
  — the pin is unfetchable, see above. Every patch lever previously carried on
  its scion fork is upstream by content at that commit, so the fork stops being
  necessary as soon as the module can be fetched again. When it can, the
  cutover needs a full `lever stop` + `lever up`, never a hub-binary swap: the
  hub applies one-way DB migrations on first boot, and agent tokens minted at
  the old pin 403 on newly scope-gated read endpoints until they refresh.
  Snapshot the hub DB first. The examples stay pinned at `68507153`.
- **scion is no longer re-streamed into the jail when it has not changed.** The
  binary is 158 MB and was piped in on every `lever up`, in all modes. lever now
  hashes the installed binary in the guest and skips the copy only when it
  matches — the file itself, not a record of what was installed once, so a
  binary that was deleted, truncated or replaced is reinstalled and `lever up`
  stays self-healing. Every failure mode (no such file, no `sha256sum`,
  unreadable) falls through to installing.
- **The broker restarts when the `scion` config block changes.** It holds a
  long-lived client that caches what the installed scion supports, and the
  reuse check previously ignored `scion:` entirely — so that cache could outlive
  the binary it described across a pin bump.

### Fixed
- **New projects no longer carry scion's cross-agent `scratchpad` shared dir
  (scion#925).** Upstream stamps a writable `scratchpad` on every new project
  and mounts it read-write into EVERY agent of that project — a channel between
  the manager and every worker, which defeats lever's subtree isolation. On
  lever's file/SQLite hub the server-side default cannot be turned off, so
  `lever apply` now strips the directory from the hub's project record after
  registration, on both the fresh and the already-registered path, then
  re-reads the record to confirm it is gone — the hub answers `404` for "no
  such shared dir", "no such project" and "no such route" alike, so the delete
  status alone cannot prove the removal happened. A failure fails apply rather
  than starting a fleet that silently shares a directory. The request runs
  inside the jail, like every other scion call: the hub binds the jail's
  loopback, and the Lima backend suppresses guest→host port forwarding by
  design. `lever doctor` gained a matching check. The controller PAT now also
  carries `project:update`, which the shared-dirs endpoint requires. The strip
  refuses to guess when a hub lists more than one project of the same name, and
  requires the `sharedDirs` field in the response — an absent field would
  otherwise decode as an empty list and pass the verify vacuously, which is the
  exact failure the verify exists to catch.
- **`go test ./...` no longer fork-bombs the machine.** Two broker tests
  re-exec'd `os.Args[0]` — the *test binary* under `go test` — as a detached
  (`Setsid`) `broker serve`, which outlived the run, accumulated across runs and
  re-spawned. A full suite left 724 stray processes behind.

## [0.13.0] - 2026-08-04

### Fixed
- **Directive tools no longer silently vanish from Claude Code sessions
  (#24).** `directive_consume` / `directive_check` advertised an input schema
  with a top-level `anyOf` combinator (added in the 0.9.1 both-spellings fix).
  The Anthropic API rejects a tool input schema carrying a top-level
  combinator, and Claude Code then drops the tool from the session with no
  error — so validly-signed, delivered operator directives could not be
  consumed, and the model's `request`/CLI fallback surfaced a misleading
  `policy: may not obtain/delegate` denial. The schema is now a plain object
  declaring both `id` and `directive_id`; the exactly-one-spelling rule was
  already enforced caller-side by `directiveID()` (JSON-RPC -32602 before any
  broker call), so nothing is lost. NOTE: the bug lives in the baked
  `lever-agent` binary — the fix reaches a running instance only via an agent
  **image rebuild + restart**, not a host lever upgrade.
- **Agent renewal no longer re-points Claude at the mTLS broker for LLM
  traffic.** The 12-hourly leaf renewal (`RefreshLLMToken`) wrote
  `ANTHROPIC_BASE_URL` from the broker URL while boot writes the loopback
  gateway URL — a drift introduced when the `aa63f9f` gateway leaf-hot-reload
  fix moved only boot. In api-key mode this re-introduced the 24h cached-leaf
  LLM outage that fix closed, at the first renewal after boot. Renew now pins
  the same loopback gateway URL as boot.

### Changed
- **Internal refactoring pass (no behavior change).** Executed the 2026-08-01
  whole-codebase refactoring plan: deduplicated the broker security-path
  handler preambles, unified the bootstrap wire envelope and agent HTTP
  helpers into single sources, split the oversized orchestration functions
  (`handleWorkerStart`, `start-manager`, `buildApplyDeps`, `brokerctl.Serve`),
  extracted a shared backend base for orbstack/lima, introduced typed
  constants for the agent-phase / step-kind / directive-kind / config-enum
  string vocabularies, and deleted vestigial exports. Test count rose
  (838 → 905); the full suite and `go vet` stay green, race-clean on the
  concurrency-sensitive packages. One deliberate, documented micro-change rode
  along: the `handleWorkerList` certless-caller audit line now carries the
  underlying error like its siblings.

## [0.12.0] - 2026-07-31

### Added
- **Broker-side auto-re-enrol after natural leaf lapse (#22).** An agent whose
  24h mTLS client leaf aged out while renewal couldn't run (host asleep,
  instance idle) previously stayed dead until a manual `lever up`. The
  broker's mTLS handshake verification now classifies that exact failure
  cryptographically — the presented cert is our CA's signature over a
  configured CN, wrong **only** in time — and a policy-gated healer re-stages
  a fresh one-use ticket and bounces the agent (suspend+resume; `resume
  --force` from the error phase), so boot re-enrols and the conversation is
  preserved. Gated by `broker.auto_reenrol: all | manager | off` (default
  `all`); revoked identities are NEVER healed (`lever revoke` stays a real
  kill-switch); attempts are audited (`op=reenrol`) and bounded (10 min
  per-CN cooldown, 3 per burst, burst resets on success or an hour of quiet).
  A leaf that is not-yet-valid (backward clock step) is rejected but never
  classified as a lapse — no automated bounce on clock skew.
- **Opt-in declared operation params reject typo'd mint constraints (#21).**
  An op may declare `params:` (its argument names) alongside `caveat_param`;
  when declared, `/request` rejects capability constraints on any other key
  AT MINT TIME with an accurate error — previously a mistyped key minted a
  strictly over-narrowed token that failed closed only at call time
  (`constraint not satisfied`), far from the mistake. Undeclared ops keep
  the permissive behavior; params come from config only (a self-registering
  tool cannot alter them).
- **doctor/init surface stale adopted-skill baselines (#16).** An adopted
  skill's `lever-version:` frontmatter stamp is treated as the owner's
  attestation of the framework baseline it was reviewed against: doctor now
  FAILS (never auto-overwrites) when it lags the current version (or is
  absent), naming both versions; `lever init` marks the line with `!`.
  Previously an adoption pinned an instance to its adoption-era baseline —
  through security-relevant skill changes — with doctor green throughout.

### Fixed
- **apply no longer discards an error-phase manager without trying to save
  it (#3).** `start-manager` now re-stages a ticket and attempts `scion
  resume --force` (scion#895) on a `phase=error` record BEFORE the loud
  delete+fresh fallback — the 2026-07-31 conversation loss (VM reboot →
  corrupted container state → resume failure → deletion) would have been a
  silent recovery. The loud fallback and its wording are unchanged when the
  forced resume also fails — but a failed resume now RE-OBSERVES the record
  first (with the broker-unavailable retry), so apply cannot delete a session
  the broker's healer concurrently recovered.
- **apply restarts the broker when its binary or tool config is stale
  (#19).** The M2 broker-reuse shortcut kept ANY serving broker, so a
  re-apply with a changed tool set — or a lever upgrade — left the old
  broker (old tools, old routes, no healer) silently running while apply
  reported success. `/epoch` now reports the broker's binary version + a
  digest of the broker-relevant config; apply restarts on mismatch (old
  brokers report neither — always restarted).
- **`up --fresh` discards a record in ANY phase.** Now that apply preserves
  an error-phase record whose forced resume comes up dead (see #3 above),
  `--fresh` is the escape hatch for a genuinely-bricked record — but it only
  triggered for running/suspended, so `up --fresh` resumed the very record
  the user asked to discard (caught in 0.12.0 live validation).
- **Worker resume re-stages a fresh enrolment ticket** (mirroring the
  manager's 0.10-era fix) and uses `resume --force` for error-phase records:
  a worker resumed after its ticket/leaf lifetime no longer wedges into
  `phase=error` on a spent ticket (live-hit 2026-07-31), and an
  already-wedged record heals on the next dispatch instead of requiring
  `lever worker purge`.

Requires `scion.version` >= `68507153` (already the 0.11.0 pin) for
`resume --force`.

## [0.11.0] - 2026-07-31

### Changed
- **Scion pin bumped `b4c9911d` → `68507153`** (82 upstream commits,
  2026-07-22 → 2026-07-31; examples and e2e-script defaults updated). A full
  review of the range found every lever-critical surface intact: relative
  `--workspace` subtree isolation (#815), `pre-start.d` script hooks and their
  ordering, `--dev-auth=false` + UAT token flow, `--map-host-loopback`
  per-agent netns, default agent-token scopes, and the `list --format json`
  fields lever parses. Instance-visible upstream deltas to know about:
  - **scion#894**: the hub now applies a default `--cpus 2` limit to agent
    containers with no explicit resource spec (`runtime.enforce_resource_defaults`,
    default on). Set it to `false` in the jail hub settings, or give agents an
    explicit resource spec, to keep previous unlimited behavior.
  - **scion#908**: agents with no model configured now get `ANTHROPIC_MODEL`
    resolved to `opus` — set `SCION_MODEL`/a model in the harness config if you
    want a different default.
  - **scion#847**: scion's *claude-harness base image* now ships a tool deny
    list (including `SendMessage`) in its baked `settings.json`. This arrives
    only when you rebuild the `scion-claude` base image, not with this pin
    bump — when you do, verify the deny list doesn't remove tools your agents'
    workflows need.
  - **scion#895**: upstream adds `scion resume --force` to recover agents
    stuck in the error phase — not yet used by lever's recovery paths
    (candidate follow-up).

## [0.10.1] - 2026-07-22

### Fixed
- The 0.10.0 release shipped with the `lever version` constant still reading
  `0.9.2` (binaries self-report `0.9.2 (v0.10.0)` — the commit suffix is
  correct, the semver is not). The release workflow now refuses to publish a
  tag whose version does not match `internal/cli/root.go`'s `Version` constant.

## [0.10.0] - 2026-07-22

### Changed
- **The Scion fork dependency for worker subtree isolation is gone.** Scion
  merged relative `--workspace` paths resolved against the project root with
  the same containment guard
  ([scion#815](https://github.com/GoogleCloudPlatform/scion/pull/815), merge
  commit `b4c9911d`), superseding the fork-only `--workspace-subdir` flag
  (fork branch `feat/per-agent-workspace-subpath`, upstream PR #699 — closed).
  Worker dispatch now emits `scion start --workspace workers/<name>` (relative
  form). Requires `scion.version` >= `b4c9911d`; the shipped example pins are
  bumped accordingly. On an older Scion, worker dispatch regresses to the old
  whole-tree-mount enrolment failure (fails closed: the worker 403s at
  enrolment) — bump the pin, or keep building from the fork until you do.
- The e2e test scripts' default `SCION_VERSION` bumped `666333f9` → `b4c9911d`
  ([#11](https://github.com/stevegeek/lever/issues/11)).

## [0.9.2] - 2026-07-22

### Fixed
- `delegate` silently minted a **self-bound** token when no recipient was named,
  and reported success. Both mint surfaces were affected: the capability MCP
  tool (`delegate` with `to` absent, blank, or given under the sibling spelling
  `bound_to`) and the in-jail CLI (`lever-agent delegate` with no `-to`). Each
  passed an empty bind target to the broker, which defaults an empty target to
  the caller (self-obtain), while on the MCP path an unrecognised key survived
  as a bogus narrowing constraint — so an agent could believe it had handed a
  capability to another agent when it had only minted one for itself, with
  nothing saying otherwise. Both surfaces now validate `tool`, `op` and the
  recipient from the caller's own arguments before any broker call (JSON-RPC
  `-32602` on the MCP path), and both reject naming *yourself* as the
  recipient — which hands nothing off and, because `MayObtainRule` treats
  requester == recipient as a self-obtain, succeeded even for an agent holding
  no delegate grant. `request`'s `bound_to` stays optional and still defaults to
  self. Not a privilege issue — `MayObtain` remains the authoritative gate — but
  the same class of silent argument bug as 0.9.1's directive fix. (#20)

  Compatibility note: the MCP tools now reserve **both** bind-target spellings,
  so a constraint key literally named `to` or `bound_to` is rejected with
  `-32602` instead of reaching the token. No shipped tool config uses either
  name. It matters because constraint keys are tool argument names, and `to` is
  a plausible one (mail, message, transfer) — but the two readings of `to` on
  `request` are indistinguishable from the caller's arguments alone, and a loud
  refusal is recoverable where a confidently wrong mint is not. A tool that
  needs such a constraint can rename it in `lever.yaml` via
  `caveat_param: {recipient: to}`. The CLI is unaffected: its flags and its
  positional `key=value` constraints occupy separate namespaces.

  Known limitation: on the MCP path only the sibling spelling is recognised as a
  mis-named recipient. Any other near-miss (`agent`, `To`, `recipient`) is still
  accepted as a narrowing constraint — the general case is indistinguishable
  from a legitimate constraint key. Such a token fails closed at call time
  rather than granting anything extra.

## [0.9.1] - 2026-07-22

### Fixed
- An agent could fail to consume a **valid** operator directive and conclude
  none existed. The `directive_consume`/`directive_check` MCP tools declared
  their argument as `id`, but every other spelling an agent sees is
  `directive_id` (the signed statement's field, `lever directive send`'s
  output, the docs), so a model that sent `directive_id` had its argument
  dropped, posted an empty id, and got the broker's deliberately opaque 404 —
  byte-identical to "unknown id / wrong target / already consumed / expired".
  Both spellings are now accepted and both are declared in the advertised
  schema. A missing, blank, over-long, non-string, or self-contradicting id
  now fails locally with JSON-RPC `-32602` before any broker call, so a
  caller-side mistake can never again masquerade as a directive verdict. The
  opaque-404 contract is untouched for everything genuinely about directive
  state — the new error is decided without any lookup, so it is not an oracle.
  The pointer notification now spells out the call form (`directive_consume`
  with `id="<the id>"`) instead of naming only the tool. **Requires an
  agent-image rebuild** (`make lever-image`, `LEVER_IMAGE_FORCE=1`) plus a
  container recreate (`lever stop && lever up`): `lever-agent` is baked into
  the image, so upgrading the host CLI alone does not fix a running instance.

## [0.9.0] - 2026-07-22

### Added
- Configurable Lima guest disk size (`disk:`, default 24GiB) — the guest disk
  was previously a hardcoded 100GiB sparse file, which could wedge a
  constrained host even though the sparse file itself grows lazily (#14).
- `lever doctor` reports the agent image's baked Claude Code version, read
  from a `claude_code_version` image label baked in at build time — no
  container run needed. A pre-label image reports informationally rather
  than failing the check (#6).
- Per-tool supervisor logs: each supervised tool (e.g. `lever-tool-db`) now
  writes its own `.lever-state/tool-logs/<tool>.log` instead of sharing one
  file, plus new `logrotate` guidance in the operations guide since none of
  `.lever-state/`'s logs rotate on their own (#10).
- `lever worker purge NAME`: host-side deletion of a worker's scion record
  and staged bootstrap ticket so it can be redispatched fresh with a new
  task. Never touches the worker's `HostWorkspace` (its work product);
  requires `--force` (#7).
- Prebuilt release binaries via GoReleaser, wired into a GitHub Actions
  release workflow; curated release notes are preserved rather than
  overwritten (#1).

### Fixed
- A supervised tool command that doesn't resolve on the supervisor's PATH is
  now rejected loudly at config-load instead of failing opaquely at spawn
  (or silently on a later re-apply); the same check also rejects an
  absolute command path that is a directory or non-executable. `lever
  doctor` now probes every configured tool backend — both external
  (dialed) and supervised (command-resolved), previously untested for the
  supervised case (#9).
- Broker denials on `/msg/send`, `/msg/list`, and `/request` now return the
  specific policy-deny reason in the HTTP body instead of a bare
  `forbidden`, and the CLI's broker client surfaces it in the returned
  error — so a denied agent can see *why* instead of guessing. Scion-runtime
  errors (as opposed to policy denies) are deliberately left opaque (#4a).
- Worker start/resume now polls the worker's own scion record for a
  `running` phase and a live container before reporting success, instead of
  trusting scion's start/resume call, which could report success for a
  harness that then dies moments later (#7).
- `lever stop`'s scion-suspend failure is no longer silently swallowed — it's
  now printed as a warning, so a recurrence of the Lima conversation-loss gap
  (#3) is diagnosable instead of invisible.

### Changed
- Dispatching an **existing** worker with a **new** task now fails with
  HTTP 409 instead of silently resuming the worker's original,
  creation-time task (scion pins a worker's task at creation and its
  `Resume` takes no task argument, so a new task was previously discarded
  without warning). To resume an existing worker, use `lever-manager agent
  resume NAME` (the `/worker/resume` path) — `agent start` cannot resume, as
  its `--task` defaults to a non-empty prompt so it always carries a task. To
  run a *new* task, run `lever worker purge NAME` first to start it fresh (#7).
  The `lever-operator` skill now teaches this vocabulary (resume an existing
  worker, `msg send` to give a running worker new work, `worker purge` is
  operator-only), so re-scaffold instances with `lever init` after upgrading.

### Docs
- Honest security-model note on the in-jail scion Hub API residual: the
  2026-07-06 create/lifecycle vector is closed *structurally* (the real hub
  always starts `--dev-auth=false`, hardcoded, no config knob enables it —
  so there's no runtime toggle for a `lever doctor` check to guard), but
  agent `DELETE` is not yet scope-checked by scion and remains callable by
  an agent's own token — tracked as a scion-side fix, not something lever's
  controller-PAT model can close from outside. Also corrects an egress
  overclaim: `egress: closed` still admits loopback for the in-machine hub,
  so this residual is identical under `open` or `closed` (#8).

## [0.8.1] - 2026-07-21

### Fixed
- Operator directives now reach agents on instances **upgraded** to 0.8.x, not
  only freshly-created ones. The directive generation that `target_agent` binds
  to was established only in the `/enrol` handler, but an agent that restarts with
  a persisted cert (or whose cert predates 0.8.0) refreshes via `/renew` and never
  re-hits `/enrol` — so its generation stayed `0` and `lever directive send`
  failed at resolve with `agent not yet enrolled`. `/renew` now establishes the
  generation at 1 when unset, without bumping an existing one (bumping stays
  reserved for genuine re-enrolment, so a 12 h cert refresh never invalidates an
  agent's own active directives).

## [0.8.0] - 2026-07-21

### Added
- **Operator directives** — an authenticated human-operator→agent channel. Until
  now every human→agent instruction (`lever msg`, relayed email/file text) arrived
  as an unauthenticated `sender:"user:…"` string, so a well-hardened agent
  correctly refused out-of-band instructions it could not attribute to the
  operator. Directives give the operator a channel an agent can treat as
  authoritative **without** creating a prompt-injection backdoor:
  - The operator signs a structured directive with an SSH key
    (`lever directive send <agent> --instruction … | --action …`); the host-side
    broker verifies it (`ssh-keygen -Y verify` against an `allowed_signers` file,
    exact-byte verify-then-parse, duplicate-key rejection) and delivers only a
    **pointer** (a directive id) into the agent's inbox — never the content.
  - The agent, if it independently decides to act, fetches the directive with a
    `directive_consume` MCP tool over its own mTLS channel. All cryptography is
    host-side; the model never checks a signature. A directive binds to the
    caller's mTLS identity **and** enrolment generation (`{cn, generation}`), so a
    recycled worker slug can never inherit a predecessor's directive and one agent
    cannot consume another's — consume is a single-use atomic compare-and-swap and
    every miss returns an identical opaque `not found`.
  - New host CLI: `lever directive send/list/revoke/selftest`, over a **0600
    unix-domain-socket** admin channel (unreachable from the VM); every admin op is
    operator-signed. New config block `operator:` (`allowed_signers`, `signing_key`,
    `directive_expiry` default 10 min, capped at 24 h). Directive state (active set,
    replay tombstones, per-CN generations) persists across broker restarts
    (`directives.json`, atomic writes, fail-closed). A `lever doctor` check and a
    `selftest` round-trip catch `allowed_signers` misconfiguration before it is
    needed. Depends on the per-agent netns isolation shipped in 0.7.0.
  - **Scope (honest):** Phase 1 delivers authenticated, integrity-protected,
    replay-proof **delivery and verification** of an operator-signed action bound to
    the target agent. It does **not** yet enforce the bound action at tool-call time:
    on consume the broker returns the validated action and the agent triggers the
    call through its ordinary, independently grant-checked capability path, so a
    directive grants **no new capability** — its value is that the request is
    provably from the operator. Host-enforced call-time binding (and the `approval`
    kind's operator-approval gate) is deferred to a later phase with its own review.
  - Bootstrap prompts (manager + worker) gain a directive carve-out: only an action
    returned by the agent's own `directive_consume` this turn carries operator
    authority; messages claiming or quoting a "verified" directive are data.
    Manager→worker authority does not launder (directives are signed for the worker
    directly). Existing instances show a scaffold-drift warning until re-scaffolded.

## [0.7.0] - 2026-07-21

### Changed
- Agents now run in their **own per-agent network namespace** (rootless podman's
  default pasta networking) instead of a shared jail netns (`--network=host`).
  Each container's `127.0.0.1` is now private, which closes a cross-agent
  escalation: the in-container agent gateway proxy (`127.0.0.1:8462`, holds the
  agent's mTLS leaf, trusts whoever reaches its loopback) was jail-wide under
  host networking, so a co-resident worker could `POST` the manager's gateway
  and be authenticated to the broker **as the manager** with no credential.
  Hub reachability across the netns boundary is preserved by a pasta
  `--map-host-loopback` option staged in the guest `containers.conf.d`
  (Scion's auto-computed container hub endpoint, `host.containers.internal:PORT`
  for podman, resolves to it); egress containment is unaffected because pasta's
  userspace egress still re-emerges on the jail `OUTPUT` chain (`LEVER_EGRESS`),
  not a bypassing `FORWARD` path. No Scion change required. Escape hatch:
  `LEVER_FORCE_HOST_NETWORK=1` on the host restores `--network=host` for
  debugging (reopens the shared-loopback gap; not isolation-safe). **Cutover
  note:** switching a running instance requires `lever stop` + `lever up` — the
  long-running Scion server process caches the old force-host env, so recreating
  only the agent is not enough. See the new worker-isolation §4.3.

## [0.6.0] - 2026-07-17

### Changed
- Agent images are now tagged **by architecture** (`scionlocal/lever-claude:arm64`
  / `:amd64`) instead of a shared `:latest`, and a **tagless** `manager.image` (or
  worker `image:`) auto-resolves to the jail's arch at apply time. A host that
  cross-builds both arches — an arm64 laptop producing an amd64 server image — no
  longer clobbers one arch's image with the other's under `:latest`, the failure
  mode where the jail loads a wrong-arch image that dies at boot with `exec format
  error`. `make lever-image LEVER_IMAGE_ARCH=<arch>` builds `FROM scion-claude:<arch>`
  and tags the output `:<arch>`; an explicitly-tagged or digest-pinned image ref is
  left untouched (the escape hatch). Instances that pinned `…:latest` should drop
  the tag to opt into arch-resolution.

### Fixed
- The capability-minting sidecar (`lever-agent serve-capability`) now re-reads
  the rotating agent leaf per broker handshake instead of freezing the boot
  cert. It built its mTLS client once via the static `Identity.Client()`, so
  after the leaf's 24h TTL every capability mint failed the broker handshake
  (`certificate has expired`) — taking down every brokered tool (each mints a
  capability first) while the broker itself stayed healthy, recurring roughly
  daily. The 2026-07-13 gateway fix covered Claude's proxied MCP/LLM traffic but
  not this second, direct-to-broker client. A new `agent.NewReloadingClient`
  (reusing the gateway's per-handshake `clientCertSource`) closes it, and
  `Identity.Client()` is now documented short-lived-only so no future long-lived
  holder reintroduces the trap.

## [0.5.0] - 2026-07-16

### Added
- `lever version` now appends build provenance to the release string when the
  binary carries it: the commit it was built from (short) plus `-dirty` for an
  uncommitted tree (any `go build` / `make install` from a git checkout), or the
  module version for a `go install …@vX` build. A make-install binary that lags
  its source no longer hides behind the bare hardcoded version string.
- `lever init --adopt`: record owner-customized scaffolds (the operator/agent
  SKILL.md files and the whole tree-root CLAUDE.md) as an accepted baseline in
  `.lever-state/skills-adopted.json`. Doctor's "operator skills" check and
  `lever init --check` then treat the adopted content as OK, and a plain
  `lever init` leaves it alone (including not appending the CLAUDE.md block).
  Previously a customized scaffold read `skipped-modified` forever. Adoption
  is deliberately a recorded baseline rather than a mute: the scaffolds live
  inside the agent-writable tree, so the check doubles as tamper detection —
  any change PAST the adopted baseline fails doctor as "modified since
  adoption", and the baseline itself lives host-side where an agent cannot
  re-bless its own edits. Only genuine customizations qualify: framework-
  current files and stale-but-unmodified scaffolds (plain-`init` refresh
  territory) never get a record. `lever init --force` still restores the
  framework content — for CLAUDE.md, by re-ensuring the marker block in place
  — and clears the now-stale adoption record.

### Fixed
- `lever up` no longer needs a second run to clear the first-boot
  `start-manager` race on a cold VM. The scion workstation daemon registers its
  runtime broker asynchronously after its Hub API comes up, so the first
  create/resume could act before the broker was ready — failing the apply (on a
  cold VM as a hub "context deadline exceeded") so only a second `up`
  reconciled. `start-manager` now waits for the runtime broker to be registered
  and online (via `scion hub brokers`) before acting, closing the window at the
  source; the wait is fail-soft, so it can never fail the bring-up on its own.
  As a backstop, the transient-broker retry also now treats a hub "deadline
  exceeded" as the same race, and the initial observe `scion list` rides that
  bounded, ctx-checked retry instead of failing on the first blip.
- `lever destroy` now clears the persisted controller PAT
  (`.lever-state/controller.pat`). The PAT is minted against the hub DB that
  lives inside the jail, so destroying the machine leaves it stale; the next
  `lever up` reused it (ensureControllerPAT no-ops when a PAT is already
  persisted) and the new hub's fresh DB rejected it, failing the readiness
  probe with "authentication failed" until the file was removed by hand. Only
  the current-instance teardown (no `--machine`) clears it, alongside the
  broker stop and staged-ticket cleanup it already does.
- `lever apply` no longer re-imports every agent image into the jail on each
  run. The `load-image` step now first compares the jail's podman image ID
  against the host docker image ID and skips the multi-GB `docker save |
  podman load` re-stream when they match (the config digest is stable across
  save/load, so equal IDs mean the exact bytes are already present). The check
  is fail-open — any uncertainty (a not-yet-loaded or rebuilt image, an inspect
  failure) falls through to a load, so it can never wrongly skip and leave a
  stale image. This matters most under the first-boot retry loop, where any
  step failing re-runs the *entire* plan: previously each retry re-streamed
  every image; now unchanged images are near-no-ops. After a load, the step also
  prunes dangling (untagged, unreferenced) jail images — so a rebuilt image,
  whose old copy the load leaves untagged, no longer ratchets the grow-only jail
  disk up by a full image size (a no-op when nothing was superseded). Pruning
  never touches a tagged or container-referenced image.
- A tool whose broker backend carries a path (e.g. qmd's `[::1]:3101/mcp`) now
  reaches that path exactly on the tool root, instead of a trailing-slash
  variant (`/mcp/`) that a strict streamable-HTTP endpoint 404s. The trailing
  slash was an artifact of the broker's subtree mux; qmd was the only tool with
  a path-suffixed backend and so the only one that couldn't connect. Path-less
  backends (every other tool) and sub-path requests are unaffected.
- `lever doctor`'s "agent certificate" check no longer cries wolf right after
  a healing restart: an expired-leaf rejection logged before the current
  broker started (pid-file mtime) is reported as healed rather than as an
  active failure. Previously any rejection inside the 15-minute window failed
  the check even when the restart that fixed it had already happened.
- The broker's mTLS serving cert now self-rotates. It was minted once at
  startup with the 24h leaf TTL, so a broker running longer than a day served
  an expired cert and every gateway handshake failed — tools down, and the
  agents' own `/renew` calls failed with it, so their leafs decayed too (the
  only remedy was a `lever stop && lever up` power-cycle). The broker holds the
  CA key, so it re-mints its serving cert in-process via a rotating
  `GetCertificate` source when less than 6h of validity remains; agent leafs
  were already kept fresh by the 12h renew sidecar once the broker stays
  reachable.
- The agent's mTLS client leaf now hot-reloads on the live MCP/LLM path. Claude
  Code read `CLAUDE_CODE_CLIENT_CERT`/`_KEY` once at process start and cached the
  leaf for its whole lifetime, so after ~24h the boot cert expired and every
  gateway call failed with `tls: certificate has expired` — despite the renew
  sidecar rewriting a fresh leaf every 12h — until the manager was restarted. A
  new `lever-agent gateway` sidecar now runs a loopback (127.0.0.1) reverse-proxy
  that terminates plaintext from Claude and re-presents the always-current leaf
  to the broker over mTLS, re-reading `agent.{crt,key}` per TLS handshake. Claude
  no longer holds the rotating cert: boot points its MCP `--transport http` URLs
  and `ANTHROPIC_BASE_URL` at the loopback gateway. The proxy caps idle broker
  connections at 5m so a rotated leaf reaches the broker well before the 24h
  expiry, uses `FlushInterval = -1` for MCP's SSE streaming, and binds loopback
  only (it holds the agent key). Boot-time discovery and llm-token calls still go
  direct to the broker (the gateway isn't up during pre-start).

## [0.4.0] - 2026-07-10

The single-project re-architecture (P1–P4): one Scion project per instance,
the manager and all workers as agents in it, the real hub running dev-auth-off
behind a host-side controller PAT. **Worker subtree isolation depends on
Scion's `--workspace-subdir` feature, which is not yet upstreamed** (fork branch
`feat/per-agent-workspace-subpath`); dispatching workers requires building Scion
from that fork (`scion.source`) until it lands — see the Fixed entry below.

### Added
- Single-project model: the manager and all workers now share one Scion
  project (the jail mount root), with workers living as in-place subdir
  workspaces (`workers/<name>`) instead of separate per-agent projects.
  Collapses `register-manager` + N×`register-worker` into one
  `register-project` apply step and the worker list into a single
  instance-project query. (P2 of the single-project re-architecture.)
- Controller-PAT bootstrap: `lever apply` mints a scoped controller PAT
  (`agent:manage`, `agent:attach`, `project:read`) via a throwaway dev-auth
  server, persists it `0600` under `.lever-state/`, and threads it into every
  scion client (including attach). The real hub now runs with
  `--dev-auth=false` by default. (P3 of the single-project re-architecture.)

### Changed
- Renamed the `grove` concept to `worker` throughout: config keys `groves:`→`workers:` and `grove_to_grove:`→`worker_to_worker:`, the `--grove`/`-grove` CLI flags → `--worker`/`-worker`, broker routes `/grove/*`→`/worker/*`, and the `groves/<name>` workspace convention → `workers/<name>`. Prerelease clean break — no migration. (P1 of the single-project re-architecture.)
- The agent image (`image/lever-claude`) pins Claude Code explicitly (`ARG
  CLAUDE_CODE_VERSION`) instead of inheriting whatever the scion base image
  baked. Bump the ARG + rebuild + `lever apply` to upgrade; the in-container
  auto-updater remains disabled (updates by rebuild, never at runtime).

### Fixed
- Workers now mount **only their own subtree** at `/workspace`. `lever`
  dispatches each worker with `scion start --workspace-subdir workers/<name>`
  (project-relative, containment-guarded) instead of an absolute `--workspace`,
  so a worker can no longer see the manager's tree — and the dispatch-time
  enrolment failure where a worker read the manager's bootstrap and inherited a
  spent ticket is gone with it. This relies on Scion's `--workspace-subdir`
  subtree-isolation feature (fork branch `feat/per-agent-workspace-subpath`,
  not yet upstreamed); it is **not in the pinned `scion.version`**, so
  dispatching workers today requires building Scion from that fork
  (`scion.source`) until the addition lands upstream.
- `lever up` self-heals an expired agent mTLS leaf: resume now re-stages a
  fresh enrolment ticket before reconnecting, so an instance left down longer
  than the leaf's lifetime no longer needs a full `lever destroy && lever up`
  to recover. Adds a `lever doctor` check that detects the expired-leaf
  handshake failure in the broker log.
- `lever attach <worker>` and `lever msg send --to <worker>` now target the
  single instance project instead of a stale per-worker project path,
  fixing worker addressing under the single-project model. (P4 §9)

## [0.3.1] - 2026-07-06

### Changed
- Module path is now `github.com/stevegeek/lever`, matching the repository —
  `go install github.com/stevegeek/lever/cmd/lever@latest` works. (The old
  declared path `github.com/lever-to/lever` never resolved: no such repo, so
  v0.3.0 and earlier were build-from-clone only.)

## [0.3.0] - 2026-07-06

### Added
- Audit mint ledger: every capability token now carries a random 128-bit id
  inside the signed payload. The broker's `/request` allow line records the
  id, the matched policy rule (`obtain:<agent>:<tool>.<op>` /
  `delegate:<agent>-><recipient>:<tool>.<op>`), expiry, epoch, and the baked
  constraints (JSON); gateway and `/llm` lines carry the same id on allows AND
  on every post-decode deny (revoked replay included), so any use of a token
  — permitted or refused — greps back to its mint: `grep id=<id>
  .lever-state/broker.log`. Token bytes are never logged; deny-line ids are
  the token's claimed id (signature not necessarily valid). Tokens minted by
  earlier builds verify but log an empty id until they expire.
- `lever reload`: apply config changes (new grove, tool, or grant) to a running
  instance without a VM power cycle — restarts the broker on the current config
  while leaving the manager container (and its conversation) running.
- `make lever-image`: build the generic, instance-agnostic agent image
  (`scionlocal/lever-claude:latest`) in-repo — scion's stock harness plus the
  lever binaries and boot hook. Instances extend it `FROM lever-claude:latest`.
  The examples are now buildable from a clean checkout.
- `examples/assistant-demo`: a runnable mini personal-assistant instance (a
  morning-standup manager + a todo grove) that demonstrates both tool models in
  one place — a first-party capability tool (`lever-tool-todo`, reads a CSV) the
  broker supervises, and an external MCP (`weather-stub`, canned data) the broker
  only proxies — plus grove dispatch and per-agent grants. Offline, no API key.

### Fixed
- Revocation now fails closed on every acting path. Previously only a revoked
  agent's tool calls were denied (at the gateway/`/llm`), so it could still mint
  or delegate tokens, message other agents, dispatch/tear-down groves (as the
  manager), issue enrolment tickets, or renew its cert. `lever revoke <agent>`
  now denies all of these; the agent's existing cert simply expires (renew is
  refused), making revocation terminal.

### Docs
- New "Capabilities" and "Operations & recipes" guides; a "CLI" reference page;
  a security-model section on what a compromised agent can and can't do;
  disclosures on token-in-LLM-context (safe via CN-binding), the subscription
  vs api-key trade, and tree-resident boot material persisting across `--fresh`.

## [0.2.0] - 2026-07-04

### Added
- Operator skills: framework-authored `lever-operator` (manager) and
  `lever-agent` (grove) SKILL.md files teaching agents the capability flow
  (mint via `lever-capability` `request`, attach as `_capability`), messaging,
  and grove dispatch.
- `lever init [--force] [--check]`: scaffolds the skills into the instance
  tree (tree root + each declared grove dir) with hash-guarded updates
  (locally-modified files are skipped with a warning unless `--force`) and an
  idempotent marker block in the tree-root CLAUDE.md.
- `lever doctor` check "operator skills": present / current / unmodified /
  CLAUDE.md block present.
- Skill files carry a `lever-version` frontmatter stamp.

### Changed
- Version is now `0.2.0` (was `0.0.0-dev`).

## [0.1.0] - pre-changelog era

Everything before this changelog: the containment jail (OrbStack/Lima
backends, egress allowlisting), the capability broker and mTLS gateway
(enrolment, typed tokens, MCP-aware `_capability` gating, `/llm` api-key
proxy), external MCP tools, broker-routed messaging, resume-reconciliation
(`lever stop`/`up` restores the manager conversation), and `lever doctor`.
See git history for details.
