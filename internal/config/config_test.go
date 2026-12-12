package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/hubauth"
	"github.com/stevegeek/lever/internal/testutil"
)

// writeConfig defaults a body that says nothing about broker:/llm_auth to
// subscription: the api-key default needs a broker.api_key_file these
// minimal fixtures don't provide.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	if !strings.Contains(body, "llm_auth") && !strings.Contains(body, "broker:") {
		body += "broker:\n  llm_auth: subscription\n"
	}
	p := filepath.Join(t.TempDir(), "lever.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadValid(t *testing.T) {
	p := writeConfig(t, `name: demo
backend: orbstack
tree: ./tree
manager:
  image: lever.local/lever-claude:latest
  allow_ports: [3305]
workers:
  - name: appa
    dir: workers/appa
`)
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if app.Name != "demo" || app.Backend != "orbstack" {
		t.Fatalf("app=%+v", app)
	}
	if len(app.Workers) != 1 || app.Workers[0].Name != "appa" {
		t.Fatalf("workers=%+v", app.Workers)
	}
	if app.Manager.Image == "" || len(app.Manager.AllowPorts) != 1 {
		t.Fatalf("manager=%+v", app.Manager)
	}
	if !filepath.IsAbs(app.Tree) {
		t.Fatalf("tree not absolute: %q", app.Tree)
	}
}

func TestScionSourceResolved(t *testing.T) {
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  source: relative/scion\n")
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := filepath.Join(filepath.Dir(p), "relative", "scion")
	if app.Scion.Source != want {
		t.Fatalf("relative scion source: want %q got %q", want, app.Scion.Source)
	}
	if !filepath.IsAbs(app.Scion.Source) {
		t.Fatalf("scion source not absolute: %q", app.Scion.Source)
	}

	p = writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  source: /abs/scion-src\n")
	app, err = LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if app.Scion.Source != "/abs/scion-src" {
		t.Fatalf("absolute scion source: want /abs/scion-src got %q", app.Scion.Source)
	}

	p = writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n")
	app, err = LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if app.Scion.Source != "" {
		t.Fatalf("empty scion source: want \"\" got %q", app.Scion.Source)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialFileResolved(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "lever.yaml")
	mustWriteFile(t, cfg, "name: a\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\nmanager:\n  credential_file: secrets/tok\n")
	app, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "secrets/tok"); app.Manager.CredentialFile != want {
		t.Fatalf("CredentialFile = %q, want %q", app.Manager.CredentialFile, want)
	}

	home, _ := os.UserHomeDir()
	cfg2 := filepath.Join(dir, "l2.yaml")
	mustWriteFile(t, cfg2, "name: a\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\nmanager:\n  credential_file: ~/.scion/oauth-token\n")
	app2, err := Load(cfg2)
	if err != nil {
		t.Fatal(err)
	}
	if app2.Manager.CredentialFile != filepath.Join(home, ".scion/oauth-token") {
		t.Fatalf("CredentialFile ~ expand = %q", app2.Manager.CredentialFile)
	}

	cfg3 := filepath.Join(dir, "l3.yaml")
	mustWriteFile(t, cfg3, "name: a\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\n")
	app3, _ := Load(cfg3)
	if app3.Manager.CredentialFile != "" {
		t.Fatalf("empty CredentialFile = %q", app3.Manager.CredentialFile)
	}
}

// TestAPIKeyFileResolvedAgainstConfigDir: a relative broker.api_key_file is
// resolved against the config's directory like credential_file, so a config
// loaded from another cwd (`lever broker serve`) still finds the key.
func TestAPIKeyFileResolvedAgainstConfigDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "secrets", "api-key")
	if err := os.WriteFile(key, []byte("sk-test"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "lever.yaml")
	mustWriteFile(t, cfg, "name: a\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: api-key\n  api_key_file: secrets/api-key\nmanager: {}\n")
	app, err := Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if app.Broker.APIKeyFile != key {
		t.Fatalf("APIKeyFile = %q, want %q", app.Broker.APIKeyFile, key)
	}
}

func TestValidateRejectsUnknownBackend(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: vmware\ntree: ./tree\nmanager: {}\n", msgUnknownBackend)
}

// A backend lever cannot run must be rejected at config load, naming the
// valid set.
func TestConfigRejectsUnknownBackend(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: linux-docker\ntree: ./tree\nmanager: {}\n", msgUnknownBackend, "orbstack")
}

func TestValidateRequiresBackend(t *testing.T) {
	rejectNoHost(t, "name: x\ntree: ./tree\nmanager: {}\n", "backend is required")
}

func TestValidateRejectsWorkerMissingNameOrDir(t *testing.T) {
	cases := map[string]string{
		"missing name": "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nworkers:\n  - dir: workers/a\n",
		"missing dir":  "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nworkers:\n  - name: a\n",
	}
	for label, yaml := range cases {
		t.Run(label, func(t *testing.T) {
			rejectNoHost(t, yaml, "worker needs name + dir")
		})
	}
}

func TestValidateRejectsWorkerOutsideTree(t *testing.T) {
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nworkers:\n  - name: bad\n    dir: ../escape\n")
	if _, err := LoadNoHostChecks(p); err == nil {
		t.Fatal("expected error for worker dir outside tree")
	}
}

// A worker with dir "." would mount the whole tree and share the manager's
// mount root.
func TestValidateRejectsWorkerDirDot(t *testing.T) {
	for _, dir := range []string{".", "./"} {
		t.Run(dir, func(t *testing.T) {
			rejectNoHost(t, "name: x\nbackend: orbstack\ntree: ./tree\nbroker:\n  llm_auth: subscription\nmanager: {}\nworkers:\n  - name: bad\n    dir: "+dir+"\n",
				"collides with the manager's mount root")
		})
	}
	// A normal subdir must still pass.
	ok := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nbroker:\n  llm_auth: subscription\nmanager: {}\nworkers:\n  - name: good\n    dir: workers/good\n")
	if _, err := LoadNoHostChecks(ok); err != nil {
		t.Fatalf("a normal worker dir (workers/good) must pass, got %v", err)
	}
}

func TestValidateRejectsGitTree(t *testing.T) {
	tree := t.TempDir()
	if err := os.Mkdir(filepath.Join(tree, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := &App{Name: "demo", Backend: "orbstack", Tree: tree}
	a.Broker.LLMAuth = "subscription"
	if err := a.checkNonGitTree(); err == nil {
		t.Fatalf("expected rejection: tree is itself a git repo")
	}
}

func TestValidateRejectsScionSourceAndVersionTogether(t *testing.T) {
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  source: ./scion-src\n  version: abc123\n")
	if _, err := LoadNoHostChecks(p); err == nil {
		t.Fatal("expected error: scion.source and scion.version are mutually exclusive")
	}
}

func TestScionAgentRoleValidation(t *testing.T) {
	// A typo must fail at load, not as an opaque `scion start` error at
	// bring-up, where an unknown --role value surfaces from deep in the hub.
	bad := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  version: abc123\n  agent_role: baselien\n")
	if _, err := LoadNoHostChecks(bad); err == nil {
		t.Fatal("expected error: unknown scion.agent_role")
	}
	for _, role := range []string{"baseline", "none", "readonly", "full"} {
		p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  version: abc123\n  agent_role: "+role+"\n")
		if _, err := LoadNoHostChecks(p); err != nil {
			t.Errorf("agent_role %q must load: %v", role, err)
		}
	}
}

func TestScionAgentRoleDefaultsToUnset(t *testing.T) {
	// Unset is the default on purpose: lever picks the role only when the
	// installed scion has --role.
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  version: abc123\n")
	a, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	if a.Scion.AgentRole != "" {
		t.Errorf("scion.agent_role = %q, want empty (flag omitted)", a.Scion.AgentRole)
	}
}

func TestDefaultLLMAuthIsAPIKey(t *testing.T) {
	a := &App{}
	if got := a.EffectiveManagerLLMAuth(); got != LLMAuthAPIKey {
		t.Fatalf("default llm_auth = %q, want api-key (secure default)", got)
	}
}

// Broker ports default to fixed constants, so apply and the spawned `broker
// serve` agree; an explicit value still wins.
func TestBrokerPortsDefaultWhenUnset(t *testing.T) {
	a := &App{}
	if got := a.EffectiveJailPort(); got != DefaultBrokerJailPort {
		t.Fatalf("EffectiveJailPort default = %d, want %d", got, DefaultBrokerJailPort)
	}
	if got := a.EffectiveAdminPort(); got != DefaultBrokerAdminPort {
		t.Fatalf("EffectiveAdminPort default = %d, want %d", got, DefaultBrokerAdminPort)
	}
	a2 := &App{Broker: Broker{JailPort: 9001, AdminPort: 9002}}
	if a2.EffectiveJailPort() != 9001 || a2.EffectiveAdminPort() != 9002 {
		t.Fatalf("explicit ports not honoured: jail=%d admin=%d", a2.EffectiveJailPort(), a2.EffectiveAdminPort())
	}
	if DefaultBrokerJailPort == DefaultBrokerAdminPort {
		t.Fatal("jail and admin default ports must differ")
	}
}

// The api-key default must demand a broker.api_key_file — a minimal config that
// opts into neither subscription nor a key must fail closed.
func TestAPIKeyDefaultRequiresAPIKeyFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, CanonicalName)
	mustWriteFile(t, p, "name: demo\nbackend: orbstack\ntree: ws\nmanager: {}\n")
	if _, err := Load(p); err == nil {
		t.Fatal("api-key default must require broker.api_key_file")
	}
}

// broker.oauth_token_file stands in for api_key_file: exactly one of them for
// api-key agents, and neither for subscription agents.
func TestOAuthTokenFile(t *testing.T) {
	base := "name: demo\nbackend: orbstack\ntree: ws\nmanager: {}\nbroker:\n"
	ok, err := LoadNoHostChecks(writeConfig(t, base+"  oauth_token_file: /secrets/oauth\n"))
	if err != nil || ok.Broker.OAuthTokenFile != "/secrets/oauth" {
		t.Fatalf("%v %+v", err, ok)
	}
	for body, want := range map[string]string{
		"  oauth_token_file: /secrets/oauth\n  api_key_file: /secrets/key\n": "not both",
		"  oauth_token_file: /secrets/oauth\n  llm_auth: subscription\n":     "for api-key agents",
	} {
		rejectNoHost(t, base+body, want)
	}
}

