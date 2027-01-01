package broker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/v2/internal/agentrt"
	"github.com/stevegeek/lever/v2/internal/broker/registry"
	"github.com/stevegeek/lever/v2/internal/broker/rules"
	"github.com/stevegeek/lever/v2/internal/cap/ca"
	"github.com/stevegeek/lever/v2/internal/cap/token"
	"github.com/stevegeek/lever/v2/internal/identity"
	"github.com/stevegeek/lever/v2/internal/opsig"
	"github.com/stevegeek/lever/v2/internal/rooms"
)

// makeCSRForCN builds a PEM CSR for cn and discards the private key: the broker
// only ever sees the CSR.
func makeCSRForCN(t *testing.T, cn string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader,
		&x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der})
}

// csrWithKey returns both the CSR PEM and the private key PEM, for tests that
// must present the resulting cert as a client (enrol/renew/gateway).
func csrWithKey(t *testing.T, cn string) (csrPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader,
		&x509.CertificateRequest{Subject: pkix.Name{CommonName: cn}}, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func base64urlNoPad(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func regTool(name, backend, op string) registry.Tool {
	return registry.Tool{Name: name, Backend: backend,
		Operations: map[string]registry.Operation{op: {Name: op}}}
}

// testConfig is the base broker Config that every fixture composes with option
// funcs: a fully keyed broker (keys, CA, ticket store), the default policy and
// registry (analyst obtains db.read; manager delegates db.read to worker; tool
// "db"), manager identity "manager" (slug = CN), one declared worker "worker",
// and a discarded log.

type configOpt func(*Config)

func testConfig(t *testing.T, opts ...configOpt) Config {
	t.Helper()
	kp, err := token.Generate()
	if err != nil {
		t.Fatal(err)
	}
	c, err := ca.Generate()
	if err != nil {
		t.Fatal(err)
	}
	rl := rules.NewPolicy()
	rl.AllowObtain("analyst", "db", "read")
	rl.AllowDelegate("manager", "db", "read", "worker")
	reg := registry.New()
	_ = reg.Register(regTool("db", "http://127.0.0.1:3201", "read"))
	cfg := Config{
		Identity: IdentityConfig{
			Keys: kp, CA: c, Tickets: ca.NewTicketStore(), Rules: rl, Registry: reg,
			ManagerIdentity: "manager", GrantTTL: time.Hour, TicketTTL: 10 * time.Minute,
		},
		Dispatch: DispatchConfig{Workers: []WorkerSpec{{Name: "worker"}}},
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	testIdentity(t)
	withChat(newFakeChat(t))(&cfg)
	// Every broker keeps its rooms on records, as production does with
	// chat on, over fake record routes. Outside t.TempDir:
	// a records loop a test does not stop may still write there when the
	// test ends; the directory goes when it can.
	recs, err := os.MkdirTemp("", "lever-test-records")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(recs) })
	withRecords(recs, newFakeRecs(), identity.RetiredKeys{})(&cfg)
	for _, o := range opts {
		o(&cfg)
	}
	// brokerctl always sets the rooms config; a fixture that does not gets
	// the manager and its declared workers, and no configured room.
	if cfg.Dispatch.Rooms.Manager == "" {
		cfg.Dispatch.Rooms.Manager = cmp.Or(cfg.Identity.ManagerSlug, cfg.Identity.ManagerIdentity)
		for _, w := range cfg.Dispatch.Workers {
			cfg.Dispatch.Rooms.Workers = append(cfg.Dispatch.Rooms.Workers, w.Name)
		}
		// The remote logins the wake tests use: op@x an operator, c@x a
		// contact that may reach every declared worker. The broker reads a
		// login's tier from here, never from a request.
		if cfg.Dispatch.Rooms.Operators == nil && cfg.Dispatch.Rooms.Contacts == nil {
			cfg.Dispatch.Rooms.Operators = []string{"op@x"}
			cfg.Dispatch.Rooms.Contacts = map[string][]string{"c@x": slices.Clone(cfg.Dispatch.Rooms.Workers)}
		}
	}
	return cfg
}

// withAudit captures the broker.decision audit log in buf so tests can pin
// exact lines.
func withAudit(buf *bytes.Buffer) configOpt {
	return func(c *Config) { c.Log = slog.New(slog.NewTextHandler(buf, nil)) }
}

// withToolSecret sets the per-boot secret the gateway presents to first-party
// tools (brokerctl.Serve mints one in production).
func withToolSecret(secret string) configOpt {
	return func(c *Config) { c.ToolSecret = secret }
}

// withPolicy replaces the default policy with one built by build (nil ⇒ an
// empty default-deny policy).
func withPolicy(build func(*rules.Policy)) configOpt {
	return func(c *Config) {
		pol := rules.NewPolicy()
		if build != nil {
			build(pol)
		}
		c.Identity.Rules = pol
	}
}

// withTools replaces the default registry with one holding exactly tools.
func withTools(t *testing.T, tools ...registry.Tool) configOpt {
	t.Helper()
	return func(c *Config) {
		reg := registry.New()
		for _, tool := range tools {
			if err := reg.Register(tool); err != nil {
				t.Fatal(err)
			}
		}
		c.Identity.Registry = reg
	}
}

// withManager sets the manager cert CN and its agent name.
func withManager(cn, slug string) configOpt {
	return func(c *Config) { c.Identity.ManagerIdentity, c.Identity.ManagerSlug = cn, slug }
}

// withRuntime wires the worker dispatch side: the runtime, the declared
// workers, the bootstrap CA/URL staged for them and the instance project.
func withRuntime(rt WorkerRuntime, specs ...WorkerSpec) configOpt {
	// A spec with no image would be refused at every fresh start; one that
	// names none gets fakeRecordImage.
	specs = slices.Clone(specs)
	for i := range specs {
		specs[i].Image = cmp.Or(specs[i].Image, fakeRecordImage)
	}
	return func(c *Config) {
		c.Dispatch.Runtime, c.Dispatch.Workers = rt, specs
		// The fake runtime doubles as the guest ticket channel.
		if s, ok := rt.(TicketStager); ok {
			c.Dispatch.Tickets = s
		}
		if p, ok := rt.(WorkerPurger); ok {
			c.Dispatch.Purge = p
		}
		c.Dispatch.BrokerCAPEM, c.Dispatch.BrokerURL = "CA-PEM", "https://10.0.0.2:8080"
		c.Dispatch.InstanceProject = testInstanceProject
	}
}

// withLLM wires the /llm proxy: the reserved llm pseudo-tool registered, a
// policy letting "worker" self-obtain llm.generate, the key and a fake
// upstream.
func withLLM(t *testing.T, apiKey []byte, upstreamURL string) configOpt {
	t.Helper()
	tools := withTools(t, registry.Tool{
		Name:       ReservedLLMTool,
		Backend:    "lever:llm-proxy",
		Operations: map[string]registry.Operation{ReservedLLMOp: {Name: ReservedLLMOp}},
		FirstParty: true,
	})
	policy := withPolicy(func(p *rules.Policy) { p.AllowObtain("worker", ReservedLLMTool, ReservedLLMOp) })
	return func(c *Config) {
		tools(c)
		policy(c)
		c.LLM = LLMConfig{APIKey: apiKey, Upstream: upstreamURL}
	}
}

func auditConfig(t *testing.T) (Config, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	return testConfig(t, withAudit(&buf)), &buf
}

// restrictedConfig builds a broker whose "db" tool restricts the "table"
// constraint to {A,B} via AllowedValues, and lets analyst self-obtain db.read.
// Used to exercise the broker's mint-time constraint validation + baking.
func restrictedConfig(t *testing.T) Config {
	t.Helper()
	return testConfig(t,
		withPolicy(func(p *rules.Policy) { p.AllowObtain("analyst", "db", "read") }),
		withTools(t, registry.Tool{
			Name: "db", Backend: "http://127.0.0.1:3201",
			Operations:    map[string]registry.Operation{"read": {Name: "read"}},
			AllowedValues: map[string][]string{"table": {"A", "B"}},
		}))
}

// coarseConfig builds a broker with a single coarse, externally-fronted tool
// "utilities" (registry has ONLY the synthetic WildcardOp, mirroring a real
// gate:coarse tool). grantWildcard controls whether "analyst" holds the
// {utilities, "*"} obtain grant. The returned buffer captures audit log
// output so tests can assert on the op-coercion detail.
func coarseConfig(t *testing.T, grantWildcard bool) (Config, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	return testConfig(t,
		withAudit(&buf),
		withPolicy(func(p *rules.Policy) {
			if grantWildcard {
				p.AllowObtain("analyst", "utilities", registry.WildcardOp)
			}
		}),
		withTools(t, registry.Tool{
			Name: "utilities", Backend: "127.0.0.1:3103", External: true, Coarse: true,
			Operations: map[string]registry.Operation{registry.WildcardOp: {Name: registry.WildcardOp}},
		})), &buf
}

// llmBrokerConfig builds a broker wired for the /llm proxy (see withLLM).
func llmBrokerConfig(t *testing.T, apiKey, upstreamURL string) Config {
	t.Helper()
	return testConfig(t, withLLM(t, []byte(apiKey), upstreamURL))
}

// newTestBrokerForLLM builds a broker wired for the /llm proxy and returns
// it with the caller identity ("worker").
func newTestBrokerForLLM(t *testing.T, apiKey []byte, upstreamURL string) (*Broker, string) {
	t.Helper()
	return New(testConfig(t, withLLM(t, apiKey, upstreamURL))), "worker"
}

// toolsBroker builds a broker with an EMPTY registry so a test can register
// exactly the tools it needs.
func toolsBroker(t *testing.T) *Broker {
	t.Helper()
	return New(testConfig(t, withTools(t)))
}

// newTestBroker builds a Broker with a fake runtime and a single declared
// worker under manager CN "test-manager".
func newTestBroker(t *testing.T, rt WorkerRuntime, spec WorkerSpec) *Broker {
	t.Helper()
	return New(testConfig(t, withManager("test-manager", ""), withRuntime(rt, spec)))
}

// reenrolBroker is newTestBroker plus the auto-re-enrol healer wiring: mode
// and manager slug "appname". The fake runtime is the guest ticket channel
// for the manager as for a worker.
func reenrolBroker(t *testing.T, rt WorkerRuntime, mode string) (*Broker, WorkerSpec) {
	t.Helper()
	spec := WorkerSpec{Name: "scratch", WorkspaceSubdir: "workers/scratch",
		HostWorkspace: filepath.Join(t.TempDir(), "ws"),
		TicketDir:     "/run/user/501/lever/tickets/scratch"}
	b := New(testConfig(t, withManager("test-manager", "appname"), withRuntime(rt, spec),
		func(c *Config) {
			c.Dispatch.AutoReenrol = mode
			// The manager's lifecycle passes its checks
			// (TestHealManagerLifecycleOutcomes covers the rest).
			c.Dispatch.EnsureManager = (&fakeLifecycle{rt: rt}).ensure
		}))
	return b, spec
}

// msgWorkers are the declared workers of the messaging fixtures.
var msgWorkers = []WorkerSpec{
	{Name: "scratch", WorkspaceSubdir: "workers/scratch"},
	{Name: "worker", WorkspaceSubdir: "workers/worker"},
}

// runningFleet is the hub the messaging fixtures run against: the manager
// (slug "assistant") and every msgWorkers worker in phase running, the only
// phase in which the broker sends to an agent (notRunningRefusal).
func runningFleet() *fakeRuntime {
	agents := []agentrt.Agent{{Slug: "assistant", Phase: agentrt.PhaseRunning}}
	for _, w := range msgWorkers {
		agents = append(agents, agentrt.Agent{Slug: w.Name, Phase: agentrt.PhaseRunning})
	}
	return &fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: agents}}
}

