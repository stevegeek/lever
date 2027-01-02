package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stevegeek/lever/v2/internal/testutil"
)

// hostPathsInstance writes a config whose tree is ws, with ws/tools (a
// read_only candidate) and ws/workers/w (a worker dir) on disk, and returns
// the config path and the instance root.
func hostPathsInstance(t *testing.T, body string) (string, string) {
	t.Helper()
	p := writeConfig(t, "name: demo\nbackend: orbstack\ntree: ws\n"+body)
	root := filepath.Dir(p)
	hostPathsTree(t, root)
	return p, root
}

func hostPathsTree(t *testing.T, root string) {
	t.Helper()
	mustWrite(t, filepath.Join(root, "ws", "tools", "bin"))
	mustWrite(t, filepath.Join(root, "ws", "secret"))
	mustWrite(t, filepath.Join(root, "ws", "workers", "w", "bin"))
}

// shortTemp is under /tmp so a Unix socket path in it stays within the
// platform's limit however long TMPDIR is: the test must reach the tree
// check, not the length check.
func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "lv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// whisperCmd is a lever-tool-whisper command for the tree ROOT/ws with
// models, program and socket outside it, then extra.
func whisperCmd(extra string) string {
	return "[/opt/lever/lever-tool-whisper, -tree, ROOT/ws, -whisper-port, \"9100\", -models, /m, -server, /s, -dictate-socket, /run/lv/d.sock" + extra + "]"
}

func supervisedTool(cmd string) string {
	return "broker:\n  api_key_file: key\n  tools:\n    - name: t\n      backend: 127.0.0.1:3201\n      operations: [{name: read}]\n      command: " + cmd + "\n"
}

func TestHostPathsRefusedInsideTree(t *testing.T) {
	cases := []struct{ name, body, key string }{
		{"oauth_token_file", "broker:\n  oauth_token_file: ws/secret\n", "broker.oauth_token_file"},
		{"oauth_token_file missing", "broker:\n  oauth_token_file: ws/new/oauth\n", "broker.oauth_token_file"},
		{"api_key_file", "manager: {}\nbroker:\n  api_key_file: ws/secret\n", "broker.api_key_file"},
		{"signing_key", "manager: {}\noperator:\n  signing_key: ws/secret\n", "operator.signing_key"},
		{"allowed_signers", "manager: {}\noperator:\n  allowed_signers: ws/secret\n", "operator.allowed_signers"},
		{"command", "manager: {}\n" + supervisedTool("[ws/tools/bin]"), "broker.tools[t] command"},
		{"command absolute missing", "manager: {}\n" + supervisedTool("[ROOT/ws/gone/bin]"), "broker.tools[t] command"},
		{"tree itself as state", "manager: {}\n" + supervisedTool("[/usr/bin/true, -state, ROOT/ws]"), "broker.tools[t] -state"},
		{"app-key", "manager: {}\n" + supervisedTool("[/usr/bin/true, -app-key, ROOT/ws/secret]"), "broker.tools[t] -app-key"},
		{"token-file with =", "manager: {}\n" + supervisedTool("[/usr/bin/true, --token-file=ws/secret]"), "broker.tools[t] -token-file"},
		{"script argument", "manager: {}\n" + supervisedTool("[/usr/bin/ruby, ROOT/ws/tools/bin]"), "broker.tools[t] script"},
		{"sh -c command", "manager: {}\n" + supervisedTool("[sh, -c, \"exec ROOT/ws/tools/bin --x\"]"), "broker.tools[t] -c code"},
		{"whisper models", "manager: {}\n" + supervisedTool(whisperCmd(", -models, ROOT/ws/models")), "broker.tools[t] -models"},
		{"whisper socket", "manager: {}\n" + supervisedTool(whisperCmd(", -dictate-socket, ROOT/ws/d.sock")), "broker.tools[t] -dictate-socket"},
		// A value-taking flag never takes a following flag as its value.
		{"state after a valueless flag", "manager: {}\n" + supervisedTool(whisperCmd(", -model, -state, ROOT/ws/secret")), "broker.tools[t] -state"},
		{"state after a valueless github flag", "manager: {}\n" + supervisedTool("[/usr/bin/true, -tree, -state, ROOT/ws/secret]"), "broker.tools[t] -state"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A short root: the socket case stays within the Unix socket
			// path limit with any TMPDIR.
			root := shortTemp(t)
			p := filepath.Join(root, "lever.yaml")
			hostPathsTree(t, root)
			body := "name: demo\nbackend: orbstack\ntree: ws\n" + strings.ReplaceAll(tc.body, "ROOT", root)
			if !strings.Contains(body, "broker:") {
				body += "broker:\n  api_key_file: key\n"
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadNoHostChecks(p)
			testutil.WantErrContaining(t, err, tc.key, "inside the mounted tree", "move it outside the tree")
		})
	}
}