// egress: closed requires a uniformly api-key instance.
func TestEgressClosedRejectsSubscription(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, CanonicalName)
	mustWriteFile(t, p, "name: demo\nbackend: orbstack\negress: closed\ntree: ws\nbroker:\n  llm_auth: subscription\nmanager: {}\n")
	if _, err := Load(p); err == nil {
		t.Fatal("egress: closed with a subscription agent must be rejected")
	}
}

func TestRejectsInvalidEgress(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, CanonicalName)
	mustWriteFile(t, p, "name: demo\nbackend: orbstack\negress: maybe\ntree: ws\nbroker:\n  llm_auth: subscription\nmanager: {}\n")
	if _, err := Load(p); err == nil {
		t.Fatal("invalid egress value must be rejected")
	}
}

// api-key + egress: closed + a 0600 api_key_file is the fully-locked-down posture.
func TestAPIKeyEgressClosedLoads(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "console.key")
	mustWriteFile(t, key, "sk-ant-fake")
	if err := os.Chmod(key, 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, CanonicalName)
	mustWriteFile(t, p, "name: demo\nbackend: orbstack\negress: closed\ntree: ws\nbroker:\n  llm_auth: api-key\n  api_key_file: "+key+"\nmanager: {}\n")
	if _, err := Load(p); err != nil {
		t.Fatalf("api-key + egress: closed + api_key_file must load: %v", err)
	}
}

func TestWorkerImageFallsBackToManagerImage(t *testing.T) {
	app := &App{
		Manager: Manager{Image: "lever.local/lever-claude:latest"},
		Workers: []Worker{
			{Name: "plain", Dir: "workers/plain"},
			{Name: "custom", Dir: "workers/custom", Image: "lever.local/lever-rust:latest"},
		},
	}
	g0, _ := app.WorkerByName("plain")
	if got := app.WorkerImage(g0); got != "lever.local/lever-claude:latest" {
		t.Fatalf("plain worker image = %q, want manager image", got)
	}
	g1, _ := app.WorkerByName("custom")
	if got := app.WorkerImage(g1); got != "lever.local/lever-rust:latest" {
		t.Fatalf("custom worker image = %q, want override", got)
	}
	if _, ok := app.WorkerByName("missing"); ok {
		t.Fatal("WorkerByName(missing) should be false")
	}
}

// The model is passed through verbatim. Unset must stay "" all the way down,
// because "" is what makes Start omit --model.
func TestWorkerModelFallsBackToManagerModel(t *testing.T) {
	app := &App{
		Manager: Manager{Model: "claude-opus-5"},
		Workers: []Worker{
			{Name: "plain", Dir: "workers/plain"},
			{Name: "custom", Dir: "workers/custom", Model: "small"},
		},
	}
	if got := app.ManagerModel(); got != "claude-opus-5" {
		t.Fatalf("ManagerModel = %q, want claude-opus-5", got)
	}
	plain, _ := app.WorkerByName("plain")
	if got := app.WorkerModel(plain); got != "claude-opus-5" {
		t.Fatalf("plain worker model = %q, want the manager model", got)
	}
	custom, _ := app.WorkerByName("custom")
	if got := app.WorkerModel(custom); got != "small" {
		t.Fatalf("custom worker model = %q, want the override", got)
	}
}

func TestModelUnsetResolvesEmpty(t *testing.T) {
	app := &App{Workers: []Worker{{Name: "plain", Dir: "workers/plain"}}}
	if got := app.ManagerModel(); got != "" {
		t.Fatalf("ManagerModel with no model: = %q, want \"\" (no --model, scion decides)", got)
	}
	plain, _ := app.WorkerByName("plain")
	if got := app.WorkerModel(plain); got != "" {
		t.Fatalf("WorkerModel with no model: anywhere = %q, want \"\"", got)
	}
}

func TestLoadParsesModel(t *testing.T) {
	p := writeConfig(t, `name: demo
backend: orbstack
tree: ./tree
manager:
  model: claude-opus-5
workers:
  - name: appa
    dir: workers/appa
    model: xl
`)
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if app.Manager.Model != "claude-opus-5" {
		t.Fatalf("manager model = %q", app.Manager.Model)
	}
	if app.Workers[0].Model != "xl" {
		t.Fatalf("worker model = %q", app.Workers[0].Model)
	}
}

func TestArchImage(t *testing.T) {
	for _, c := range []struct{ ref, arch, want string }{
		{"lever.local/lever-claude", "arm64", "lever.local/lever-claude:arm64"}, // tagless local name → arch tag
		{"lever.local/lever-claude", "amd64", "lever.local/lever-claude:amd64"},
		{"img", "amd64", "img:amd64"},                                                   // bare name
		{"lever.local/lever-claude:latest", "amd64", "lever.local/lever-claude:latest"}, // explicit tag → untouched
		{"img:v3", "arm64", "img:v3"},
		{"host:5000/img", "arm64", "host:5000/img:arm64"},       // registry port is NOT a tag → append
		{"host:5000/img:v2", "arm64", "host:5000/img:v2"},       // registry port + real tag → untouched
		{"img@sha256:deadbeef", "arm64", "img@sha256:deadbeef"}, // digest-pinned → untouched
		{"", "arm64", ""}, // empty → empty
	} {
		if got := archImage(c.ref, c.arch); got != c.want {
			t.Errorf("archImage(%q,%q) = %q, want %q", c.ref, c.arch, got, c.want)
		}
	}
}

func TestManagerAndWorkerImageResolveArch(t *testing.T) {
	save := imageArch
	imageArch = "arm64"
	defer func() { imageArch = save }()

	app := &App{
		Manager: Manager{Image: "lever.local/lever-claude"}, // tagless → arch-resolved
		Workers: []Worker{
			{Name: "plain", Dir: "workers/plain"},                                  // inherits manager
			{Name: "tagged", Dir: "workers/tagged", Image: "lever.local/x:latest"}, // explicit tag kept
			{Name: "bare", Dir: "workers/bare", Image: "lever.local/y"},            // tagless → arch-resolved
		},
	}
	if got := app.ManagerImage(); got != "lever.local/lever-claude:arm64" {
		t.Errorf("ManagerImage = %q, want lever.local/lever-claude:arm64", got)
	}
	plain, _ := app.WorkerByName("plain")
	if got := app.WorkerImage(plain); got != "lever.local/lever-claude:arm64" {
		t.Errorf("plain worker inherits arch-resolved manager image, got %q", got)
	}
	tagged, _ := app.WorkerByName("tagged")
	if got := app.WorkerImage(tagged); got != "lever.local/x:latest" {
		t.Errorf("explicitly-tagged worker image must be kept, got %q", got)
	}
	bare, _ := app.WorkerByName("bare")
	if got := app.WorkerImage(bare); got != "lever.local/y:arm64" {
		t.Errorf("tagless worker image should arch-resolve, got %q", got)
	}
}

func TestLoadParsesWorkerImage(t *testing.T) {
	p := writeConfig(t, `name: demo
backend: orbstack
tree: ./tree
manager:
  image: lever.local/lever-claude:latest
workers:
  - name: appa
    dir: workers/appa
    image: lever.local/lever-rust:latest
`)
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if app.Workers[0].Image != "lever.local/lever-rust:latest" {
		t.Fatalf("worker image = %q", app.Workers[0].Image)
	}
}

func TestLoadConfinesTree(t *testing.T) {
	base := "name: demo\nbackend: orbstack\nbroker:\n  llm_auth: subscription\nmanager: {}\n"
	for _, bad := range []string{".", "/abs/tree", "../escape", ""} {
		body := base
		if bad != "" {
			body += "tree: " + bad + "\n"
		}
		dir := t.TempDir()
		p := filepath.Join(dir, CanonicalName)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err == nil {
			t.Fatalf("tree %q should be rejected", bad)
		}
	}
	dir := t.TempDir()
	p := filepath.Join(dir, CanonicalName)
	if err := os.WriteFile(p, []byte(base+"tree: workspace\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	wantDir, _ := filepath.Abs(filepath.Join(dir, "workspace"))
	if app.Tree != wantDir {
		t.Fatalf("tree = %q, want %q", app.Tree, wantDir)
	}
}

func TestValidateRejectsBadNameImagePrompt(t *testing.T) {
	cases := map[string]string{
		"bad name":         "name: Bad_Name\nbackend: orbstack\ntree: ws\nmanager: {}\n",
		"bad image":        "name: demo\nbackend: orbstack\ntree: ws\nmanager:\n  image: \"bad image;rm\"\n",
		"prompt traversal": "name: demo\nbackend: orbstack\ntree: ws\nmanager:\n  prompt_file: ../../etc/shadow\n",
		"bad worker name":  "name: demo\nbackend: orbstack\ntree: ws\nworkers:\n  - name: Bad\n    dir: workers/x\n",
	}
	for label, body := range cases {
		p := writeConfig(t, body)
		if _, err := LoadNoHostChecks(p); err == nil {
			t.Fatalf("%s should be rejected", label)
		}
	}
}

// A worker named the same as the manager identity would enrol with the manager's
// CN and gain full manager messaging authority — config validation must reject
// this as a CN-collision escalation.
func TestValidateRejectsWorkerNameCollidingWithManagerIdentity(t *testing.T) {
	cases := []struct {
		label  string
		config string
	}{
		{
			label:  "worker named manager (default manager identity)",
			config: "name: demo\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\nmanager: {}\nworkers:\n  - name: manager\n    dir: workers/manager\n",
		},
		{
			label:  "worker named with custom manager identity",
			config: "name: demo\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\n  manager_identity: custom-mgr\nmanager: {}\nworkers:\n  - name: custom-mgr\n    dir: workers/worker1\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			rejectNoHost(t, tc.config, "collides with the manager identity")
		})
	}
}

// A worker named like the app would share the manager's scion agent slug, so
// messages to it would route to the manager.
func TestValidateRejectsWorkerNameCollidingWithAppName(t *testing.T) {
	rejectNoHost(t, "name: demo\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\nmanager: {}\nworkers:\n  - name: demo\n    dir: workers/demo\n", "collides with the manager agent")
}

// The egress allowlist is the only thing isolating the unauthenticated admin
// API from the guest, so manager.allow_ports must not list the admin port.
func TestManagerAllowPortsRejectsExplicitAdminPort(t *testing.T) {
	rejectNoHost(t, "name: demo\nbackend: orbstack\ntree: ws\nbroker:\n  llm_auth: subscription\n  admin_port: 9444\nmanager:\n  allow_ports: [9444]\n", "allow_ports", "admin")
}

func TestManagerAllowPortsRejectsDefaultAdminPortWhenUnset(t *testing.T) {
	// broker.admin_port is unset: the rejection must use the effective port.
	p := writeConfig(t, fmt.Sprintf("name: demo\nbackend: orbstack\ntree: ws\nmanager:\n  allow_ports: [%d]\n", DefaultBrokerAdminPort))
	if _, err := LoadNoHostChecks(p); err == nil {
		t.Fatal("manager.allow_ports containing the DEFAULT broker admin port must be rejected")
	}
}

func TestManagerAllowPortsAcceptsOrdinaryPorts(t *testing.T) {
	p := writeConfig(t, "name: demo\nbackend: orbstack\ntree: ws\nmanager:\n  allow_ports: [3305]\n")
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("an ordinary allow_ports entry should load fine: %v", err)
	}
}