// withPair puts the msgWorkers workers, scratch and worker, in one
// configured room, "pair", when paired; otherwise each is only in its room
// with the manager.
func withPair(paired bool) configOpt {
	if !paired {
		return func(*Config) {}
	}
	return withRooms(rooms.Named{Name: "pair", Members: []string{"scratch", "worker"}})
}

// withRooms sets the configured rooms; testConfig adds the manager and the
// declared workers.
func withRooms(named ...rooms.Named) configOpt {
	return func(c *Config) { c.Dispatch.Rooms.Named = named }
}

// setRooms rebuilds b's rooms table with named as the configured rooms, as
// a broker restarted on a changed config would have it.
func setRooms(t *testing.T, b *Broker, named ...rooms.Named) {
	t.Helper()
	c := rooms.Config{Manager: b.managerSlug, Named: named}
	for _, n := range b.workers.names() {
		if !b.workers.spawned(n) {
			c.Workers = append(c.Workers, n)
		}
	}
	setRoomsConfig(t, b, c)
}

// setRoomsConfig gives b the rooms of c: the standing set and the policy
// of c, the records loop stopped first.
func setRoomsConfig(t *testing.T, b *Broker, c rooms.Config) {
	t.Helper()
	// The rooms are fixed while a broker runs: let the start's sweep (and
	// the records loop) finish before the test swaps them.
	b.sweepJob.Wait()
	settle(b)
	stopRecords(t, b)()
	swapRoomsConfig(t, b, c)
}

