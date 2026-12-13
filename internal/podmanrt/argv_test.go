package podmanrt

import (
	"slices"
	"strings"
	"testing"
)

const (
	testInstance = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testTree     = "/mnt/tree"
)

func testConfig(t *testing.T) Config {
	t.Helper()
	return Config{
		Store:      testStore(t),
		InstanceID: testInstance,
		Project:    "proj",
		Tree:       testTree,
		UID:        "501",
		GuestHome:  "/home/lever",
	}
}

func argvRecord() Record {
	r := testRecord("worker")
	r.Env = map[string]string{
		"LEVER_BOOTSTRAP": "/run/lever/bootstrap.json",
		"LEVER_START":     "/run/lever/start.json",
		"LEVER_LLM_AUTH":  "api-key",
		"CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS": "1",
	}
	r.Mounts = []Mount{{Source: "/run/user/501/lever/tickets/worker", Target: "/run/lever", ReadOnly: true}}
	return r
}

func head(rec Record) []string {
	return []string{"create",
		"--name", "proj--worker",
		"--label", "lever.instance=" + testInstance,
		"--label", "lever.agent=worker",
		"--label", "lever.record=" + rec.ID,
		"--label", "lever.start=" + rec.StartID,
		"--pull=never",
		"--userns=keep-id:uid=1000,gid=1000",
		"--user", "1000:1000",
		"--workdir", "/workspace",
		"--entrypoint", "/usr/local/bin/lever-agent",
		"--stop-signal", "SIGTERM", "--stop-timeout", "20",
	}
}

func envFlags(auth, skip string) []string {
	return []string{
		"--env", "HOME=/home/scion", "--env", "USER=scion", "--env", "LOGNAME=scion",
		"--env", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/usr/local/go/bin",
		"--env", "LEVER_BOOTSTRAP=/run/lever/bootstrap.json",
		"--env", "LEVER_START=/run/lever/start.json",
		"--env", "LEVER_LLM_AUTH=" + auth,
		"--env", "CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS=" + skip,
	}
}

var fixedMounts = []string{
	"--mount", "type=bind,src=/mnt/tree/workers/worker,dst=/workspace",
	"--mount", "type=bind,src=/home/lever/.lever/agents/proj/worker/home,dst=/home/scion",
	"--mount", "type=bind,src=/run/user/501/lever/tickets/worker,dst=/run/lever,ro",
}

func join(parts ...[]string) []string { return slices.Concat(parts...) }

func TestRunArgvGolden(t *testing.T) {
	c := testConfig(t)
	ws := "/mnt/tree/workers/worker"

	apiKey := argvRecord()
	sub := argvRecord()
	sub.LLMAuth = LLMAuthSubscription
	sub.Env["LEVER_LLM_AUTH"] = LLMAuthSubscription
	sub.Env["CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS"] = "0"
	limited := argvRecord()
	limited.MemoryBytes = 4 << 30
	limited.CPUs = "500m"
	shared := argvRecord()
	shared.CPUs = "0"
	shared.Mounts = append(shared.Mounts,
		Mount{Source: "/mnt/tree/shared/docs", Target: "/shared/docs", ReadOnly: true},
		Mount{Source: "/mnt/tree/shared/out", Target: "/shared/out"})

	for _, tc := range []struct {
		name    string
		rec     Record
		envPath string
		want    []string
	}{
		{"api-key", apiKey, "", join(head(apiKey), []string{"--cpus", "2"}, envFlags("api-key", "1"),
			fixedMounts, []string{"--", "lever.local/agent:1", "init"})},
		{"subscription", sub, "/run/user/501/lever/env/worker.env", join(head(sub), []string{"--cpus", "2"},
			envFlags("subscription", "0"), []string{"--env-file", "/run/user/501/lever/env/worker.env"},
			fixedMounts, []string{"--", "lever.local/agent:1", "init"})},
		{"limits", limited, "", join(head(limited), []string{"--memory", "4294967296", "--cpus", "0.5"},
			envFlags("api-key", "1"), fixedMounts, []string{"--", "lever.local/agent:1", "init"})},
		{"shared, no cpu limit", shared, "", join(head(shared), envFlags("api-key", "1"), fixedMounts,
			[]string{"--mount", "type=bind,src=/mnt/tree/shared/docs,dst=/shared/docs,ro",
				"--mount", "type=bind,src=/mnt/tree/shared/out,dst=/shared/out"},
			[]string{"--", "lever.local/agent:1", "init"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := runArgv(c, tc.rec, ws, tc.envPath)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("argv:\n got %q\nwant %q", got, tc.want)
			}
			assertNoForbiddenFlags(t, got)
		})
	}
}