func TestManagerPromptPathIsRootRelative(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, CanonicalName)
	body := "name: demo\nbackend: orbstack\ntree: workspace\nbroker:\n  llm_auth: subscription\nmanager:\n  prompt_file: boot.md\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want, _ := filepath.Abs(filepath.Join(dir, "boot.md")) // root, NOT under workspace/
	if app.ManagerPromptPath() != want {
		t.Fatalf("prompt path = %q, want %q (root-relative, outside the mount)", app.ManagerPromptPath(), want)
	}
}

func TestOperatorAllowedSignersPathIsRootRelative(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, CanonicalName)
	body := "name: demo\nbackend: orbstack\ntree: workspace\nbroker:\n  llm_auth: subscription\noperator:\n  allowed_signers: keys/allowed_signers\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	app, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want, _ := filepath.Abs(filepath.Join(dir, "keys", "allowed_signers")) // root, NOT under workspace/
	if app.OperatorAllowedSignersPath() != want {
		t.Fatalf("allowed_signers path = %q, want %q (root-relative, outside the mount)", app.OperatorAllowedSignersPath(), want)
	}
}

func TestOperatorAllowedSignersPathEmptyWhenUnset(t *testing.T) {
	app := &App{dir: "/some/root"}
	if got := app.OperatorAllowedSignersPath(); got != "" {
		t.Fatalf("allowed_signers path = %q, want \"\" when unset", got)
	}
}

func TestSecurityImagePolicy(t *testing.T) {
	mk := func(sec, img string) string {
		return "name: demo\nbackend: orbstack\ntree: ws\n" + sec + "manager:\n  image: " + img + "\n"
	}
	allowlist := "security:\n  allowed_image_registries: [lever.local]\n"
	digest := "security:\n  require_image_digest: true\n"
	both := "security:\n  allowed_image_registries: [lever.local]\n  require_image_digest: true\n"
	pinned := "lever.local/lever-claude@sha256:" + strings.Repeat("a", 64)

	cases := []struct {
		name   string
		body   string
		wantOK bool
	}{
		{"no policy, any registry tag", mk("", "ghcr.io/who/x:latest"), true},
		{"allowlist permits lever.local", mk(allowlist, "lever.local/lever-claude:latest"), true},
		{"allowlist rejects other registry", mk(allowlist, "ghcr.io/who/x:latest"), false},
		{"allowlist not fooled by prefix", mk(allowlist, "lever.localevil/x:latest"), false},
		{"require digest rejects tag", mk(digest, "lever.local/lever-claude:latest"), false},
		{"require digest accepts pin", mk(digest, pinned), true},
		{"both accept allowed+pinned", mk(both, pinned), true},
		{"both reject allowed+unpinned", mk(both, "lever.local/lever-claude:latest"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, tc.body)
			_, err := LoadNoHostChecks(p)
			if tc.wantOK && err != nil {
				t.Fatalf("expected OK, got %v", err)
			}
			if !tc.wantOK && err == nil {
				t.Fatal("expected rejection, got nil")
			}
		})
	}
}

func TestSecurityImagePolicyAppliesToWorkers(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\n" +
		"security:\n  allowed_image_registries: [lever.local]\n" +
		"manager:\n  image: lever.local/mgr:latest\n" +
		"workers:\n  - name: g\n    dir: workers/g\n    image: ghcr.io/who/x:latest\n"
	rejectNoHost(t, body) // worker image outside the allowlist should be rejected
}

const baseCfg = `
name: demo
backend: orbstack
tree: work
manager:
  image: lever.local/mgr
  delegate:
    - {tool: db, op: read, to: [worker]}
workers:
  - {name: worker, dir: work, obtain: []}
broker:
  llm_auth: subscription
  jail_port: 8443
  admin_port: 8444
  tools:
    - name: db
      command: [true, -dsn, "file:ref.db"]
      backend: 127.0.0.1:3201
      operations:
        - {name: read, caveat_param: {table: table, filter: filter}}
      allowed_values: {table: [A, B]}
`

func TestLoadParsesBrokerAndGrants(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, baseCfg))
	if err != nil {
		t.Fatal(err)
	}
	if app.Broker.JailPort != 8443 || app.Broker.AdminPort != 8444 {
		t.Fatalf("ports = %+v", app.Broker)
	}
	if app.ManagerCN() != "manager" {
		t.Fatalf("default manager CN = %q", app.ManagerCN())
	}
	if got := (&App{Broker: Broker{ManagerIdentity: "ops"}}).ManagerCN(); got != "ops" {
		t.Fatalf("manager_identity override CN = %q, want ops", got)
	}
	if len(app.Manager.Delegate) != 1 || app.Manager.Delegate[0].To[0] != "worker" {
		t.Fatalf("manager delegate = %+v", app.Manager.Delegate)
	}
	if len(app.Broker.Tools) != 1 || app.Broker.Tools[0].Operations[0].CaveatParam["table"] != "table" {
		t.Fatalf("tool = %+v", app.Broker.Tools)
	}
}

func TestLoadRejectsGrantWithUnknownTool(t *testing.T) {
	bad := baseCfg + "\n# trailing\n"
	bad = strings.Replace(bad, "tool: db, op: read, to: [worker]", "tool: nope, op: read, to: [worker]", 1)
	rejectNoHost(t, bad) // a delegate grant referencing an undeclared tool must be rejected
}

func TestLoadRejectsDelegateToUnknownAgent(t *testing.T) {
	bad := strings.Replace(baseCfg, "to: [worker]", "to: [ghost]", 1)
	rejectNoHost(t, bad) // a delegate.to naming an undeclared agent must be rejected
}

func TestLoadRejectsGrantWithUnknownOp(t *testing.T) {
	// db exists but has only op "read"; granting "write" must be rejected.
	bad := strings.Replace(baseCfg, "op: read, to:", "op: write, to:", 1)
	rejectNoHost(t, bad) // a delegate grant referencing an undeclared op must be rejected
}

// TestRejectsMixedLLMAuthInstance: the OAuth credential and egress are
// jail-wide, so a subscription agent would defeat the api-key agents' key
// isolation.
func TestRejectsMixedLLMAuthInstance(t *testing.T) {
	// Broker default api-key ⇒ manager is api-key; worker overrides to subscription.
	a := &App{
		Name: "demo", Backend: "orbstack", Tree: "/x",
		Broker:  Broker{LLMAuth: LLMAuthAPIKey},
		Workers: []Worker{{Name: "worker", Dir: "w", LLMAuth: LLMAuthSubscription}},
	}
	err := a.Validate()
	testutil.WantErrContaining(t, err, "mixed")
}

// TestUniformInstancesValidate: the two pure cases are accepted (uniform
// subscription needs no key; uniform api-key needs a 0600 api_key_file).
func TestUniformInstancesValidate(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "api-key")
	if err := os.WriteFile(keyPath, []byte("sk-test"), 0o600); err != nil {
		t.Fatal(err)
	}
	subscription := &App{
		Name: "demo", Backend: "orbstack", Tree: "/x",
		Broker:  Broker{LLMAuth: LLMAuthSubscription},
		Workers: []Worker{{Name: "worker", Dir: "w"}}, // both subscription (explicit opt-in)
	}
	if err := subscription.Validate(); err != nil {
		t.Fatalf("uniform subscription should validate: %v", err)
	}
	apikey := &App{
		Name: "demo", Backend: "orbstack", Tree: "/x",
		Broker:  Broker{LLMAuth: LLMAuthAPIKey, APIKeyFile: keyPath},
		Workers: []Worker{{Name: "worker", Dir: "w"}}, // both inherit api-key
	}
	if err := apikey.Validate(); err != nil {
		t.Fatalf("uniform api-key should validate: %v", err)
	}
	if err := apikey.CheckHost(); err != nil {
		t.Fatalf("0600 api_key_file should pass the host check: %v", err)
	}
}

// TestLoadNoHostChecksSkipsProbes: Validate is pure, so a config whose only
// faults are on the host (a missing tool binary, a missing api-key file)
// loads through LoadNoHostChecks and is rejected by Load / CheckHost.
func TestLoadNoHostChecksSkipsProbes(t *testing.T) {
	cfg := strings.Replace(baseCfg, "command: [true, -dsn, \"file:ref.db\"]", "command: ["+missingBinary+"]", 1)
	p := writeConfig(t, cfg)
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatalf("LoadNoHostChecks must not probe the tool binary: %v", err)
	}
	testutil.WantErrContaining(t, app.CheckHost(), missingBinary)
	if _, err := Load(p); err == nil {
		t.Fatal("Load must run CheckHost")
	}

	keyCfg := "name: demo\nbackend: orbstack\ntree: work\nmanager: {}\nbroker:\n  llm_auth: api-key\n  api_key_file: missing-key\n"
	if _, err := LoadNoHostChecks(writeConfig(t, keyCfg)); err != nil {
		t.Fatalf("LoadNoHostChecks must not stat api_key_file: %v", err)
	}
	_, err = Load(writeConfig(t, keyCfg))
	testutil.WantErrContaining(t, err, "api_key_file")
}

// TestInjectsLLMGrantPerAgentMode runs on an in-memory App because a valid
// instance cannot mix modes.
func TestInjectsLLMGrantPerAgentMode(t *testing.T) {
	a := &App{
		Manager: Manager{LLMAuth: LLMAuthAPIKey},
		Workers: []Worker{{Name: "worker", LLMAuth: LLMAuthSubscription}},
	}
	a.injectLLMGrants()
	if !hasGrant(a.Manager.Obtain, "llm", "generate") {
		t.Errorf("manager (api-key) missing injected llm grant: %+v", a.Manager.Obtain)
	}
	if hasGrant(a.Workers[0].Obtain, "llm", "generate") {
		t.Errorf("subscription agent must NOT get an llm grant: %+v", a.Workers[0].Obtain)
	}
}