// A link at the instance root into the tree, or a case alias of the tree on
// a case-insensitive filesystem, names agent-writable bytes all the same.
func TestHostPathsRefusedThroughSymlink(t *testing.T) {
	p, root := hostPathsInstance(t, "broker:\n  oauth_token_file: img/secret\n")
	if err := os.Symlink("ws", filepath.Join(root, "img")); err != nil {
		t.Fatal(err)
	}
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.oauth_token_file", "inside the mounted tree")
}

// A program reached through a link is refused even under read_only: the
// link is not covered by the read-only mount.
func TestHostProgramRefusedThroughLinkInTree(t *testing.T) {
	p, root := hostPathsInstance(t, "manager:\n  read_only: [tools]\n"+supervisedTool("[ws/link/bin]"))
	if err := os.Symlink("tools", filepath.Join(root, "ws", "link")); err != nil {
		t.Fatal(err)
	}
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.tools[t] command", "through a symbolic link")
}

// An in-tree link that points OUT is refused too: the agent can repoint it.
func TestHostPathRefusedThroughLinkOutOfTree(t *testing.T) {
	p, root := hostPathsInstance(t, "manager: {}\n"+supervisedTool("[ws/out]"))
	outside := filepath.Join(t.TempDir(), "bin")
	mustWrite(t, outside)
	if err := os.Symlink(outside, filepath.Join(root, "ws", "out")); err != nil {
		t.Fatal(err)
	}
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.tools[t] command", "through a symbolic link")
}

func TestHostPathsOutsideTreeAccepted(t *testing.T) {
	outside := t.TempDir()
	mustWrite(t, filepath.Join(outside, "secret"))
	mustWrite(t, filepath.Join(outside, "bin"))
	body := "manager: {}\noperator:\n  signing_key: " + outside + "/secret\n  allowed_signers: signers\n" +
		supervisedTool("["+outside+"/bin, -app-key, "+outside+"/secret, -state, "+outside+"/state, -repos, owner/name, -dsn, \"file:ref.db\"]")
	p, root := hostPathsInstance(t, body)
	mustWrite(t, filepath.Join(root, "signers"))
	// A root link to a file outside the tree is the operator's business.
	if err := os.Symlink(filepath.Join(outside, "bin"), filepath.Join(root, "bin")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("outside paths refused: %v", err)
	}
}

// The assistant's layout: its CLI lives in the tree under a read_only entry
// that no worker dir overlaps.
func TestHostProgramUnderReadOnlyAccepted(t *testing.T) {
	p, root := hostPathsInstance(t, "manager:\n  read_only: [tools]\nworkers:\n  - {name: w, dir: workers/w}\n"+supervisedTool("[ws/tools/bin]"))
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("program under read_only refused: %v", err)
	}
	// Named absolutely, and as an interpreter's script argument.
	body := "name: demo\nbackend: orbstack\ntree: ws\nmanager:\n  read_only: [tools]\n" + supervisedTool("[/usr/bin/ruby, "+root+"/ws/tools/bin]")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("script under read_only refused: %v", err)
	}
}