// swapRoomsConfig puts the standing set and the policy of c in place at
// once; the caller has stopped the records loop.
func swapRoomsConfig(t *testing.T, b *Broker, c rooms.Config) {
	t.Helper()
	r := b.recRooms
	sc, err := standingConfig(r.cfg.Self, c, r.joins)
	if err != nil {
		t.Fatal(err)
	}
	pol, err := rooms.NewPolicy(c)
	if err != nil {
		t.Fatal(err)
	}
	r.cfg, r.policy, b.policy = sc, pol, pol
	r.cur.Store(nil)
}

// msgBroker deliberately makes the manager cert CN ("manager") and the
// manager's agent name ("assistant", the app name) differ: with CN == slug,
// routing to agent:<CN> passes by coincidence where the runtime would find
// no agent "manager". No runtime is wired: it serves the pure
// target-resolution tests. paired puts the two workers in one room.
func msgBroker(t *testing.T, paired bool) *Broker {
	t.Helper()
	return New(testConfig(t, withManager("manager", "assistant"), withRuntime(nil, msgWorkers...), withPair(paired)))
}

// newMsgTestBroker is msgBroker with a fakeMsgRuntime wired and the audit
// output captured in the returned buffer.
func newMsgTestBroker(t *testing.T, paired bool) (*Broker, *fakeMsgRuntime, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	rt := &fakeMsgRuntime{WorkerRuntime: runningFleet()}
	// A room post is never sent unrecorded (msg send is one), so the
	// fixture has a ledger.
	b := New(testConfig(t, withAudit(&buf), withManager("manager", "assistant"), withRuntime(rt, msgWorkers...), withPair(paired), func(c *Config) {
		c.Chat.SentLedgerDir = filepath.Join(t.TempDir(), "sent-ledger")
	}))
	return b, rt, &buf
}