func hasGrant(gs []Grant, tool, op string) bool {
	for _, g := range gs {
		if g.Tool == tool && g.Op == op {
			return true
		}
	}
	return false
}

func TestEffectiveLLMAuthWorkerOverride(t *testing.T) {
	a := &App{Broker: Broker{LLMAuth: LLMAuthAPIKey}, Workers: []Worker{{Name: "w"}}}
	if got := a.EffectiveManagerLLMAuth(); got != LLMAuthAPIKey {
		t.Fatalf("manager: got %q want api-key", got)
	}
	if got := a.EffectiveWorkerLLMAuth(a.Workers[0]); got != LLMAuthAPIKey {
		t.Fatalf("worker inherit: got %q want api-key", got)
	}
	a.Workers[0].LLMAuth = LLMAuthSubscription
	if got := a.EffectiveWorkerLLMAuth(a.Workers[0]); got != LLMAuthSubscription {
		t.Fatalf("worker override: got %q want subscription", got)
	}
	a.Manager.LLMAuth = LLMAuthSubscription
	if got := a.EffectiveManagerLLMAuth(); got != LLMAuthSubscription {
		t.Fatalf("manager override: got %q want subscription", got)
	}
}

func TestValidateBrokerLLMAuth(t *testing.T) {
	t.Run("invalid llm_auth rejects", func(t *testing.T) {
		body := "name: demo\nbackend: orbstack\ntree: work\nmanager: {}\nbroker:\n  llm_auth: bogus\n"
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Fatal("expected error for invalid llm_auth value, got nil")
		}
	})

	t.Run("invalid manager llm_auth rejects", func(t *testing.T) {
		body := "name: demo\nbackend: orbstack\ntree: work\nbroker:\n  llm_auth: subscription\nmanager:\n  llm_auth: bogus\n"
		_, err := Load(writeConfig(t, body))
		testutil.WantErrContaining(t, err, "manager.llm_auth")
	})

	t.Run("invalid worker llm_auth rejects", func(t *testing.T) {
		body := "name: demo\nbackend: orbstack\ntree: work\nbroker:\n  llm_auth: subscription\nmanager: {}\nworkers:\n  - name: w1\n    dir: workers/w1\n    llm_auth: bogus\n"
		_, err := Load(writeConfig(t, body))
		testutil.WantErrContaining(t, err, "worker w1")
	})

	t.Run("api-key without api_key_file rejects", func(t *testing.T) {
		body := "name: demo\nbackend: orbstack\ntree: work\nmanager: {}\nbroker:\n  llm_auth: api-key\n"
		if _, err := Load(writeConfig(t, body)); err == nil {
			t.Fatal("expected error: api-key mode requires api_key_file, got nil")
		}
	})

	t.Run("api-key with 0644 api_key_file rejects mentioning 0600", func(t *testing.T) {
		dir := t.TempDir()
		keyPath := filepath.Join(dir, "api.key")
		if err := os.WriteFile(keyPath, []byte("sk-ant-test"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(keyPath, 0o644); err != nil {
			t.Fatal(err)
		}
		body := "name: demo\nbackend: orbstack\ntree: work\nmanager: {}\nbroker:\n  llm_auth: api-key\n  api_key_file: " + keyPath + "\n"
		_, err := Load(writeConfig(t, body))
		testutil.WantErrContaining(t, err, "0600")
	})
}

func TestClosedInternetEgress(t *testing.T) {
	closedApp := &App{Egress: EgressClosed, Broker: Broker{LLMAuth: LLMAuthAPIKey}, Workers: []Worker{{Name: "w"}}}
	if !closedApp.ClosedInternetEgress() {
		t.Fatal("egress: closed ⇒ closed egress")
	}
	openAPIKey := &App{Broker: Broker{LLMAuth: LLMAuthAPIKey}, Workers: []Worker{{Name: "w"}}}
	if openAPIKey.ClosedInternetEgress() {
		t.Fatal("api-key without egress: closed must leave egress open (decoupled)")
	}
	openSub := &App{Broker: Broker{LLMAuth: LLMAuthSubscription}, Workers: []Worker{{Name: "w"}}}
	if openSub.ClosedInternetEgress() {
		t.Fatal("default (open): egress must be open")
	}
}

// extCfg is baseCfg plus a fine and a coarse external tool appended to its
// broker.tools list (baseCfg ends inside that list, 4-space item indent).
var extCfg = baseCfg + `    - name: docs-search
      external: true
      backend: 127.0.0.1:3302
      operations:
        - {name: search}
      allowed_values: {database: [work, personal]}
    - name: tasks
      external: true
      backend: 127.0.0.1:3300
      gate: coarse
`

func TestLoadAcceptsExternalTools(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, extCfg))
	if err != nil {
		t.Fatal(err)
	}
	var dt, th Tool
	for _, tl := range app.Broker.Tools {
		switch tl.Name {
		case "docs-search":
			dt = tl
		case "tasks":
			th = tl
		}
	}
	if !dt.External || dt.EffectiveGate() != GateFine {
		t.Fatalf("docs-search = %+v; want external fine", dt)
	}
	if !th.External || th.EffectiveGate() != GateCoarse {
		t.Fatalf("tasks = %+v; want external coarse", th)
	}
}

func TestLoadAcceptsWildcardGrantOnCoarseTool(t *testing.T) {
	cfg := strings.Replace(extCfg, "workers:\n  - {name: worker, dir: work, obtain: []}",
		"workers:\n  - {name: worker, dir: work, obtain: [{tool: tasks, op: \"*\"}]}", 1)
	if _, err := LoadNoHostChecks(writeConfig(t, cfg)); err != nil {
		t.Fatalf("a wildcard grant on a coarse tool must load: %v", err)
	}
}

func TestLoadRejectsWildcardGrantOnFineTool(t *testing.T) {
	cfg := strings.Replace(extCfg, "workers:\n  - {name: worker, dir: work, obtain: []}",
		"workers:\n  - {name: worker, dir: work, obtain: [{tool: docs-search, op: \"*\"}]}", 1)
	rejectNoHost(t, cfg) // a wildcard grant on a fine tool must be rejected at load
}

func TestLoadRejectsExternalToolShapeErrors(t *testing.T) {
	cases := []struct{ name, find, repl string }{
		{"command on external", "external: true\n      backend: 127.0.0.1:3302",
			"external: true\n      command: [oops]\n      backend: 127.0.0.1:3302"},
		{"missing backend", "backend: 127.0.0.1:3302\n", ""},
		{"coarse with operations", "gate: coarse", "gate: coarse\n      operations:\n        - {name: x}"},
		{"coarse with allowed_values", "gate: coarse", "gate: coarse\n      allowed_values: {a: [b]}"},
		{"bad gate value", "gate: coarse", "gate: medium"},
		{"non-loopback backend", "backend: 127.0.0.1:3300", "backend: 192.168.1.9:3300"},
		{"hostname backend", "backend: 127.0.0.1:3300", "backend: localhost:3300"},
		{"scheme in backend", "backend: 127.0.0.1:3300", "backend: http://127.0.0.1:3300"},
		{"gate on supervised tool", "command: [true, -dsn, \"file:ref.db\"]",
			"command: [true, -dsn, \"file:ref.db\"]\n      gate: coarse"},
		{"reserved op name", "- {name: search}", "- {name: \"*\"}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, strings.Replace(extCfg, c.find, c.repl, 1))); err == nil {
				t.Fatalf("%s: must be rejected", c.name)
			}
		})
	}
}

func TestLoadRejectsFineExternalWithoutOperations(t *testing.T) {
	cfg := strings.Replace(extCfg, "      operations:\n        - {name: search}\n      allowed_values: {database: [work, personal]}\n", "", 1)
	rejectNoHost(t, cfg) // a fine external tool with no operations must be rejected
}

func TestLoadRejectsSupervisedToolWithoutCommand(t *testing.T) {
	cfg := strings.Replace(extCfg, "command: [true, -dsn, \"file:ref.db\"]\n      ", "", 1)
	if _, err := Load(writeConfig(t, cfg)); err == nil {
		t.Fatal("a non-external tool with no command must be rejected")
	}
}

func TestLoadAllowsNonLoopbackBackendWithOptIn(t *testing.T) {
	cfg := strings.Replace(extCfg, "external: true\n      backend: 127.0.0.1:3300",
		"external: true\n      allow_non_loopback: true\n      backend: 192.168.1.9:3300", 1)
	if _, err := LoadNoHostChecks(writeConfig(t, cfg)); err != nil {
		t.Fatalf("allow_non_loopback must permit a LAN backend: %v", err)
	}
}

func TestLoadAcceptsIPv6LoopbackBackend(t *testing.T) {
	cfg := strings.Replace(extCfg, "backend: 127.0.0.1:3300", "backend: \"[::1]:3300\"", 1)
	if _, err := LoadNoHostChecks(writeConfig(t, cfg)); err != nil {
		t.Fatalf("[::1] is loopback and must be accepted: %v", err)
	}
}

func TestLoadAcceptsBackendWithPath(t *testing.T) {
	cfg := strings.Replace(extCfg, "backend: 127.0.0.1:3300", "backend: 127.0.0.1:3901/mcp", 1)
	if _, err := LoadNoHostChecks(writeConfig(t, cfg)); err != nil {
		t.Fatalf("a loopback backend with a path (notes-style) must be accepted: %v", err)
	}
}

// TestLoadRejectsNonExternalAllowNonLoopback: on a supervised tool the key
// is a mistake that must fail closed, not be ignored.
func TestLoadRejectsNonExternalAllowNonLoopback(t *testing.T) {
	cfg := strings.Replace(baseCfg, "command: [true, -dsn, \"file:ref.db\"]",
		"command: [true, -dsn, \"file:ref.db\"]\n      allow_non_loopback: true", 1)
	_, err := Load(writeConfig(t, cfg))
	testutil.WantErrContaining(t, err, "allow_non_loopback", "external")
}