// A secret gets no read_only exception: the manager can read a read-only
// path.
func TestHostSecretUnderReadOnlyRefused(t *testing.T) {
	p, _ := hostPathsInstance(t, "manager:\n  read_only: [tools]\nbroker:\n  oauth_token_file: ws/tools/bin\n")
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.oauth_token_file", "still lets the manager read it")
}

// A program in the tree but under no read_only entry names the fix.
func TestHostProgramOutsideReadOnlyRefused(t *testing.T) {
	p, _ := hostPathsInstance(t, "manager:\n  read_only: [tools]\n"+supervisedTool("[ws/workers/w/bin]"))
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.tools[t] command", "cover it with manager.read_only")
}

// Validate already refuses a worker dir that overlaps a read_only entry;
// the host-path check refuses a program in a worker dir on its own too, in
// case that rule ever loosens.
func TestHostProgramInWorkerDirRefused(t *testing.T) {
	_, root := hostPathsInstance(t, "")
	a := &App{dir: root, Tree: filepath.Join(root, "ws"),
		Manager: Manager{ReadOnly: []string{"workers"}},
		Workers: []Worker{{Name: "w", Dir: "workers/w"}},
		Broker:  Broker{Tools: []Tool{{Name: "t", Command: []string{"ws/workers/w/bin"}, Backend: "127.0.0.1:3201", Operations: []Op{{Name: "read"}}}}},
	}
	testutil.WantErrContaining(t, a.checkHostPathsOutsideTree(), `worker "w"`, "read-write")
}

