// Package state is the host-side instance state directory: the .lever-state
// layout beside lever.yaml and the file helpers host components use on it
// (JSON state, 0600 secrets, pid files, the remote-proxy stamp). It holds no
// daemon logic.
package state

import "path/filepath"

// State is the host-side instance state directory.
type State struct{ Dir string }

// DirName is the state directory's name beside lever.yaml. User-facing text
// should use it rather than a literal.
const DirName = ".lever-state"

func ForConfig(configDir string) State {
	return State{Dir: filepath.Join(configDir, DirName)}
}

func (s State) CACert() string        { return filepath.Join(s.Dir, "ca.crt") }
func (s State) CAKey() string         { return filepath.Join(s.Dir, "ca.key") }
func (s State) BrokerKey() string     { return filepath.Join(s.Dir, "broker.key") }
func (s State) BrokerPub() string     { return filepath.Join(s.Dir, "broker.pub") }
func (s State) Revocation() string    { return filepath.Join(s.Dir, "revocation.json") }
func (s State) Directives() string    { return filepath.Join(s.Dir, "directives.json") }
func (s State) DirectiveSock() string { return filepath.Join(s.Dir, "directive.sock") }
func (s State) PID() string           { return filepath.Join(s.Dir, "broker.pid") }
func (s State) Log() string           { return filepath.Join(s.Dir, "broker.log") }
func (s State) OutLog() string        { return filepath.Join(s.Dir, "broker.out.log") }
func (s State) RemotePID() string     { return filepath.Join(s.Dir, "remote.pid") }
func (s State) RemoteLog() string     { return filepath.Join(s.Dir, "remote.log") }
func (s State) RemoteAudit() string   { return filepath.Join(s.Dir, "remote-audit.jsonl") }

// ChatVerified is the broker's record of chat messages already verified (one
// use each), kept across broker restarts.
func (s State) ChatVerified() string { return filepath.Join(s.Dir, "chat-verified.jsonl") }

// SentLedger is the broker's record of every message lever sends to an agent
// (sentledger): written and read by the broker only.
func (s State) SentLedger() string { return filepath.Join(s.Dir, "sent-ledger") }

// MsgStore is the broker's message store (msgstore), one log per room:
// written and read by the broker only.
func (s State) MsgStore() string { return filepath.Join(s.Dir, "msgstore") }

// UsageLedger is the broker's record of the tokens each agent's Claude API
// calls used (package usageledger): one JSON-lines file per UTC day.
func (s State) UsageLedger() string { return filepath.Join(s.Dir, "usage-ledger") }

// FilesLedger is the record of the chat page's file exchange (package
// fileledger): uploads written by the remote proxy, shares by the broker.
func (s State) FilesLedger() string { return filepath.Join(s.Dir, "files-ledger") }

// VoiceModels holds the pinned Whisper models `lever voice fetch` downloads
// (0700, each file 0600); a tool whose -models points here checks the model
// before each whisper-server start. Never audio or a transcript.
func (s State) VoiceModels() string { return filepath.Join(s.Dir, "voice-models") }

// Agents is the broker's registry of spawned agents, destroyed ones
// included, so no name is ever drawn twice.
func (s State) Agents() string { return filepath.Join(s.Dir, "agents.json") }

// RuntimeDir holds the podman agent runtime's host-side state (0700): the
// agent records, their lock, the per-agent lifecycle locks, the instructions
// files and the broker's event log.
func (s State) RuntimeDir() string { return filepath.Join(s.Dir, "runtime") }

// RuntimeAgents is the podman runtime's agent records (podmanrt.File, 0600).
// It is not Agents: that one records who spawned what, this one only what a
// start needs.
func (s State) RuntimeAgents() string { return filepath.Join(s.RuntimeDir(), "agents.json") }

// RuntimeLock is the flock every change to RuntimeAgents takes; the broker,
// lever stop, lever doctor and apply all write the file.
func (s State) RuntimeLock() string { return filepath.Join(s.RuntimeDir(), "agents.lock") }

// RuntimeLocks holds one flock per agent, taken by each lifecycle verb.
func (s State) RuntimeLocks() string { return filepath.Join(s.RuntimeDir(), "locks") }

// RuntimeEvents is the broker's event log for podman agents (append-only
// JSON lines, 0600).
func (s State) RuntimeEvents() string { return filepath.Join(s.RuntimeDir(), "events.jsonl") }

// RuntimeInstructions is the standing instructions of agent name (0600),
// written at create. name must already be a checked agent name.
func (s State) RuntimeInstructions(name string) string {
	return filepath.Join(s.RuntimeDir(), "instructions", name+".md")
}

// ImageBuildLogs holds the output of each template's last image build
// (image_build), <template>.log.
func (s State) ImageBuildLogs() string { return filepath.Join(s.Dir, "image-builds") }

// AgentArchives holds the workspaces destroy archived (0700).
func (s State) AgentArchives() string { return filepath.Join(s.Dir, "agent-archives") }

// MessageQueue holds the broker's queue of messages to agents that are not
// running, a directory per recipient: written and read by the broker only.
func (s State) MessageQueue() string { return filepath.Join(s.Dir, "message-queue") }