// TestLoadRejectsIllegalToolNames renames the tool and its grant together,
// so the failure is the charset check, not an "undeclared tool" error.
func TestLoadRejectsIllegalToolNames(t *testing.T) {
	bad := []string{"bad/name", "Bad", "has space", "star*"}
	for _, name := range bad {
		t.Run(name, func(t *testing.T) {
			cfg := strings.Replace(baseCfg, "name: db", "name: "+name, 1)
			cfg = strings.Replace(cfg, "tool: db, op: read", "tool: "+name+", op: read", 1)
			if _, err := Load(writeConfig(t, cfg)); err == nil {
				t.Fatalf("tool name %q should be rejected", name)
			}
		})
	}
}

func TestLoadAcceptsExistingValidToolNames(t *testing.T) {
	if _, err := Load(writeConfig(t, baseCfg)); err != nil {
		t.Fatalf("tool name %q (db) should remain valid: %v", "db", err)
	}
	if _, err := Load(writeConfig(t, extCfg)); err != nil {
		t.Fatalf("tool names docs-search/tasks should remain valid: %v", err)
	}
}

// TestLoadAcceptsUnderscoreToolName: MCP server names use underscores, which
// are safe in the /mcp/<name>/ path.
func TestLoadAcceptsUnderscoreToolName(t *testing.T) {
	cfg := strings.Replace(baseCfg, "name: db", "name: apple_notes", 1)
	cfg = strings.Replace(cfg, "tool: db, op: read", "tool: apple_notes, op: read", 1)
	if _, err := LoadNoHostChecks(writeConfig(t, cfg)); err != nil {
		t.Fatalf("underscore tool name apple_notes must be accepted: %v", err)
	}
}

// TestLoadRejectsEmptyOperationName: such an operation could never be
// granted and would sink into the op set unnoticed.
func TestLoadRejectsEmptyOperationName(t *testing.T) {
	cfg := strings.Replace(baseCfg, "{name: read, caveat_param: {table: table, filter: filter}}",
		"{name: read, caveat_param: {table: table, filter: filter}}\n        - {name: \"\"}", 1)
	rejectNoHost(t, cfg) // an operation with an empty name must be rejected
}

// TestLoadValidatesCaveatParam: a caveat_param whose binding is ambiguous is
// refused at config load; identity and plain renames load.
func TestLoadValidatesCaveatParam(t *testing.T) {
	const from = "{name: read, caveat_param: {table: table, filter: filter}}"
	for _, c := range []struct{ cp, want string }{
		{`{"": table}`, "empty"},
		{`{table: ""}`, "empty"},
		{`{_capability: table}`, "reserved"},
		{`{table: _capability}`, "reserved"},
		{`{_x: _x}`, "reserved"},
		{`{repo: Repo}`, "to itself"},
		{`{repo: REPO}`, "to itself"},
		{`{a: b, b: c}`, "renamed key"},
		{`{a: B, b: c}`, "renamed key"},
		{`{a: b, b: a}`, "cycle"},
		{`{a: b, b: c, c: a}`, "renamed key"},
	} {
		cfg := strings.Replace(baseCfg, from, "{name: read, caveat_param: "+c.cp+"}", 1)
		_, err := LoadNoHostChecks(writeConfig(t, cfg))
		if err == nil || !strings.Contains(err.Error(), "caveat_param") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want refused (%s), got %v", c.cp, c.want, err)
		}
	}
	for _, cp := range []string{`{table: table, filter: filter}`, `{repo: repository}`, `{table: schema.table, a: a}`, `{a: x, b: x}`, `{a: b, b: b}`} {
		cfg := strings.Replace(baseCfg, from, "{name: read, caveat_param: "+cp+"}", 1)
		if _, err := LoadNoHostChecks(writeConfig(t, cfg)); err != nil {
			t.Errorf("%s: %v", cp, err)
		}
	}
}

func TestWorkerToWorkerMessagingDefaultsTrue(t *testing.T) {
	tr := true
	fa := false
	cases := []struct {
		name string
		val  *bool
		want bool
	}{
		{"unset defaults true", nil, true},
		{"explicit true", &tr, true},
		{"explicit false", &fa, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &App{}
			a.Broker.Messaging.WorkerToWorker = c.val
			if got := a.WorkerToWorkerMessaging(); got != c.want {
				t.Fatalf("WorkerToWorkerMessaging() = %v, want %v", got, c.want)
			}
		})
	}
}

// An unset operator block disables the directive channel.
func TestOperatorUnsetDisablesDirectives(t *testing.T) {
	a := &App{Name: "demo"}
	if a.DirectivesEnabled() {
		t.Fatal("DirectivesEnabled() = true, want false when allowed_signers is unset")
	}
	if got := a.EffectiveDirectiveExpiry(); got != 10*time.Minute {
		t.Fatalf("EffectiveDirectiveExpiry() = %v, want 10m", got)
	}
	if got := a.EffectiveDirectiveExpiryMax(); got != 24*time.Hour {
		t.Fatalf("EffectiveDirectiveExpiryMax() = %v, want 24h", got)
	}
	if got := a.OperatorPrincipal(); got != "operator@demo" {
		t.Fatalf("OperatorPrincipal() = %q, want %q", got, "operator@demo")
	}
}

// directive_expiry_max is hard-clamped to <= 24h: a config asking for more is
// a validation error, not silently clamped.
func TestOperatorRejectsExpiryMaxOver24h(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  directive_expiry_max: 25h\n"
	rejectNoHost(t, body) // directive_expiry_max > 24h should be rejected
}

// directive_expiry must not exceed directive_expiry_max.
func TestOperatorRejectsExpiryOverMax(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  directive_expiry: 2h\n  directive_expiry_max: 1h\n"
	rejectNoHost(t, body) // directive_expiry > directive_expiry_max should be rejected
}

// allowed_signers must stay confined to the instance dir, like prompt_file.
func TestOperatorRejectsAllowedSignersEscapingInstanceDir(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  allowed_signers: ../../etc/passwd\n"
	rejectNoHost(t, body) // allowed_signers escaping the instance dir should be rejected
}

// A confined allowed_signers loads cleanly and flips DirectivesEnabled on.
func TestOperatorAllowedSignersConfinedLoads(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  allowed_signers: operator/allowed_signers\n"
	app, err := LoadNoHostChecks(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !app.DirectivesEnabled() {
		t.Fatal("DirectivesEnabled() = false, want true when allowed_signers is set")
	}
}

// Negative directive_expiry must be rejected; zero defaults to 10m.
func TestOperatorRejectsNegativeDirectiveExpiry(t *testing.T) {
	rejectNoHost(t, "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  directive_expiry: -10m\n", msgOperatorPrefix)
}

// Negative directive_expiry_max must be rejected; zero defaults to 24h.
func TestOperatorRejectsNegativeDirectiveExpiryMax(t *testing.T) {
	rejectNoHost(t, "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  directive_expiry_max: -1h\n", msgOperatorPrefix)
}

// Exact boundary: directive_expiry_max: 24h is accepted (hard ceiling, not exceeded).
func TestOperatorAcceptsExactly24hExpiryMax(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  directive_expiry_max: 24h\n"
	app, err := LoadNoHostChecks(writeConfig(t, body))
	if err != nil {
		t.Fatalf("directive_expiry_max: 24h should be accepted, got error: %v", err)
	}
	if got := app.EffectiveDirectiveExpiryMax(); got != 24*time.Hour {
		t.Fatalf("EffectiveDirectiveExpiryMax() = %v, want 24h", got)
	}
}

// Boundary: directive_expiry equal to directive_expiry_max is accepted.
func TestOperatorAcceptsExpiryEqualToMax(t *testing.T) {
	body := "name: demo\nbackend: orbstack\ntree: ws\noperator:\n  directive_expiry: 2h\n  directive_expiry_max: 2h\n"
	app, err := LoadNoHostChecks(writeConfig(t, body))
	if err != nil {
		t.Fatalf("directive_expiry == directive_expiry_max should be accepted, got error: %v", err)
	}
	if got := app.EffectiveDirectiveExpiry(); got != 2*time.Hour {
		t.Fatalf("EffectiveDirectiveExpiry() = %v, want 2h", got)
	}
}

func TestValidateDiskFormat(t *testing.T) {
	if err := validateDisk("24GiB"); err != nil {
		t.Fatalf("24GiB should be valid: %v", err)
	}
	if err := validateDisk(""); err != nil {
		t.Fatalf("empty should be valid (default): %v", err)
	}
	if err := validateDisk("lots"); err == nil {
		t.Fatalf("bad size should be rejected")
	}
}

func TestValidateLimaKeys(t *testing.T) {
	base := func() *App { return &App{Backend: BackendLima} }
	cases := []struct {
		name    string
		mut     func(a *App)
		goos    string
		wantErr string // "" = valid
	}{
		{"all unset lima", func(a *App) {}, "linux", ""},
		{"all set lima linux", func(a *App) { a.NestedVirt, a.CPUs, a.Memory = true, 8, "24GiB" }, "linux", ""},
		{"nested on darwin", func(a *App) { a.NestedVirt = true }, "darwin", "nested_virt needs the qemu driver"},
		{"cpus on darwin ok", func(a *App) { a.CPUs = 4 }, "darwin", ""},
		{"nested on orbstack", func(a *App) { a.Backend = BackendOrbstack; a.NestedVirt = true }, "linux", "nested_virt is Lima-only"},
		{"cpus on orbstack", func(a *App) { a.Backend = BackendOrbstack; a.CPUs = 2 }, "darwin", "cpus is Lima-only"},
		{"memory on orbstack", func(a *App) { a.Backend = BackendOrbstack; a.Memory = "8GiB" }, "darwin", "memory is Lima-only"},
		{"cpus zero is unset", func(a *App) { a.CPUs = 0 }, "linux", ""},
		{"cpus negative", func(a *App) { a.CPUs = -1 }, "linux", "cpus -1 out of range"},
		{"cpus too many", func(a *App) { a.CPUs = 257 }, "linux", "cpus 257 out of range"},
		{"memory bad format", func(a *App) { a.Memory = "lots" }, "linux", `memory "lots" invalid`},
		{"memory too small", func(a *App) { a.Memory = "1GiB" }, "linux", "at least 2GiB"},
		{"memory MiB ok", func(a *App) { a.Memory = "4096MiB" }, "linux", ""},
		{"guest_kernel hwe", func(a *App) { a.GuestKernel = "hwe" }, "linux", ""},
		{"guest_kernel ga darwin", func(a *App) { a.GuestKernel = "ga" }, "darwin", ""},
		{"guest_kernel bad", func(a *App) { a.GuestKernel = "mainline" }, "linux", `guest_kernel "mainline" invalid`},
		{"guest_kernel on orbstack", func(a *App) { a.Backend = BackendOrbstack; a.GuestKernel = "hwe" }, "darwin", "guest_kernel is Lima-only"},
		{"guest_profile small", func(a *App) { a.GuestProfile = "small" }, "linux", ""},
		{"guest_profile standard darwin", func(a *App) { a.GuestProfile = "standard" }, "darwin", ""},
		{"guest_profile bad", func(a *App) { a.GuestProfile = "tiny" }, "linux", `guest_profile "tiny" invalid`},
		{"guest_profile on orbstack", func(a *App) { a.Backend = BackendOrbstack; a.GuestProfile = "small" }, "darwin", "guest_profile is Lima-only"},
		{"host_swap lima", func(a *App) { a.HostSwap = true }, "linux", ""},
		{"host_swap on orbstack", func(a *App) { a.Backend = BackendOrbstack; a.HostSwap = true }, "darwin", "host_swap is Lima-only"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := base()
			c.mut(a)
			err := validateLimaKeys(a, c.goos)
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("want error containing %q, got %v", c.wantErr, err)
			}
		})
	}
}

