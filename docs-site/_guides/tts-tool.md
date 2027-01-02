---
title: "The tts tool"
nav_order: 5.854
parent: Tools
permalink: /tts-tool/
---
The `tts` broker tool (`lever-tool-tts`) reads agent messages aloud on the chat page with a natural
neural voice that runs on your own host. It serves the chat page's
[read-aloud](/remote-access/#server-voices) when `remote.voice.read_aloud` is `server`. Agent text
goes only to your host, never to a cloud speech service. Part of [tools](/tools/); see also the
[whisper tool](/whisper-tool/), its speech-to-text counterpart.

## What it does

For each part of a message the page reads aloud, the remote proxy sends the text to the tool's Unix
socket (`-speak-socket`), not through the broker. The tool runs
[sherpa-onnx](https://github.com/k2-fsa/sherpa-onnx)'s `sherpa-onnx-offline-tts` once, as its
child, with a speech model from lever's pinned table, and answers the audio as WAV. The default
model is Kokoro v1.0, with 28 English voices.

**The guarantees:** text and audio are never stored or logged. The jail cannot reach the socket,
and the engine has no port. The tool runs the engine only with model files unpacked from an archive
whose size and sha256 match lever's table, each unchanged since, and only from a program file that no
one but you or root can change. The engine gets a reduced environment and no stdin, and its output is
discarded (it prints the text it speaks).

**For agents** the tool offers one read-only MCP operation, `voices` (the model, its voices and the
default). It gives an agent nothing to speak with, and needs an `obtain` grant like any other.

## Requirements

- sherpa-onnx's `sherpa-onnx-offline-tts`, which you install yourself (below). Install it outside
  the tree, owned by you or root and writable by no one else. Lever never builds or installs it.
- Disk space for the model: about 370 MB for `kokoro-multi-lang-v1_0` and 85 MB for
  `piper-en_GB-alba-medium`, the shared English lexicon included, and as much again while `lever
  voice fetch` unpacks it (the archives are 350 MB and 67 MB, and the lexicon 6 MB). The engine
  runs on the CPU.
- sherpa-onnx 2.0 or later (lever was checked with 2.0.1). A 1.x release refuses lever's arguments
  ("Errors in config!"). The tool speaks a short probe text before it serves, and reports itself not
  ready, with the reason in its log, if that fails; it tries again a minute later.
- Install the tool with `make install`. Releases ship it for darwin and linux.
- [Remote access](/remote-access/) with the chat page and `remote.voice` on (read-aloud is part of
  it).

### Install sherpa-onnx

Build it from source (CMake and a C++17 compiler), unpack a prebuilt release archive for your
platform from the project's GitHub releases, or take the program from the `sherpa-onnx-bin`
package on PyPI (`pip install sherpa-onnx-bin` in a virtual environment puts
`sherpa-onnx-offline-tts` in its `bin/`). From source:

```sh
git clone https://github.com/k2-fsa/sherpa-onnx
cd sherpa-onnx && git checkout <a release tag, 2.0 or later, such as v2.0.1>
mkdir build && cd build
cmake -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF ..
make -j4 sherpa-onnx-offline-tts
sudo install -m 0755 bin/sherpa-onnx-offline-tts /usr/local/bin/
```

A static build (`BUILD_SHARED_LIBS=OFF`) is one file. With a shared build or a prebuilt archive,
keep the program with its `lib/` directory, for example under `/opt/sherpa-onnx/`, owned by root,
and point `-server` at `/opt/sherpa-onnx/bin/sherpa-onnx-offline-tts`. Check it with
`sherpa-onnx-offline-tts --help`. The tool checks the program file and its directory, not the
libraries next to it: keep `lib/` as safe from other users as the program. Run `lever reload` after
an upgrade: the tool refuses a program path that resolves to another file than at its start.

### A CPU-only Linux host

The engine always runs on the CPU, so a host with no GPU needs nothing more.

**Expected latency.** Measured with sherpa-onnx 2.0.1 on an AMD Ryzen 9 9950X, best of three runs:

| Model, threads | 41 characters (2.3 s of audio) | 207 characters (10.9 s of audio) |
|---|---|---|
| `kokoro-multi-lang-v1_0`, 2 (default) | 1.9 s | 3.7 s |
| `kokoro-multi-lang-v1_0`, 4 | 1.8 s | 2.9 s |
| `piper-en_GB-alba-medium`, 2 | 1.1 s | 1.6 s |

An older 6-core Intel CPU is slower per core: expect two to three times these times, still about as
fast as the audio plays. This was not measured on such a host. With cores to spare, raise `-threads`.

## Configure the tool

```yaml
broker:
  tools:
    - name: tts
      command: [/home/you/.local/bin/lever-tool-tts,
                -tree, /home/you/my-instance/workspace,
                -models, /home/you/my-instance/.lever-state/voice-models,
                -server, /usr/local/bin/sherpa-onnx-offline-tts,
                -model, kokoro-multi-lang-v1_0,
                -voice, bf_emma,
                -speak-socket, /home/you/my-instance/.lever-state/tts/speak.sock]
      backend: 127.0.0.1:3213
      operations:
        - {name: voices}
remote:
  voice:
    enabled: true                                                       # with the rest of remote.voice
    socket: /home/you/my-instance/.lever-state/whisper/dictate.sock     # dictation (whisper tool)
    read_aloud: server
    speak_socket: /home/you/my-instance/.lever-state/tts/speak.sock     # the tool's -speak-socket
```

The broker adds `-backend` and `-admin` itself. Every other setting is a flag in `command`. Lever
recognises the tool by its program's base name, `lever-tool-tts` (also behind an `env` prefix), or a
command that takes `-speak-socket`:

| Flag | Required | Meaning |
|---|---|---|
| `-tree` | yes | Absolute path of the instance tree. Config load requires it and refuses a value that is not the instance's `tree`. |
| `-models` | yes | Absolute path of the directory with the models. `lever voice fetch` downloads into it, each speech model in its own directory. Outside the tree, and with no comma (sherpa-onnx reads a comma in a lexicon option as a list separator). Each run's output is written to a private directory in it and removed at once. It may be the whisper tool's `-models`. |
| `-server` | yes | Absolute path of `sherpa-onnx-offline-tts`. Outside the tree; a `manager.read_only` entry does not excuse it. Its real file must be an executable owned by you or root that no one else can write to, in a directory no one else can write to. |
| `-model` | no | A name from lever's pinned speech table: `kokoro-multi-lang-v1_0` (default) or `piper-en_GB-alba-medium` (lighter, one voice, less natural, American pronunciations). |
| `-voice` | no | The default voice, one of the model's. Default: `bf_emma` for Kokoro, `alba` for the Piper model. The page's voice picker can choose another per device. |
| `-speed` | no | Speaking rate, `0.5` to `2.0`. Default `1`, the model's own pace. |
| `-threads` | no | CPU threads of one run, `1` to `16`. Default `2`. |
| `-max-chars` | no | The longest text of one request, in characters, `100` to `2000`. Default `600`. The page splits a message into parts of at most this many. |
| `-speak-socket` | yes | Absolute path of the speech socket, outside the tree, at most 103 bytes. Its directory must be yours and private (`0700`); the tool creates it when it is missing. `remote.voice.speak_socket` must be the same path, and it must not be a dictation socket or another tts tool's. |
| `-name` | no | Tool name. Default `tts`. It must equal the `name` in the config. |

Config load checks each of these, and refuses the program, the models and the socket inside the tree.

**Voices.** Of `kokoro-multi-lang-v1_0` lever offers the English voices only:

- American: `af_alloy`, `af_aoede`, `af_bella`, `af_heart`, `af_jessica`, `af_kore`, `af_nicole`,
  `af_nova`, `af_river`, `af_sarah`, `af_sky`, `am_adam`, `am_echo`, `am_eric`, `am_fenrir`,
  `am_liam`, `am_michael`, `am_onyx`, `am_puck`, `am_santa`
- British: `bf_alice`, `bf_emma`, `bf_isabella`, `bf_lily`, `bm_daniel`, `bm_fable`, `bm_george`,
  `bm_lewis`

**How text is read.** sherpa-onnx speaks only words in its lexicons and skips the rest, so the tool
rewrites those first. Numbers become words ("3.5%" is "three point five percent", a version's
"1.0.2" is "one point zero point two"). A word in no lexicon is split where its case changes
("GitHub" is "Git Hub"), and any part still unknown is spelled letter by letter ("gofmt" is "g o f m
t"). Symbols other than sentence punctuation become spaces.

## Fetch the model

```sh
lever voice fetch kokoro-multi-lang-v1_0
lever voice fetch                  # the whisper tool's model, and the tts tool's
```

The download is sherpa-onnx's archive of the model and its English lexicon, from
[GitHub](https://github.com/k2-fsa/sherpa-onnx/releases/tag/tts-models). Lever keeps them only if
their size and sha256 match its table, unpacks the archive into `<models>/<model>/`, writes a manifest
of every file there, and deletes the archive. If sherpa-onnx uploads an archive again, `lever voice
fetch` refuses it until a lever release pins the new one; a model already fetched keeps working. With
no tts tool configured, it downloads into `.lever-state/voice-models/`; point `-models` at that
absolute path.

Neither the tool nor the proxy ever downloads a model. Before every run the tool checks the program
and the model, and refuses a file in the model's directory that changed or was added. That guards
against a damaged, partial or changed model, not against a program running as you, which could
rewrite the manifest too. A model fetched later is picked up at the next request.

Then run `lever reload` and `lever doctor`. Beside the tool's own row:

| Row | What it checks |
|---|---|
| `tts tool` | asks the speech socket: not running, not ready, or ready with the model, voice and limits |
| `tts model` | every file of the `-model` in `-models` against its manifest, and that no other file is there |
| `voice` | says which read-aloud the chat page uses |

Without `read_aloud: server`, the first two are about the first tts tool in `broker.tools`.

## How a request runs

1. The page cleans the message (no markdown, no code blocks), splits it into parts of whole sentences
   and asks for one part at a time.
2. The proxy checks the login, the request and the [limits](#limits), then posts the text to the
   socket.
3. The tool cleans the text again: control and format characters and angle brackets become spaces,
   and no part can be read as an option of the engine. It refuses an empty text, one over
   `-max-chars`, one that grows past four times `-max-chars` once numbers and unknown words are
   written out, and a voice the model lacks.
4. It runs the engine once, with a private output directory under `-models`, deletes the directory,
   and answers a WAV it writes itself from the samples.

One run at a time, of at most 2 minutes. A request whose page went away kills its run. On Linux the
run also dies with a tool that is killed; on macOS it ends by itself when its text is spoken.

The tool writes one line per request to `.lever-state/tool-logs/tts.log`: the length, the voice, the outcome and
the latency. Never the text.

## Limits

The proxy's limits, per login, kept in memory (they start again when the proxy restarts):
40,000 characters an hour, 200,000 a day, and 1,200 requests an hour. Three requests at a time in
all, of which a contact never takes the last, so an operator can always listen; one at a time per
login; one with the engine at a time. A text the engine never got (the tool was down or refused
it, or the page gave up while it waited) does not count. A login with `voice: false` gets no
read-aloud at all.

## Trust boundaries

| Who | Reaches | Why |
|---|---|---|
| The remote proxy | the speech socket | It runs as your user; the socket is `0600`. It checks, before each request, that the socket's directory is private and yours. |
| Agents | the tool's MCP backend, through the broker only | The broker forwards `/mcp/tts/` with the tool secret. The tool offers only `voices`, read-only, and only with a capability. |
| Agents | not the socket, not the engine | The jail reaches no host Unix socket, config load refuses the socket path inside the tree, and the engine has no port. |
| Agent text | the engine, as plain text | Bounded, cleaned, never markup, never an option. The engine gets no path in the tree (its files are outside it) and is not expected to use the network, but it is not sandboxed: it runs as your user. Install a sherpa-onnx you trust. |
| Other local users | the engine's command line | The text of a part is the engine's argument, so a local user who can list processes with their arguments can read it while it runs (on Linux every user can, unless `/proc` is mounted with `hidepid`). Run the tool only on a host where you trust every local user, as for the whisper tool. |