// dropRef is body without the ref on its first line: what a test compares
// when the ref is fresh each time.
func dropRef(body string) string {
	first, rest, ok := strings.Cut(body, "\n")
	if i := strings.Index(first, " ref="); i >= 0 {
		first = first[:i]
	}
	if !ok {
		return first
	}
	return first + "\n" + rest
}

// directiveTestBroker builds a Broker wired for the directive admin channel:
// a real ssh-keygen operator key/allowed_signers pair, instance "testinst",
// a 24h expiry cap, a declared "worker" WorkerSpec, and a message-capturing
// fake runtime.
func directiveTestBroker(t *testing.T) (b *Broker, priv string, allowedSigners string, rt *fakeDirectiveRuntime) {
	t.Helper()
	priv, as := genOperatorKey(t)
	// The manager and the worker are running: a directive for an agent that is
	// not is refused before it is stored.
	rt = &fakeDirectiveRuntime{fakeRuntime: fakeRuntime{agents: map[string][]agentrt.Agent{testInstanceProject: {
		{Slug: "manager", Phase: agentrt.PhaseRunning}, {Slug: "worker", Phase: agentrt.PhaseRunning},
	}}}}
	cfg := testConfig(t, withRuntime(rt, WorkerSpec{Name: "worker", WorkspaceSubdir: "workers/worker"}),
		func(c *Config) {
			c.Directives = DirectiveConfig{
				Verifier:   &opsig.Verifier{AllowedSigners: as, Principal: "operator@testinst"},
				InstanceID: "testinst",
				ExpiryMax:  24 * time.Hour,
			}
		})
	return New(cfg), priv, as, rt
}