func TestToolCheckHostResolvesCommand(t *testing.T) {
	// A binary guaranteed on the minimal PATH.
	ok := Tool{Name: "t", Command: []string{"true"}}
	if err := ok.checkHost(t.TempDir()); err != nil {
		t.Fatalf("`true` is on the minimal PATH, should validate: %v", err)
	}
	// A binary that is not on the minimal PATH.
	bad := Tool{Name: "t", Command: []string{missingBinary}}
	err := bad.checkHost(t.TempDir())
	testutil.WantErrContaining(t, err, missingBinary, "PATH")
}

// TestToolCheckHostRejectsNonExecutableAbsolutePath: an absolute command gets
// the same executable-file check as a PATH-resolved one, so it does not fail
// opaquely at spawn.
func TestToolCheckHostRejectsNonExecutableAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	if err := (Tool{Name: "t", Command: []string{dir}}).checkHost(t.TempDir()); err == nil {
		t.Fatalf("a directory command path should be rejected")
	}
	notExec := filepath.Join(dir, "not-exec")
	if err := os.WriteFile(notExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (Tool{Name: "t", Command: []string{notExec}}).checkHost(t.TempDir()); err == nil {
		t.Fatalf("a non-executable file command path should be rejected")
	}
}

// A relative command resolves against the instance dir, the tool's working
// directory, not against the caller's.
func TestToolCheckHostRelativeCommandUsesInstanceDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := Tool{Name: "t", Command: []string{"bin/tool"}}
	if err := tool.checkHost(dir); err != nil {
		t.Fatalf("bin/tool under the instance dir should validate: %v", err)
	}
	if err := tool.checkHost(t.TempDir()); err == nil {
		t.Fatal("bin/tool under another dir should not validate")
	}
}

func TestAutoReenrolKnob(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"
	p := writeConfig(t, base)
	app, err := LoadNoHostChecks(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := app.EffectiveAutoReenrol(); got != AutoReenrolAll {
		t.Fatalf("default auto_reenrol = %q, want %q", got, AutoReenrolAll)
	}
	for _, v := range []AutoReenrolMode{AutoReenrolAll, AutoReenrolManager, AutoReenrolOff} {
		p := writeConfig(t, base+"broker:\n  llm_auth: subscription\n  auto_reenrol: "+string(v)+"\n")
		app, err := LoadNoHostChecks(p)
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if got := app.EffectiveAutoReenrol(); got != v {
			t.Fatalf("auto_reenrol = %q, want %q", got, v)
		}
	}
	p = writeConfig(t, base+"broker:\n  llm_auth: subscription\n  auto_reenrol: sometimes\n")
	if _, err := LoadNoHostChecks(p); err == nil {
		t.Fatal("expected load error for invalid auto_reenrol")
	}
}

func TestScionTelemetryKnob(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"
	// Default (absent) = off: scion's own default makes every hook wait out
	// an OTLP export timeout against a receiver that never started.
	app, err := LoadNoHostChecks(writeConfig(t, base))
	if err != nil {
		t.Fatal(err)
	}
	if got := app.EffectiveScionTelemetry(); got != ScionTelemetryOff {
		t.Fatalf("default scion.telemetry = %q, want %q", got, ScionTelemetryOff)
	}
	for _, v := range []ScionTelemetryMode{ScionTelemetryOff, ScionTelemetryScionDefault} {
		app, err := LoadNoHostChecks(writeConfig(t, base+"scion:\n  version: abc123\n  telemetry: "+string(v)+"\n"))
		if err != nil {
			t.Fatalf("%s: %v", v, err)
		}
		if got := app.EffectiveScionTelemetry(); got != v {
			t.Fatalf("scion.telemetry = %q, want %q", got, v)
		}
	}
	// "local" is deliberately not a mode (see ScionTelemetryMode).
	for _, bad := range []string{"local", "on", "true"} {
		if _, err := LoadNoHostChecks(writeConfig(t, base+"scion:\n  version: abc123\n  telemetry: "+bad+"\n")); err == nil {
			t.Fatalf("expected load error for scion.telemetry %q", bad)
		}
	}
}

func TestScionBinaryIsMutuallyExclusive(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"binary+source", "scion:\n  binary: ./dist/scion\n  source: ./scion-src\n"},
		{"binary+version", "scion:\n  binary: ./dist/scion\n  version: abc123\n"},
		{"source+version", "scion:\n  source: ./scion-src\n  version: abc123\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"+tc.body)
			if _, err := Load(p); err == nil {
				t.Fatal("expected a mutual-exclusion error")
			}
		})
	}
}

func TestScionBinaryResolvesRelativeToInstanceDir(t *testing.T) {
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  binary: dist/scion-linux-amd64\n")
	a, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(a.Scion.Binary) {
		t.Fatalf("scion.binary must resolve against the instance dir, got %q", a.Scion.Binary)
	}
	if !strings.HasSuffix(a.Scion.Binary, filepath.Join("dist", "scion-linux-amd64")) {
		t.Fatalf("resolved path lost the configured suffix: %q", a.Scion.Binary)
	}
}

func TestConfigWithoutScionBlockStillLoads(t *testing.T) {
	// Commands that bring nothing up load configs with no scion block; the
	// missing mode is reported at bring-up.
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n")
	if _, err := LoadNoHostChecks(p); err != nil {
		t.Fatalf("a config with no scion block must still load: %v", err)
	}
}

func TestScionBinaryAndSourceRejectedInsideTree(t *testing.T) {
	// A binary or checkout in the tree would let a compromised agent choose
	// its own engine.
	for _, tc := range []struct{ name, body string }{
		{"binary in tree", "scion:\n  binary: tree/dist/scion\n"},
		{"source in tree", "scion:\n  source: tree/scion-src\n"},
		{"binary deeper in tree", "scion:\n  binary: tree/workers/appa/scion\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"+tc.body)
			_, err := Load(p)
			testutil.WantErrContaining(t, err, "inside the mounted tree")
		})
	}
}

func TestScionBinaryOutsideTreeIsAccepted(t *testing.T) {
	// The normal shape: built elsewhere, kept beside the config, outside the mount.
	p := writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nscion:\n  binary: dist/scion-linux-amd64\n")
	if _, err := Load(p); err != nil {
		t.Fatalf("a binary outside the tree must load: %v", err)
	}
}

func TestRemoteDefaults(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if app.RemoteEnabled() {
		t.Fatal("remote must default to disabled")
	}
	if got := app.EffectiveRemotePort(); got != 8445 {
		t.Fatalf("EffectiveRemotePort() = %d, want 8445", got)
	}
}

// remote.port 8446 is not reserved.
func TestRemotePort8446IsFree(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n"
	if _, err := LoadNoHostChecks(writeConfig(t, base+"  port: 8446\n")); err != nil {
		t.Fatalf("remote.port 8446 must load: %v", err)
	}
}

func TestRemotePortCollisionRejected(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  port: 8443\n", "remote")
}

func TestRemotePortCollisionWithAdminPortRejected(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  port: 8444\n", "remote")
}

// TestRemoteProxyPortInManagerAllowPortsRejected: granting the jail the
// proxy's port would let an agent forge the identity header and ride the
// operator's hub session.
func TestRemoteProxyPortInManagerAllowPortsRejected(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nremote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n"

	// The check must follow EffectiveRemotePort, not the literal 8445.
	for name, body := range map[string]string{
		"default proxy port":  base + "manager:\n  allow_ports: [3901, 8445]\n",
		"explicit proxy port": base + "  port: 9445\nmanager:\n  allow_ports: [9445]\n",
	} {
		t.Run(name, func(t *testing.T) {
			rejectNoHost(t, body, "allow_ports", "remote.port")
		})
	}

	ok := base + "manager:\n  allow_ports: [8447]\n"
	app, err := LoadNoHostChecks(writeConfig(t, ok))
	if err != nil {
		t.Fatalf("another port in manager.allow_ports must load: %v", err)
	}
	if !slices.Contains(app.EffectiveAllowedPorts(), 8447) {
		t.Error("manager.allow_ports must be granted to the jail")
	}
	if slices.Contains(app.EffectiveAllowedPorts(), app.EffectiveRemotePort()) {
		t.Error("no loadable config may grant the jail the proxy's port")
	}

	// With remote off a stale allow_ports entry must not block loading.
	off := "name: x\nbackend: orbstack\ntree: ./tree\nmanager:\n  allow_ports: [8445]\n"
	if _, err := LoadNoHostChecks(writeConfig(t, off)); err != nil {
		t.Fatalf("with remote disabled, port 8445 in allow_ports must load: %v", err)
	}
}

func TestRemoteBaseURLValidated(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"notaurl\"\n", "base_url")
}

func TestRemoteBaseURLAcceptsHTTPS(t *testing.T) {
	body := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n"
	app, err := LoadNoHostChecks(writeConfig(t, body))
	if err != nil {
		t.Fatalf("a well-formed https base_url should be accepted: %v", err)
	}
	if app.Remote.BaseURL != "https://demo.tailnet.ts.net" {
		t.Fatalf("base_url = %q, want unchanged", app.Remote.BaseURL)
	}
}

// base_url is required with remote enabled: without it the proxy's Origin
// gate refuses every request.
func TestRemoteBaseURLRequiredWhenEnabled(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n", "base_url")
}