func TestToolHostPaths(t *testing.T) {
	type got struct {
		key, path string
		kind      hostPathKind
	}
	paths := func(cmd ...string) []got {
		var out []got
		for _, p := range toolHostPaths(Tool{Name: "t", Command: cmd}) {
			if p.tool != "t" {
				t.Errorf("%s: tool = %q, want t", p.key, p.tool)
			}
			out = append(out, got{p.key, p.path, p.kind})
		}
		return out
	}
	check := func(name string, have, want []got) {
		t.Helper()
		if len(have) != len(want) {
			t.Fatalf("%s: got %v, want %v", name, have, want)
		}
		for i := range want {
			if have[i] != want[i] {
				t.Errorf("%s: path %d = %+v, want %+v", name, i, have[i], want[i])
			}
		}
	}
	// The shipped tools' path flags in every spelling; -tree, -csv and -dsn
	// are consumed, not checked; other flags and arguments are not read.
	check("shipped flags", paths("lever-tool-github", "-tree", "/a/ws", "-app-key", "k.pem", "--state=/s",
		"-repos", "o/n", "-branch-prefix=agent", "--token-file", "/t", "-tree=/a/ws",
		"-csv", "ws/x.csv", "-dsn", "file:ws/x.db", "-key-file", "/k", "plain/path",
		// lever-tool-github's opt-in operation flags are not paths.
		"-ops", "push,pr_open,release", "-merge-methods", "squash", "-merge-checks", "ci/test",
		"-release-tag", `^v[0-9]+\.[0-9]+\.[0-9]+$`, "-text-max", "8000"), []got{
		{"broker.tools[t] -app-key", "k.pem", hostSecret},
		{"broker.tools[t] -state", "/s", hostSecret},
		{"broker.tools[t] -token-file", "/t", hostSecret},
	})
	// lever-tool-whisper: the program it runs, its models and its socket;
	// the port, model and max-seconds values are consumed, not paths.
	check("whisper flags", paths("lever-tool-whisper", "-tree", "/a/ws", "-server", "/w/whisper-server", "--models=/m",
		"-model", "x/y", "-whisper-port", "8448", "-dictate-socket", "/r/d.sock", "-max-seconds", "60", "-gpu=false"), []got{
		{"broker.tools[t] -server", "/w/whisper-server", hostProgramOutside},
		{"broker.tools[t] -models", "/m", hostPrivate},
		{"broker.tools[t] -dictate-socket", "/r/d.sock", hostPrivate},
	})
	// Whisper's flags are read only in lever-tool-whisper's command (after
	// an env prefix too); another tool's -server or -models is its own.
	check("whisper flags after env", paths("env", "LD_LIBRARY_PATH=/l", "/o/lever-tool-whisper", "-server", "/w/s", "-models=/m"), []got{
		{"broker.tools[t] command (after env)", "/o/lever-tool-whisper", hostProgram},
		{"broker.tools[t] -server", "/w/s", hostProgramOutside},
		{"broker.tools[t] -models", "/m", hostPrivate},
	})
	check("whisper names in another tool", paths("my-tool", "-server", "https://x", "-models", "ws/m",
		"-model", "-state", "/s"), []got{
		{"broker.tools[t] -state", "/s", hostSecret},
	})
	// A renamed copy that takes the dictation socket is checked as the
	// whisper tool.
	check("renamed whisper tool", paths("/o/my-whisper", "-server", "/w/s", "-dictate-socket", "ws/s"), []got{
		{"broker.tools[t] command", "/o/my-whisper", hostProgram},
		{"broker.tools[t] -server", "/w/s", hostProgramOutside},
		{"broker.tools[t] -dictate-socket", "ws/s", hostPrivate},
	})
	// env -S: flags inside the split string are read.
	check("env -S", paths("env", "-S", "my-tool -state /s"), []got{
		{"broker.tools[t] -state", "/s", hostSecret},
	})
	// A following flag is never a value: -model and -tree take none here.
	check("valueless flag before a path flag", paths("lever-tool-whisper", "-model", "-state", "/s", "-tree", "--app-key=/k"), []got{
		{"broker.tools[t] -state", "/s", hostSecret},
		{"broker.tools[t] -app-key", "/k", hostSecret},
	})
	// A path flag followed by a dash word: Go's flag package would take it
	// as the value, so it is checked as one too (and still read as a flag).
	check("path flag before a dash word", paths("my-tool", "-state", "-app-key", "/k"), []got{
		{"broker.tools[t] -state", "-app-key", hostSecret},
		{"broker.tools[t] -app-key", "/k", hostSecret},
	})
	check("command path", paths("/opt/x", "--key-file=/k"), []got{{"broker.tools[t] command", "/opt/x", hostProgram}})
	// An interpreter's first argument is the script it runs, unless a flag.
	check("interpreter script", paths("ruby", "/t/x.rb", "/t/y"), []got{{"broker.tools[t] script", "/t/x.rb", hostProgram}})
	// Leading flags are skipped to find the script.
	check("interpreter flag first", paths("python3", "-u", "/t/x.py"), []got{{"broker.tools[t] script", "/t/x.py", hostProgram}})
	check("flag with a value", paths("python3", "-W", "ignore", "/t/x.py", "/t/data"), []got{
		{"broker.tools[t] -W value", "ignore", hostProgram},
		{"broker.tools[t] script", "/t/x.py", hostProgram},
	})
	check("python -m pkg.mod", paths("python3", "-m", "pkg.mod"), []got{
		{"broker.tools[t] -m value", "pkg.mod", hostProgram},
		{"broker.tools[t] -m module", "pkg/mod", hostProgram},
	})
	check("python -m", paths("python3", "-m", "pkg", "/t/x"), []got{{"broker.tools[t] -m value", "pkg", hostProgram}})
	// Value flags the first table missed (node, deno, bun).
	check("node --env-file", paths("node", "--env-file", ".env", "--title", "t", "--inspect-port=9", "/t/x.js"), []got{
		{"broker.tools[t] --env-file value", ".env", hostProgram},
		{"broker.tools[t] --title value", "t", hostProgram},
		{"broker.tools[t] --inspect-port value", "9", hostProgram},
		{"broker.tools[t] script", "/t/x.js", hostProgram},
	})
	check("deno --config", paths("deno", "run", "--config", "/c.json", "--import-map", "/m.json", "/t/x.ts"), []got{
		{"broker.tools[t] --config value", "/c.json", hostProgram},
		{"broker.tools[t] --import-map value", "/m.json", hostProgram},
		{"broker.tools[t] script", "/t/x.ts", hostProgram},
	})
	check("bun --preload", paths("bun", "--preload", "/t/pre.ts", "--cwd", "/w", "/t/x.ts"), []got{
		{"broker.tools[t] --preload", "/t/pre.ts", hostProgram},
		{"broker.tools[t] --cwd value", "/w", hostProgram},
		{"broker.tools[t] script", "/t/x.ts", hostProgram},
	})
	// sh: option groups, +flags, -o values, -c in any "-" group, never glued.
	check("bash -euo pipefail -c", paths("bash", "-euo", "pipefail", "-c", "/t/x"), []got{
		{"broker.tools[t] -c code", "/t/x", hostProgram},
		{"broker.tools[t] -o value", "pipefail", hostProgram},
	})
	check("bash +e -c", paths("bash", "+e", "-c", "/t/x"), []got{{"broker.tools[t] -c code", "/t/x", hostProgram}})
	check("sh -ce", paths("sh", "-ce", "/t/x"), []got{{"broker.tools[t] -c code", "/t/x", hostProgram}})
	check("sh -c then options", paths("sh", "-c", "-e", "/t/x"), []got{{"broker.tools[t] -c code", "/t/x", hostProgram}})
	check("bash --rcfile glued", paths("bash", "--rcfile=/t/rc", "-i"), []got{{"broker.tools[t] --rcfile value", "/t/rc", hostProgram}})
	check("bash --rcfile spaced", paths("bash", "--rcfile", "/t/rc", "-i"), []got{{"broker.tools[t] --rcfile value", "/t/rc", hostProgram}})
	check("bash -o script", paths("bash", "-o", "errexit", "/t/s.sh"), []got{
		{"broker.tools[t] -o value", "errexit", hostProgram},
		{"broker.tools[t] script", "/t/s.sh", hostProgram},
	})
	// env -C: a relative path resolves against env's directory.
	check("env -C", paths("env", "-C", "/w", "python3", "x.py"), []got{{"broker.tools[t] script", "/w/x.py", hostProgram}})
	// An -S string that makes the command as long as the prefix, or longer,
	// still gets the program and its script checked.
	check("env -S program", paths("env", "-S/tree/evil a b c d"), []got{{"broker.tools[t] command (after env)", "/tree/evil", hostProgram}})
	check("env -S script", paths("env", "-S", "python3 /tree/x.py a b"), []got{{"broker.tools[t] script", "/tree/x.py", hostProgram}})
	check("env -- - program", paths("env", "--", "-", "/tree/evil", "x"), []got{{"broker.tools[t] command (after env)", "/tree/evil", hostProgram}})
	check("env --chdir= relative", paths("env", "--chdir=ws", "ruby", "x.rb"), []got{{"broker.tools[t] script", "ws/x.rb", hostProgram}})
	check("versioned", paths("python3.12", "/t/x.py"), []got{{"broker.tools[t] script", "/t/x.py", hostProgram}})
	check("versioned ruby", paths("/usr/bin/ruby3.3", "-Ilib/x", "-r", "/t/r.rb", "/t/x.rb"), []got{
		{"broker.tools[t] command", "/usr/bin/ruby3.3", hostProgram},
		{"broker.tools[t] -I", "lib/x", hostProgram},
		{"broker.tools[t] -r", "/t/r.rb", hostProgram},
		{"broker.tools[t] script", "/t/x.rb", hostProgram},
	})
	// -c counts only among the leading flags, combined groups included.
	check("script before -c", paths("bash", "/t/evil.sh", "-c", "x"), []got{{"broker.tools[t] script", "/t/evil.sh", hostProgram}})
	check("combined -ec", paths("bash", "-ec", "/abs/x.sh arg"), []got{{"broker.tools[t] -c code", "/abs/x.sh", hostProgram}})
	// Relative paths in -c resolve against the instance dir (the tool's cwd).
	check("relative in -c", paths("sh", "-c", "workspace/run.sh; echo 'done'"), []got{{"broker.tools[t] -c code", "workspace/run.sh", hostProgram}})
	check("sh -c", paths("bash", "-c", "PATH=/p:/q exec /t/x -I/l rel/y"), []got{
		{"broker.tools[t] -c code", "/p", hostProgram},
		{"broker.tools[t] -c code", "/q", hostProgram},
		{"broker.tools[t] -c code", "/t/x", hostProgram},
		{"broker.tools[t] -c code", "/l", hostProgram},
		{"broker.tools[t] -c code", "rel/y", hostProgram},
	})
	// env: its flags and assignments are skipped to find the real command.
	check("env", paths("/usr/bin/env", "-i", "A=b", "python3", "/t/x.py"), []got{
		{"broker.tools[t] command", "/usr/bin/env", hostProgram},
		{"broker.tools[t] script", "/t/x.py", hostProgram},
	})
	check("env -S", paths("env", "-S", "ruby -w", "/t/x.rb"), []got{{"broker.tools[t] script", "/t/x.rb", hostProgram}})
	check("env path", paths("env", "-u", "X", "/t/bin/tool", "-x"), []got{{"broker.tools[t] command (after env)", "/t/bin/tool", hostProgram}})
	check("deno run", paths("deno", "run", "--allow-read", "/t/x.ts"), []got{{"broker.tools[t] script", "/t/x.ts", hostProgram}})
	check("not an interpreter", paths("pythonic", "/t/x"), nil)
	if toolHostPaths(Tool{Name: "x", External: true}) != nil {
		t.Error("an external tool has no host paths")
	}
}