// assertNoForbiddenFlags scans every element: no terminal, no stdin, no
// host or other network, no privilege.
func assertNoForbiddenFlags(t *testing.T, argv []string) {
	t.Helper()
	for _, a := range argv {
		for _, bad := range []string{"--network", "--net", "-t", "-i", "--tty", "--interactive", "--privileged", "--cap-add", "--device", "-v", "--volume"} {
			if a == bad || strings.HasPrefix(a, bad+"=") {
				t.Fatalf("argv holds %q: %q", a, argv)
			}
		}
	}
	if i := slices.Index(argv, "--"); i != len(argv)-3 {
		t.Fatalf("image is not after --: %q", argv)
	}
}

func TestRunArgvRefusesBadPaths(t *testing.T) {
	c := testConfig(t)
	ws := "/mnt/tree/workers/worker"
	bad := []string{"/a,b", "/a:b", "/a\nb", "relative", "/a/../b", "/a/", ""}
	for _, p := range bad {
		if _, err := runArgv(c, argvRecord(), p, ""); err == nil {
			t.Errorf("workspace %q accepted", p)
		}
		for _, m := range []Mount{{Source: p, Target: "/shared/x"}, {Source: "/mnt/tree/x", Target: p}} {
			rec := argvRecord()
			rec.Mounts = append(rec.Mounts, m)
			if _, err := runArgv(c, rec, ws, ""); err == nil {
				t.Errorf("mount %+v accepted", m)
			}
		}
		c2 := c
		c2.GuestHome = p
		if _, err := runArgv(c2, argvRecord(), ws, ""); err == nil {
			t.Errorf("guest home %q accepted", p)
		}
	}
}