// allowed_users entries must be non-empty strings: a blank entry would pin
// to nothing while acting as "allow this header value" with an empty string.
func TestRemoteAllowedUsersRejectsEmpty(t *testing.T) {
	rejectNoHost(t, "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n  allowed_users: [\"ok@example.com\", \"\"]\n", "allowed_users")
}

// A disabled remote block is not validated.
func TestRemoteDisabledSkipsValidation(t *testing.T) {
	body := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: false\n  port: 8443\n  base_url: \"notaurl\"\n"
	if _, err := LoadNoHostChecks(writeConfig(t, body)); err != nil {
		t.Fatalf("a disabled remote block should not be validated: %v", err)
	}
}

func TestRemoteExplicitPortHonoured(t *testing.T) {
	body := "name: x\nbackend: orbstack\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  port: 9445\n  base_url: \"https://demo.tailnet.ts.net\"\n"
	app, err := LoadNoHostChecks(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := app.EffectiveRemotePort(); got != 9445 {
		t.Fatalf("EffectiveRemotePort() = %d, want 9445", got)
	}
}

// Both backends load with remote on: the proxy dials the hub through the
// jail.
func TestRemoteAcceptedOnBothBackends(t *testing.T) {
	for _, backend := range KnownBackends {
		t.Run(backend, func(t *testing.T) {
			body := "name: x\nbackend: " + backend + "\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n"
			app, err := LoadNoHostChecks(writeConfig(t, body))
			if err != nil {
				t.Fatalf("%s + remote.enabled should load cleanly: %v", backend, err)
			}
			if got, want := app.EffectiveAllowedPorts(), []int{app.EffectiveJailPort()}; !slices.Equal(got, want) {
				t.Fatalf("%s: EffectiveAllowedPorts() = %v, want %v", backend, got, want)
			}
		})
	}
}

// ScionWebAssets decides three things that must not disagree: build the SPA,
// stage it, and pass --web-assets-dir.
func TestScionWebAssets(t *testing.T) {
	cases := []struct {
		name string
		app  App
		want bool
	}{
		{"remote + version", App{
			Scion:  ScionConfig{Version: "e82a2a08"},
			Remote: Remote{Enabled: true},
		}, true},
		{"remote + source", App{
			Scion:  ScionConfig{Source: "/home/devuser/scion"},
			Remote: Remote{Enabled: true},
		}, true},
		{"remote off", App{Scion: ScionConfig{Version: "e82a2a08"}}, false},
		// A prebuilt binary carries no source to build the SPA from, and may
		// already embed one — claiming staged assets would replace it with 404s.
		{"remote + binary", App{
			Scion:  ScionConfig{Binary: "/host/scion-linux-arm64"},
			Remote: Remote{Enabled: true},
		}, false},
		{"remote + no scion", App{Remote: Remote{Enabled: true}}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.app.ScionWebAssets(); got != c.want {
				t.Fatalf("ScionWebAssets()=%v want %v", got, c.want)
			}
		})
	}
}

// Turning remote access on grants the jail no extra host port.
func TestEffectiveAllowedPortsIgnoresRemote(t *testing.T) {
	base := "name: x\nbackend: orbstack\ntree: ./tree\nmanager:\n  allow_ports: [3305]\n"
	off, err := LoadNoHostChecks(writeConfig(t, base))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := off.EffectiveAllowedPorts(), []int{off.EffectiveJailPort(), 3305}; !slices.Equal(got, want) {
		t.Fatalf("remote off: EffectiveAllowedPorts() = %v, want %v", got, want)
	}

	on, err := LoadNoHostChecks(writeConfig(t, base+"remote:\n  enabled: true\n  base_url: \"https://demo.tailnet.ts.net\"\n"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []int{on.EffectiveJailPort(), 3305}
	if got := on.EffectiveAllowedPorts(); !slices.Equal(got, want) {
		t.Fatalf("remote on: EffectiveAllowedPorts() = %v, want %v", got, want)
	}
}

const remoteOn = "name: x\nbackend: lima\ntree: ./tree\nmanager: {}\nremote:\n  enabled: true\n  base_url: \"https://vm.exe.xyz:8445\"\n"

// identity_header defaults to Tailscale's, and any other front's header is
// accepted in canonical form.
func TestRemoteIdentityHeader(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, remoteOn))
	if err != nil {
		t.Fatal(err)
	}
	if got := app.EffectiveRemoteIdentityHeader(); got != "Tailscale-User-Login" {
		t.Fatalf("default identity header = %q", got)
	}
	for in, want := range map[string]string{
		"X-ExeDev-Email":    "X-Exedev-Email",
		"x-exedev-userid":   "X-Exedev-Userid",
		"X-Forwarded-Email": "X-Forwarded-Email",
	} {
		app, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  identity_header: "+in+"\n"))
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if got := app.EffectiveRemoteIdentityHeader(); got != want {
			t.Fatalf("%s: EffectiveRemoteIdentityHeader() = %q, want %q", in, got, want)
		}
	}
}

// A header the browser or any hop sets, or that scion reads as an identity,
// must never become the login source; neither may something that is not a
// header name at all.
func TestRemoteIdentityHeaderRefusals(t *testing.T) {
	for _, h := range []string{
		"Authorization", "cookie", "Host", "Origin", "X-Forwarded-For", "X-Forwarded-Host",
		"Forwarded", "X-Real-IP", "Sec-Fetch-Site", "X-Scion-Agent-Token", "X-Forwarded-User-Email",
		"X-API-Key", "X-Goog-IAP-JWT-Assertion", "Proxy-Authorization", "Transfer-Encoding",
		"\"X Email\"", "\"X-Email:\"", "\"X-Émail\"",
	} {
		t.Run(h, func(t *testing.T) {
			rejectNoHost(t, remoteOn+"  identity_header: "+h+"\n", "identity_header")
		})
	}
}

// bind defaults to loopback; a non-loopback address must be one the jail's
// egress rules drop, the wildcard needs its acknowledgement, and a hostname
// is refused.
func TestRemoteBind(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, remoteOn))
	if err != nil {
		t.Fatal(err)
	}
	if !app.RemoteBindLoopback() || app.RemoteListenAddr() != "127.0.0.1:8445" || app.RemoteProbeAddr() != "127.0.0.1:8445" {
		t.Fatalf("default bind: loopback=%v listen=%s probe=%s", app.RemoteBindLoopback(), app.RemoteListenAddr(), app.RemoteProbeAddr())
	}
	if len(app.RemoteWarnings()) != 0 {
		t.Fatalf("default remote block must warn about nothing, got %v", app.RemoteWarnings())
	}

	for bind, probe := range map[string]string{
		"10.0.0.5":     "10.0.0.5:8445",
		"192.168.1.20": "192.168.1.20:8445",
		"\"fd00::5\"":  "[fd00::5]:8445",
		"\"::1\"":      "[::1]:8445",
	} {
		t.Run("accepts "+bind, func(t *testing.T) {
			app, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  bind: "+bind+"\n"))
			if err != nil {
				t.Fatalf("bind %s: %v", bind, err)
			}
			if got := app.RemoteProbeAddr(); got != probe {
				t.Fatalf("RemoteProbeAddr() = %q, want %q", got, probe)
			}
			if app.RemoteBindLoopback() == (len(app.RemoteWarnings()) > 0) {
				t.Fatalf("a non-loopback bind must warn and a loopback one must not; loopback=%v warnings=%v", app.RemoteBindLoopback(), app.RemoteWarnings())
			}
		})
	}

	for bind, want := range map[string]string{
		"203.0.113.9":     "egress rules drop",
		"8.8.8.8":         "egress rules drop",
		"\"2001:db8::1\"": "egress rules drop",
		"0.0.0.0":         "allow_wildcard_bind",
		"\"::\"":          "allow_wildcard_bind",
		"myhost.local":    "IP address",
		"\"fe80::1\"":     "link-local",
		"localhost":       "IP address",
	} {
		t.Run("refuses "+bind, func(t *testing.T) {
			rejectNoHost(t, remoteOn+"  bind: "+bind+"\n", "bind", want)
		})
	}

	// The wildcard with its acknowledgement loads, warns, and is probed on
	// loopback — nothing listens on 0.0.0.0 to dial.
	app, err = LoadNoHostChecks(writeConfig(t, remoteOn+"  bind: 0.0.0.0\n  allow_wildcard_bind: true\n  identity_header: X-ExeDev-Email\n"))
	if err != nil {
		t.Fatalf("acknowledged wildcard: %v", err)
	}
	if app.RemoteProbeAddr() != "127.0.0.1:8445" || len(app.RemoteWarnings()) == 0 || !app.RemoteBindWildcard() {
		t.Fatalf("wildcard: probe=%s warnings=%v", app.RemoteProbeAddr(), app.RemoteWarnings())
	}
	// The IPv6 wildcard is probed on the IPv6 loopback.
	app, err = LoadNoHostChecks(writeConfig(t, remoteOn+"  bind: \"::\"\n  allow_wildcard_bind: true\n  identity_header: X-ExeDev-Email\n"))
	if err != nil {
		t.Fatalf("acknowledged IPv6 wildcard: %v", err)
	}
	if got := app.RemoteProbeAddr(); got != "[::1]:8445" {
		t.Fatalf("IPv6 wildcard RemoteProbeAddr() = %q, want [::1]:8445", got)
	}
	// An acknowledgement with no wildcard to acknowledge is a mistake.
	rejectNoHost(t, remoteOn+"  allow_wildcard_bind: true\n  identity_header: X-ExeDev-Email\n", "allow_wildcard_bind")
}

// trust_forwarded_host loads (off by default) and always warns when on.
func TestRemoteTrustForwardedHostWarns(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  trust_forwarded_host: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	w := app.RemoteWarnings()
	if len(w) != 1 || !strings.Contains(w[0], "X-Forwarded-Host") {
		t.Fatalf("RemoteWarnings() = %v", w)
	}
	off, _ := LoadNoHostChecks(writeConfig(t, strings.Replace(remoteOn, "enabled: true", "enabled: false", 1)+"  trust_forwarded_host: true\n  bind: 10.0.0.5\n"))
	if off == nil || len(off.RemoteWarnings()) != 0 {
		t.Fatal("remote off must warn about nothing")
	}
}