// Unknown flags and arguments are not checked: lever cannot tell an
// agent-editable data file (-db workspace/x.db) from a secret.
func TestHostPathUnknownArgumentsNotChecked(t *testing.T) {
	p, _ := hostPathsInstance(t, "manager: {}\n"+supervisedTool("[/usr/bin/true, -db, ws/secret, --key-file=ws/secret, ws/tools/bin]"))
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("an unknown argument was checked: %v", err)
	}
}

// Interpreter commands with leading flags are refused in the tree.
func TestHostPathInterpreterVariantsRefused(t *testing.T) {
	for _, cmd := range []string{
		"[bash, ws/tools/bin, -c, x]",
		"[python3, -u, ws/tools/bin]",
		"[bash, -ec, \"ROOT/ws/tools/bin\"]",
		"[sh, -c, \"ws/tools/bin --flag\"]",
		"[python3.12, ws/tools/bin]",
		"[/usr/bin/env, python3, ws/tools/bin]",
		"[bash, -euo, pipefail, -c, \"ROOT/ws/tools/bin\"]",
		"[bash, +e, -c, \"ROOT/ws/tools/bin\"]",
		"[sh, -ce, \"ROOT/ws/tools/bin\"]",
		"[env, -C, ws, python3, tools/bin]",
		"[python3, -m, ws.tools.bin]",
		"[env, -C, ws, python3, -m, tools.bin]",
		"[node, --env-file, x.env, ws/tools/bin]",
	} {
		p, root := hostPathsInstance(t, "")
		body := "name: demo\nbackend: orbstack\ntree: ws\nmanager: {}\n" + supervisedTool(strings.ReplaceAll(cmd, "ROOT", root))
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		testutil.WantErrContaining(t, err, "inside the mounted tree")
	}
}