// AgentConversations holds a directory of conversation backups per spawned
// agent, taken when it is destroyed.
func (s State) AgentConversations() string { return filepath.Join(s.Dir, "agent-conversations") }

// WorkerSessions is the store of workers' named Claude sessions (package
// workersession): every session a worker is not on.
func (s State) WorkerSessions() string { return filepath.Join(s.Dir, "worker-sessions") }

// Sessions records each agent's last fresh session start and the skill text
// then (sessionrec): written by apply (manager) and the broker (workers),
// read by the remote proxy before it lets a contact post to an agent.
func (s State) Sessions() string { return filepath.Join(s.Dir, "sessions.jsonl") }

// ConversationLock is the flock every change to the manager's record takes
// (lever conversation new and restore, up, apply, stop, reload, and the
// broker's heal of the manager).
func (s State) ConversationLock() string { return filepath.Join(s.Dir, "conversation.lock") }

// DailyReset is the broker's record of the manager's daily new conversation
// (package dailyreset); DailyResetLock keeps two brokers' schedulers apart.
func (s State) DailyReset() string     { return filepath.Join(s.Dir, "daily-reset.json") }
func (s State) DailyResetLock() string { return filepath.Join(s.Dir, "daily-reset.lock") }

// ChatSock is the local chat server's UNIX socket (0600), beside the
// operator socket; ChatDir is its state directory (its lock and store).
func (s State) ChatSock() string { return filepath.Join(s.Dir, "chat.sock") }
func (s State) ChatDir() string  { return filepath.Join(s.Dir, "chat") }

// ChatRecords is the broker's own room records: own/<id>.json,
// 0600 in 0700 directories, outside the chat server's directory, written
// only by the broker.
func (s State) ChatRecords() string { return filepath.Join(s.Dir, "chat-records") }

// RoomBook is the room book's directory of an earlier 2.0 pre-release. No
// code writes it any more: its presence is refused at start.
func (s State) RoomBook() string { return filepath.Join(s.Dir, "rooms") }

// ChatStore is the local chat server's message store (package msgstore):
// the chat server child's working directory, the one place it may write.
func (s State) ChatStore() string { return filepath.Join(s.ChatDir(), "store") }

// ChatChildStatus is the chat server child's state as its supervisor last
// wrote it (doctor reads it). It lies outside the store, where the child
// cannot write.
func (s State) ChatChildStatus() string { return filepath.Join(s.ChatDir(), "child.json") }

// ChatWakes is the last run of each wake command of a hub that serves chat
// (chat.serve.instances[].wake), outside the store as ChatChildStatus is.
func (s State) ChatWakes() string { return filepath.Join(s.ChatDir(), "wakes.json") }

// ChatLog is the chat server child's own log, its standard output and
// error (0600, bounded by its supervisor: at its limit it moves to
// ChatLog()+".1"). It lies outside the store and is written by the
// supervisor, so the child can neither truncate it nor reach the broker's.
func (s State) ChatLog() string { return filepath.Join(s.ChatDir(), "chat.log") }

// OperatorSock is the broker's UNIX socket for `lever msg send` (0600,
// bound only when the state directory is outside the tree).
func (s State) OperatorSock() string { return filepath.Join(s.Dir, "operator.sock") }

// DirectiveAudit is the broker's operator-directive audit log.
func (s State) DirectiveAudit() string { return filepath.Join(s.Dir, "directives.log") }

// Skills records the scaffold hashes `lever init` wrote into the tree;
// SkillsAdopted records owner-blessed customizations (`init --adopt`).
func (s State) Skills() string        { return filepath.Join(s.Dir, "skills.json") }
func (s State) SkillsAdopted() string { return filepath.Join(s.Dir, "skills-adopted.json") }

// RemoteStamp records the version and remote config a running proxy was
// started with, so apply can tell "already serving" from "serving something
// else". The proxy must not grow an HTTP endpoint for this (unlike the
// broker's /epoch): it fronts the chat page, so any listener of its own would be
// reachable by whatever reaches the proxy. A host-side file only lever
// writes keeps the answer private.
func (s State) RemoteStamp() string { return filepath.Join(s.Dir, "remote.stamp") }

// HWEFailStamp records that the guest_kernel hwe install failed in the jail
// VM, keyed by its /etc/machine-id: while it names the VM and egress is
// closed, apply and up warn instead of running apt again. Deleting it
// retries.
func (s State) HWEFailStamp() string { return filepath.Join(s.Dir, "hwe-install-failed.json") }

// GuestLogs holds the jail VM's console logs, saved before each VM start
// and when a running VM's console shows a kernel panic (0700, each file 0600).
func (s State) GuestLogs() string { return filepath.Join(s.Dir, "guest-logs") }

// PushDir holds the remote proxy's Web Push key, subscriptions and last
// send result (remote.push), each 0600.
func (s State) PushDir() string { return filepath.Join(s.Dir, "push") }

func (s State) ToolLogDir() string { return filepath.Join(s.Dir, "tool-logs") }

// BringupLogDir holds one JSON-lines record per bring-up, and LastBringup.
func (s State) BringupLogDir() string { return filepath.Join(s.Dir, "logs") }

// LastBringup is the summary of the last bring-up, which doctor shows.
func (s State) LastBringup() string { return filepath.Join(s.BringupLogDir(), "last-bringup.json") }