// fakeTLSWithCN returns a synthetic TLS connection state whose verified client
// cert CN is cn — no CA involved. Enough for ca.RequireAgent in handler tests.
func fakeTLSWithCN(cn string) *tls.ConnectionState {
	return &tls.ConnectionState{
		PeerCertificates: []*x509.Certificate{
			{Subject: pkix.Name{CommonName: cn}, NotAfter: time.Now().Add(time.Hour)},
		},
	}
}

// signedCert builds a real tls.Certificate (leaf + key) for cn signed by the
// broker CA, for clients that present it over real mTLS.
func signedCert(t *testing.T, b *Broker, cn string) tls.Certificate {
	t.Helper()
	csrPEM, keyPEM := csrWithKey(t, cn)
	certPEM, err := b.ca.SignCSR(csrPEM)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

// leafFor builds a verified-chain TLS state carrying a CA-signed leaf for cn
// (signedCert's leaf), for httptest requests against handlers directly.
func leafFor(t *testing.T, b *Broker, cn string) *tls.ConnectionState {
	t.Helper()
	return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{signedCert(t, b, cn).Leaf}}
}

// mintWorkerTicket is the host authority's half of a worker dispatch (the
// broker mints the ticket and hands it to the guest channel), for a test that
// plays the worker's boot by hand. Nothing an agent can reach mints a worker
// ticket.
func mintWorkerTicket(t *testing.T, b *Broker, worker string) string {
	t.Helper()
	bs, err := b.bootstrapFor(worker, nil)
	if err != nil {
		t.Fatalf("mint worker ticket: %v", err)
	}
	return bs.Ticket
}

// fakeLifecycle stands in for apply.EnsureManager: under its lock (nil:
// free) it runs UnderLock, refuses with refuse (before the stage), stages,
// and bounces the manager ("appname") on the runtime by its phase.
type fakeLifecycle struct {
	rt     WorkerRuntime
	lock   func(what string) (func(), error)
	refuse error
	fail   error
	calls  []ManagerChange
}

func (f *fakeLifecycle) ensure(ctx context.Context, c ManagerChange) (ManagerOutcome, error) {
	f.calls = append(f.calls, c)
	if f.lock != nil {
		unlock, err := f.lock(c.What)
		if err != nil {
			return ManagerOutcome{}, fmt.Errorf("%w: %v", ErrManagerBusy, err)
		}
		defer unlock()
	}
	if c.UnderLock != nil {
		if err := c.UnderLock(); err != nil {
			return ManagerOutcome{}, err
		}
	}
	if f.refuse != nil {
		return ManagerOutcome{}, fmt.Errorf("%w: %v", ErrManagerRefused, f.refuse)
	}
	if c.Kind != ManagerReenrol {
		return ManagerOutcome{}, f.fail
	}
	if err := c.StageTicket(ctx); err != nil {
		return ManagerOutcome{}, err
	}
	agents, err := f.rt.List(ctx, testInstanceProject)
	if err != nil {
		return ManagerOutcome{}, err
	}
	var verb string
	switch a := agentrt.FindAgent(agents, "appname"); {
	case a == nil:
		return ManagerOutcome{}, errors.New("no manager record")
	case a.Phase == agentrt.PhaseRunning:
		verb = "suspend+resume"
		if err = f.rt.Suspend(ctx, "appname", testInstanceProject); err == nil {
			err = f.rt.Resume(ctx, "appname", testInstanceProject)
		}
	default:
		verb = "resume"
		err = f.rt.Resume(ctx, "appname", testInstanceProject)
	}
	if err == nil {
		err = f.fail
	}
	return ManagerOutcome{Verb: verb}, err
}