// An interpreter's script under read_only is a program and allowed.
func TestHostPathInterpreterScriptUnderReadOnly(t *testing.T) {
	p, _ := hostPathsInstance(t, "manager:\n  read_only: [tools]\n"+supervisedTool("[python3, ws/tools/bin]"))
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("an interpreter's script under read_only refused: %v", err)
	}
}

// A path the check cannot inspect (a directory it may not search) fails
// closed, naming the key, the path and the error class.
func TestHostPathUnreadableRefused(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	mustWrite(t, filepath.Join(locked, "tok"))
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	p, _ := hostPathsInstance(t, "broker:\n  oauth_token_file: "+locked+"/tok\n")
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.oauth_token_file", "permission denied", locked, "cannot tell whether it lies in the mounted tree")
}

// ".." in a tool path is refused, because the kernel resolves it after
// links (ws/link/../tools/bin reads as under tools).
func TestHostPathDotDotRefused(t *testing.T) {
	p, root := hostPathsInstance(t, "manager:\n  read_only: [tools]\n"+supervisedTool("[ws/workers/../tools/bin]"))
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.tools[t] command", `"ws/workers/../tools/bin"`, `".." component`)
	body := "name: demo\nbackend: orbstack\ntree: ws\nmanager: {}\n" + supervisedTool("[/usr/bin/true, -token-file, "+root+"/../elsewhere/tok]")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.tools[t] -token-file", `".." component`)
}