func TestRunArgvRefusals(t *testing.T) {
	c := testConfig(t)
	ws := "/mnt/tree/workers/worker"
	for name, mut := range map[string]func(*Record, *Config, *string, *string){
		"workspace outside tree":   func(_ *Record, _ *Config, w, _ *string) { *w = "/mnt/other" },
		"tree prefix trick":        func(_ *Record, _ *Config, w, _ *string) { *w = "/mnt/tree2/x" },
		"image looks like a flag":  func(r *Record, _ *Config, _, _ *string) { r.Image = "--privileged" },
		"image with space":         func(r *Record, _ *Config, _, _ *string) { r.Image = "a b" },
		"no start id":              func(r *Record, _ *Config, _, _ *string) { r.StartID = "" },
		"bad name":                 func(r *Record, _ *Config, _, _ *string) { r.Name = "--x" },
		"env file in api-key mode": func(_ *Record, _ *Config, _, e *string) { *e = "/run/user/501/lever/env/worker.env" },
		"subscription without env file": func(r *Record, _ *Config, _, _ *string) {
			r.LLMAuth = LLMAuthSubscription
			r.Env["LEVER_LLM_AUTH"] = LLMAuthSubscription
		},
		"subscription with another agent's env file": func(r *Record, _ *Config, _, e *string) {
			r.LLMAuth = LLMAuthSubscription
			r.Env["LEVER_LLM_AUTH"] = LLMAuthSubscription
			*e = "/run/user/501/lever/env/other.env"
		},
		"unknown env":       func(r *Record, _ *Config, _, _ *string) { r.Env["LD_PRELOAD"] = "/x.so" },
		"env auth mismatch": func(r *Record, _ *Config, _, _ *string) { r.Env["LEVER_LLM_AUTH"] = "subscription" },
		"env start path":    func(r *Record, _ *Config, _, _ *string) { r.Env["LEVER_START"] = "/tmp/x" },
		"env skip value": func(r *Record, _ *Config, _, _ *string) {
			r.Env["CLAUDE_CODE_EVEN_MORE_DANGEROUSLY_SKIP_PERMISSIONS"] = "yes"
		},
		"negative memory":      func(r *Record, _ *Config, _, _ *string) { r.MemoryBytes = -1 },
		"bad cpus":             func(r *Record, _ *Config, _, _ *string) { r.CPUs = "--cpus=99" },
		"start dir writable":   func(r *Record, _ *Config, _, _ *string) { r.Mounts[0].ReadOnly = false },
		"start dir of another": func(r *Record, _ *Config, _, _ *string) { r.Mounts[0].Source = "/run/user/501/lever/tickets/other" },
		"mount over workspace": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/x", Target: "/workspace/x"})
		},
		"mount above home": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/x", Target: "/home"})
		},
		"mount at root": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/x", Target: "/"})
		},
		"two mounts at one target": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/x", Target: "/s"}, Mount{Source: "/mnt/tree/y", Target: "/s"})
		},
		"another agent's home": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/home/lever/.lever/agents/proj/other/home", Target: "/s"})
		},
		"the env directory": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/run/user/501/lever/env", Target: "/s"})
		},
		"a parent of the homes": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/home/lever", Target: "/s"})
		},
		// Extra sources are an allowlist: strictly below the tree.
		"a source outside the tree": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/etc", Target: "/s"})
		},
		"a source beside the tree": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/treex/a", Target: "/s"})
		},
		"the whole tree": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree", Target: "/s"})
		},
		// The tree's .scion, case-folded (a case-insensitive host share).
		"the tree's .scion": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/.scion", Target: "/s", ReadOnly: true})
		},
		"inside the tree's .scion": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/.scion/templates", Target: "/s"})
		},
		"the tree's .SCION": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/.SCION/x", Target: "/s"})
		},
		"the tree's .ſcion": func(r *Record, _ *Config, _, _ *string) {
			r.Mounts = append(r.Mounts, Mount{Source: "/mnt/tree/.ſcion", Target: "/s"})
		},
		"home inside the tree": func(_ *Record, c *Config, _, _ *string) { c.GuestHome = "/mnt/tree/home" },
		"bad instance id":      func(_ *Record, c *Config, _, _ *string) { c.InstanceID = "--privileged" },
		"bad project":          func(_ *Record, c *Config, _, _ *string) { c.Project = "-p" },
	} {
		t.Run(name, func(t *testing.T) {
			rec, cfg, w, e := argvRecord(), c, ws, ""
			mut(&rec, &cfg, &w, &e)
			if got, err := runArgv(cfg, rec, w, e); err == nil {
				t.Fatalf("accepted: %q", got)
			}
		})
	}
}

func TestCPUsFlag(t *testing.T) {
	for in, want := range map[string]string{
		"": "2", "500m": "0.5", "1500m": "1.5", "1000m": "1", "250m": "0.25", "1.5": "1.5", "2": "2",
		"0": "", "0.0": "", "0m": "",
	} {
		got, err := cpusFlag(in)
		if err != nil || got != want {
			t.Errorf("cpusFlag(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"-1", "1.5.2", "abc", "1e3", "m", " 1", "1,5", "--cpus"} {
		if got, err := cpusFlag(in); err == nil {
			t.Errorf("cpusFlag(%q) = %q, accepted", in, got)
		}
	}
}

func TestPSArgv(t *testing.T) {
	want := []string{"ps", "-a", "--no-trunc", "--filter", "label=lever.instance=" + testInstance, "--format", "json"}
	if got := psArgv(testInstance); !slices.Equal(got, want) {
		t.Fatalf("psArgv = %q", got)
	}
}