// allowed_users entries are compared exactly with the header and become hub
// emails, so each must be one login: no comma, whitespace or control
// character; a user id (no "@") must make a plain local part; and lever's
// own synthesized addresses are not listable.
func TestRemoteAllowedUsersShape(t *testing.T) {
	ok := []string{"you@github", "me@example.com", "usr_01HZX.a-b+c", "12345"}
	app, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  allowed_users: [\""+strings.Join(ok, "\", \"")+"\"]\n"))
	if err != nil {
		t.Fatalf("well-formed logins must load: %v", err)
	}
	if !slices.Equal(app.Remote.Logins(), ok) {
		t.Fatalf("allowed_users = %v", app.Remote.AllowedUsers)
	}
	for _, bad := range []string{
		"a@x.com, b@x.com", "a@x.com,b@x.com", "me @example.com", "tab\there", "usr/1", "usr:1",
		"alice@id.lever.local", "lever-operator@lever.local",
	} {
		t.Run(bad, func(t *testing.T) {
			rejectNoHost(t, remoteOn+fmt.Sprintf("  allowed_users: [%q]\n", bad), "allowed_users")
		})
	}
}

// Lever's own hub identities and scion's dev user (<os-user>@localhost) are
// never a remote login, in any case and in either allowed_users form.
func TestRemoteAllowedUsersRefusesReservedAddresses(t *testing.T) {
	for _, bad := range []string{
		"lever-admin@lever.local", "LEVER-ADMIN@lever.local", "Lever-Controller@Lever.Local",
		"lever-controller@lever.local", "dev@localhost", "Dev@LocalHost", "scion@localhost", "X@LOCALHOST",
	} {
		t.Run(bad, func(t *testing.T) {
			if !hubauth.IsReserved(HubEmailFor(bad)) {
				t.Fatalf("hubauth.IsReserved(%q) = false", bad)
			}
			rejectNoHost(t, remoteOn+fmt.Sprintf("  allowed_users: [%q]\n", bad), "allowed_users", "reserved")
			rejectNoHost(t, remoteOn+fmt.Sprintf("  allowed_users:\n    - login: %q\n      tier: contact\n      agents: [manager]\n", bad), "reserved")
		})
	}
	// Logins with no "@" become @id.lever.local addresses, never reserved.
	ok := []string{"lever-admin", "localhost", "scion", "me@localhost.example.com"}
	if _, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  allowed_users: [\""+strings.Join(ok, "\", \"")+"\"]\n")); err != nil {
		t.Fatalf("%v must load: %v", ok, err)
	}
}

// TestRemoteWebSenders: each sign-in's envelope sender, lowercased the way
// the hub stores emails; the unnamed operator when allowed_users is empty.
func TestRemoteWebSenders(t *testing.T) {
	r := Remote{AllowedUsers: []RemoteUser{{Login: "Me@Example.com"}, {Login: "usr_1"}, {Login: "c@x.org", Tier: TierContact}}}
	if got := r.WebSenders(); !slices.Equal(got, []string{"user:c@x.org", "user:me@example.com", "user:usr_1@id.lever.local"}) {
		t.Fatalf("WebSenders = %v", got)
	}
	if got := (Remote{}).WebSenders(); !slices.Equal(got, []string{"user:lever-operator@lever.local"}) {
		t.Fatalf("empty WebSenders = %v", got)
	}
}

// Another front with no allowed_users admits everyone that front admits, so
// it warns; the Tailscale default does not.
func TestRemoteIdentityHeaderWithoutAllowedUsersWarns(t *testing.T) {
	app, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  identity_header: X-ExeDev-Email\n"))
	if err != nil {
		t.Fatal(err)
	}
	if w := app.RemoteWarnings(); len(w) != 1 || !strings.Contains(w[0], "allowed_users") {
		t.Fatalf("RemoteWarnings() = %v", w)
	}
	app, err = LoadNoHostChecks(writeConfig(t, remoteOn+"  identity_header: X-ExeDev-Email\n  allowed_users: [\"me@example.com\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if w := app.RemoteWarnings(); len(w) != 0 {
		t.Fatalf("pinned: RemoteWarnings() = %v", w)
	}
}

// A tailnet address trusted with Tailscale's header lets any tailnet peer
// connect directly and forge it; with another front's header the same
// address is just a private address the jail cannot reach.
func TestRemoteBindTailnetAddress(t *testing.T) {
	for _, bind := range []string{"100.64.1.2", "100.101.102.103", "\"fd7a:115c:a1e0::5\""} {
		t.Run(bind, func(t *testing.T) {
			rejectNoHost(t, remoteOn+"  bind: "+bind+"\n", "tailnet", "tailscale serve")
			rejectNoHost(t, remoteOn+"  bind: "+bind+"\n  identity_header: tailscale-user-login\n", "tailnet")
			if _, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  bind: "+bind+"\n  identity_header: X-ExeDev-Email\n  allowed_users: [\"me@example.com\"]\n")); err != nil {
				t.Fatalf("with another front's header, %s is an ordinary private bind: %v", bind, err)
			}
		})
	}
	// Other ULA space is not the tailnet's.
	if _, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  bind: \"fd00::5\"\n")); err != nil {
		t.Fatalf("fd00::5: %v", err)
	}
}

// scion lowercases emails, so entries equal under case folding are one hub
// user; refuse them rather than let the proxy treat them as two logins.
func TestRemoteAllowedUsersCaseFoldDuplicates(t *testing.T) {
	rejectNoHost(t, remoteOn+"  allowed_users: [\"Me@Example.com\", \"me@example.com\"]\n", "allowed_users", "same user")
	rejectNoHost(t, remoteOn+"  allowed_users: [\"a@x.com\", \"a@x.com\"]\n", "allowed_users", "same user")
	rejectNoHost(t, remoteOn+"  allowed_users: [\"USR_1\", \"usr_1\"]\n", "allowed_users", "same user")
}

// Tailscale's display-name and avatar headers are user-chosen and not
// unique; a header with "_" can be delivered under another spelling by a hop.
func TestRemoteIdentityHeaderRefusesNonIdentityTailscaleAndUnderscore(t *testing.T) {
	for _, h := range []string{"Tailscale-User-Name", "tailscale-user-profile-pic", "X_Login", "X-Exe_Email"} {
		t.Run(h, func(t *testing.T) {
			rejectNoHost(t, remoteOn+"  identity_header: "+h+"\n", "identity_header")
		})
	}
	if _, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  identity_header: Tailscale-User-Login\n")); err != nil {
		t.Fatalf("the default must stay accepted: %v", err)
	}
}

// A wildcard bind listens on the tailnet address too, so with Tailscale's
// header it is the tailnet-bind hole by another spelling: refused even with
// the acknowledgement.
func TestRemoteWildcardBindRefusedWithTailscaleHeader(t *testing.T) {
	for _, bind := range []string{"0.0.0.0", "\"::\""} {
		for _, hdr := range []string{"", "  identity_header: tailscale-user-login\n"} {
			rejectNoHost(t, remoteOn+"  bind: "+bind+"\n  allow_wildcard_bind: true\n"+hdr, "tailnet", "tailscale serve")
		}
		if _, err := LoadNoHostChecks(writeConfig(t, remoteOn+"  bind: "+bind+"\n  allow_wildcard_bind: true\n  identity_header: X-ExeDev-Email\n")); err != nil {
			t.Fatalf("%s with another front's header and the acknowledgement must load: %v", bind, err)
		}
	}
}

// TestValidateReservesTheOperatorName: the broker's audit log names the host
// operator "operator"; no agent identity may be that word.
func TestValidateReservesTheOperatorName(t *testing.T) {
	app := testApp(t, "workers/a", "workers/b")
	if err := app.Validate(); err != nil {
		t.Fatalf("baseline app: %v", err)
	}
	for _, name := range []string{"operator", "broker"} {
		app = testApp(t, "workers/a", "workers/b")
		app.Workers[0].Name = name
		if err := app.Validate(); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("worker named %s: %v, want a reserved-name error", name, err)
		}
		app = testApp(t, "workers/a", "workers/b")
		app.Broker.ManagerIdentity = name
		if err := app.Validate(); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Fatalf("manager_identity %s: %v, want a reserved-name error", name, err)
		}
	}
}

// landing picks what the remote origin opens on: the hub's console (default)
// or lever's chat page with the manager.
func TestRemoteLanding(t *testing.T) {
	const op = "  allowed_users: [op@example.com]\n"
	for _, body := range []string{remoteOn, remoteOn + "  landing: console\n", remoteOn + op + "  landing: console\n"} {
		app, err := LoadNoHostChecks(writeConfig(t, body))
		if err != nil {
			t.Fatal(err)
		}
		if app.RemoteLandingChat() || app.EffectiveRemoteLanding() != RemoteLandingConsole {
			t.Fatalf("landing = %q, chat = %v; want the console", app.EffectiveRemoteLanding(), app.RemoteLandingChat())
		}
	}
	app, err := LoadNoHostChecks(writeConfig(t, remoteOn+op+"  landing: chat\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !app.RemoteLandingChat() {
		t.Fatal("landing: chat with an operator login must turn the chat page on")
	}
	// A disabled remote block is not validated, and serves no page.
	off, err := LoadNoHostChecks(writeConfig(t, strings.Replace(remoteOn, "enabled: true", "enabled: false", 1)+"  landing: nonsense\n"))
	if err != nil {
		t.Fatal(err)
	}
	if off.RemoteLandingChat() {
		t.Fatal("a disabled remote block must not turn the chat page on")
	}
}

func TestRemoteLandingRefusals(t *testing.T) {
	// An unknown value fails closed instead of reading as the console.
	rejectNoHost(t, remoteOn+"  landing: Chat\n", "landing")
	rejectNoHost(t, remoteOn+"  landing: spa\n", "landing")
	// Without an operator login no message from the page would verify.
	rejectNoHost(t, remoteOn+"  landing: chat\n", "operator")
	rejectNoHost(t, strings.Replace(remoteOn, "manager: {}", "manager: {}\nworkers: [{name: w, dir: w}]", 1)+
		"  allowed_users: [{login: c@example.com, tier: contact, agents: [w]}]\n  landing: chat\n", "operator")
}

func TestExampleLeverDevLoads(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"lever.yaml", "instructions.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "examples", "lever-dev", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(dir, "jail-src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets", "claude-oauth-token"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := LoadNoHostChecks(filepath.Join(dir, "lever.yaml"))
	if runtime.GOOS == "darwin" {
		if err == nil || !strings.Contains(err.Error(), "nested_virt needs the qemu driver") {
			t.Fatalf("darwin must reject nested_virt, got %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if !app.NestedVirt || app.Backend != BackendLima || app.CPUs != 8 || app.Memory != "24GiB" {
		t.Fatalf("unexpected: %+v", app)
	}
}