// On a case-insensitive filesystem WS is the tree: the walk recognises the
// tree by identity, not by spelling.
func TestHostPathsRefusedThroughCaseAlias(t *testing.T) {
	p, root := hostPathsInstance(t, "broker:\n  oauth_token_file: WS/secret\n")
	if _, err := os.Stat(filepath.Join(root, "WS")); err != nil {
		t.Skip("case-sensitive filesystem")
	}
	_, err := LoadNoHostChecks(p)
	testutil.WantErrContaining(t, err, "broker.oauth_token_file", "inside the mounted tree")
}

// ToolsOnReadOnly names the tools whose in-tree program relies on a
// read_only entry, and only those.
func TestToolsOnReadOnly(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "bin")
	mustWrite(t, outside)
	body := "manager:\n  read_only: [tools]\nbroker:\n  api_key_file: key\n  tools:\n" +
		"    - {name: in, backend: 127.0.0.1:3201, operations: [{name: read}], command: [ws/tools/bin]}\n" +
		"    - {name: script, backend: 127.0.0.1:3202, operations: [{name: read}], command: [ruby, ws/tools/bin]}\n" +
		"    - {name: out, backend: 127.0.0.1:3203, operations: [{name: read}], command: [" + outside + "]}\n" +
		"    - {name: ext, external: true, gate: coarse, backend: 127.0.0.1:3204}\n"
	p, _ := hostPathsInstance(t, body)
	a, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.ToolsOnReadOnly()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{"in": {"tools"}, "script": {"tools"}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("ToolsOnReadOnly = %v, want %v", got, want)
	}
}

// A third-party tool may use generic flag names such as -server or -models:
// lever reads them only in lever-tool-whisper's command.
func TestNonWhisperToolGenericFlagsLoad(t *testing.T) {
	root := shortTemp(t)
	hostPathsTree(t, root)
	p := filepath.Join(root, "lever.yaml")
	body := "name: demo\nbackend: orbstack\ntree: ws\nmanager: {}\n" +
		supervisedTool("[/opt/x/my-tool, -server, \"https://x\", -models, "+root+"/ws/tools, -model, small]")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	a, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	if ws := a.WhisperTools(); len(ws) != 0 {
		t.Fatalf("a third-party tool read as whisper: %+v", ws)
	}
}

// A lever-tool-fizzy left behind by make install is refused at load, plain
// or behind env, so its unchecked path flags never run.
func TestRemovedFizzyToolRefused(t *testing.T) {
	for _, cmd := range []string{
		"[/home/u/.local/bin/lever-tool-fizzy, -fizzy, ROOT/ws/bin]",
		"[env, X=1, /opt/lever-tool-fizzy]",
	} {
		root := shortTemp(t)
		p := filepath.Join(root, "lever.yaml")
		hostPathsTree(t, root)
		body := "name: demo\nbackend: orbstack\ntree: ws\nmanager: {}\n" + strings.ReplaceAll(supervisedTool(cmd), "ROOT", root)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := LoadNoHostChecks(p)
		testutil.WantErrContaining(t, err, "broker.tools[t]", "lever-tool-fizzy", "no longer ships")
	}
}
