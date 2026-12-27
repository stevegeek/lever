package config

import (
	"fmt"
	"maps"
	"math"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stevegeek/lever/internal/chatfiles"
	"github.com/stevegeek/lever/internal/dailyreset"
	"github.com/stevegeek/lever/internal/egress"
	"github.com/stevegeek/lever/internal/fsutil"
	"github.com/stevegeek/lever/internal/ids"
	"github.com/stevegeek/lever/internal/imageref"
	"github.com/stevegeek/lever/internal/opsig"
	"github.com/stevegeek/lever/internal/state"
	"github.com/stevegeek/lever/internal/voice"
	"github.com/stevegeek/lever/internal/webpush"
	"github.com/stevegeek/lever/internal/wire"
)

// validate checks one broker.tools entry's shape, failing closed. Whether a
// supervised command is spawnable is a host probe (Tool.checkHost).
func (t Tool) validate() error {
	if !t.Gate.valid() {
		return fmt.Errorf("config: broker tool %q gate %q invalid (want fine|coarse)", t.Name, t.Gate)
	}
	for _, o := range t.Operations {
		if o.Name == "" {
			return fmt.Errorf("config: broker tool %q has an operation with an empty name", t.Name)
		}
		if o.Name == wire.WildcardOp {
			return fmt.Errorf("config: broker tool %q declares operation %q, which is reserved for gate: coarse", t.Name, wire.WildcardOp)
		}
		if err := validateCaveatParam(o.CaveatParam); err != nil {
			return fmt.Errorf("config: broker tool %q operation %q caveat_param: %w", t.Name, o.Name, err)
		}
	}
	if t.Host != "" {
		switch {
		case !t.External:
			return fmt.Errorf("config: broker tool %q sets host but not external (a service-host tool is external; config load sets it)", t.Name)
		case len(t.Command) != 0:
			return fmt.Errorf("config: broker tool %q sets both host and command (a service-host tool runs on that host, not here)", t.Name)
		case t.Backend != "":
			return fmt.Errorf("config: broker tool %q sets both host and backend (the broker derives a service-host tool's address from broker.service_hosts)", t.Name)
		case t.AllowNonLoopback:
			return fmt.Errorf("config: broker tool %q sets allow_non_loopback, which host implies; remove it", t.Name)
		}
		return t.validateGate()
	}
	if !t.External {
		if t.Gate != "" {
			return fmt.Errorf("config: broker tool %q sets gate but is not external (gate applies to external tools only)", t.Name)
		}
		if t.AllowNonLoopback {
			return fmt.Errorf("config: broker tool %q sets allow_non_loopback but is not external (applies to external tools only)", t.Name)
		}
		if len(t.Command) == 0 {
			return fmt.Errorf("config: broker tool %q has no command (a supervised tool needs one; did you mean external: true?)", t.Name)
		}
		// The broker's registry refuses these too, but only once broker
		// serve runs, where apply sees a health timeout, not the reason.
		if t.Backend == "" {
			return fmt.Errorf("config: broker tool %q needs backend (the address its command listens on, host:port[/path])", t.Name)
		}
		// The broker accepts an http:// or https:// backend too.
		rest := strings.TrimPrefix(strings.TrimPrefix(t.Backend, "http://"), "https://")
		if strings.Contains(rest, "://") {
			return fmt.Errorf("config: broker tool %q backend %q: want host:port[/path], optionally after http:// or https://", t.Name, t.Backend)
		}
		hostport, _, _ := strings.Cut(rest, "/")
		host, _, err := net.SplitHostPort(hostport)
		if err != nil {
			return fmt.Errorf("config: broker tool %q backend %q: %v (want host:port[/path])", t.Name, t.Backend, err)
		}
		// The broker passes backend to the command as its listen address, so
		// anything but loopback would put the tool, which trusts the broker's
		// word for who calls it, on the network. Only a literal IP is checked
		// without trusting a resolver, as for external tools.
		if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("config: broker tool %q backend %q is not a literal loopback IP: the broker starts the tool listening there, so anything else would expose it beyond this host (use 127.0.0.1:PORT, keeping any scheme and path)", t.Name, t.Backend)
		}
		if len(t.Operations) == 0 {
			return fmt.Errorf("config: broker tool %q needs operations (the tool calls agents may be granted)", t.Name)
		}
		return nil
	}
	if len(t.Command) != 0 {
		return fmt.Errorf("config: external broker tool %q must not set command (the broker fronts external servers, it does not spawn them)", t.Name)
	}
	if t.Backend == "" {
		return fmt.Errorf("config: external broker tool %q needs backend (the server's own listen address, host:port[/path])", t.Name)
	}
	if err := t.validateExternalBackend(); err != nil {
		return err
	}
	return t.validateGate()
}

// validateGate checks an external tool's operations against its gate.
func (t Tool) validateGate() error {
	if t.EffectiveGate() == GateCoarse {
		if len(t.Operations) != 0 {
			return fmt.Errorf("config: external broker tool %q is gate: coarse and must not declare operations (coarse admits the whole surface; use gate: fine to enumerate)", t.Name)
		}
		if len(t.AllowedValues) != 0 {
			return fmt.Errorf("config: external broker tool %q is gate: coarse and must not declare allowed_values (there are no per-operation params to pin)", t.Name)
		}
		return nil
	}
	if len(t.Operations) == 0 {
		return fmt.Errorf("config: external broker tool %q is gate: fine and needs operations (or set gate: coarse to admit the whole surface)", t.Name)
	}
	return nil
}

// validateExternalBackend confines an external backend to a literal loopback
// IP unless allow_non_loopback is set: the broker proxies host-side, so a
// non-loopback backend would let the jailed agent reach other hosts through
// it. Hostnames (even "localhost") are rejected: only a literal IP can be
// loopback-checked without trusting a resolver.
func (t Tool) validateExternalBackend() error {
	b := t.Backend
	if strings.Contains(b, "://") {
		return fmt.Errorf("config: external broker tool %q backend %q must not carry a scheme (want host:port[/path])", t.Name, b)
	}
	hostport := b
	if i := strings.IndexByte(b, '/'); i >= 0 {
		hostport = b[:i]
	}
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		return fmt.Errorf("config: external broker tool %q backend %q: %v (want host:port[/path])", t.Name, b, err)
	}
	if t.AllowNonLoopback {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("config: external broker tool %q backend %q is not a literal loopback IP — the broker proxies host-side, so a non-loopback backend would let the jailed agent reach other hosts through the broker; set allow_non_loopback: true only if that is exactly what you intend", t.Name, b)
	}
	return nil
}

// validateBackend refuses an unknown backend so nothing is ever silently
// swapped for the default.
func validateBackend(name string) error {
	if name == "" {
		return fmt.Errorf("config: backend is required (valid: %s)", strings.Join(backendNames(), ", "))
	}
	if !knownBackend(name) {
		return fmt.Errorf("config: unknown backend %q (valid: %s)", name, strings.Join(backendNames(), ", "))
	}
	return nil
}

// nameRE: an instance or worker name becomes a jail machine name, a
// container name and a shell token in guest commands.
var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

var diskRE = regexp.MustCompile(`^[0-9]+(MiB|GiB|MB|GB)$`)
var sizeRE = regexp.MustCompile(`^([0-9]+)(MiB|GiB|MB|GB)$`)

func validateDisk(d string) error {
	if d == "" {
		return nil
	}
	if !diskRE.MatchString(d) {
		return fmt.Errorf("config: disk %q invalid (want e.g. 24GiB, 40GiB)", d)
	}
	if _, ok := sizeBytes(d); !ok {
		return fmt.Errorf("config: disk %q is too large", d)
	}
	return nil
}

// sizeBytes reads a memory or disk size as Lima does, which is what the VM
// gets: lever passes the string to Lima unchanged, and Lima parses it with
// go-units RAMInBytes, where MB and GB are binary like MiB and GiB (2GB is
// 2 GiB). A size past int64 is refused, not wrapped.
func sizeBytes(s string) (int64, bool) {
	m := sizeRE.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, false
	}
	unit := map[string]int64{"MiB": 1 << 20, "GiB": 1 << 30, "MB": 1 << 20, "GB": 1 << 30}[m[2]]
	if n > math.MaxInt64/unit {
		return 0, false
	}
	return n * unit, true
}

// validateLimaKeys: nested_virt needs the qemu driver, which lever uses on
// Linux hosts only (vz on darwin).
func validateLimaKeys(a *App, goos string) error {
	if a.Backend != BackendLima {
		for _, k := range []struct {
			key string
			set bool
		}{{"nested_virt", a.NestedVirt}, {"cpus", a.CPUs != 0}, {"memory", a.Memory != ""}, {"guest_kernel", a.GuestKernel != ""}, {"guest_profile", a.GuestProfile != ""}, {"host_swap", a.HostSwap}} {
			if k.set {
				return fmt.Errorf("config: %s is Lima-only; OrbStack manages its own machine resources", k.key)
			}
		}
		return nil
	}
	if a.NestedVirt && goos == "darwin" {
		return fmt.Errorf("config: nested_virt needs the qemu driver on a Linux host; Lima's vz nestedVirtualization is not supported yet")
	}
	switch a.GuestKernel {
	case "", GuestKernelHWE, GuestKernelGA:
	default:
		return fmt.Errorf("config: guest_kernel %q invalid (want %q or %q, or unset: %q with nested_virt, else %q)",
			a.GuestKernel, GuestKernelHWE, GuestKernelGA, GuestKernelHWE, GuestKernelGA)
	}
	switch a.GuestProfile {
	case "", GuestProfileStandard, GuestProfileSmall:
	default:
		return fmt.Errorf("config: guest_profile %q invalid (want %q or %q, or unset: %q)",
			a.GuestProfile, GuestProfileStandard, GuestProfileSmall, GuestProfileStandard)
	}
	if a.CPUs < 0 || a.CPUs > 256 {
		return fmt.Errorf("config: cpus %d out of range (1-256, or unset for the Lima default)", a.CPUs)
	}
	if a.Memory != "" {
		n, ok := sizeBytes(a.Memory)
		if !ok {
			return fmt.Errorf("config: memory %q invalid (want e.g. 8GiB, 24GiB)", a.Memory)
		}
		if n < 2<<30 {
			return fmt.Errorf("config: memory %q too small: at least 2GiB", a.Memory)
		}
	}
	return nil
}

// validateCaveatParam refuses a constraint key map whose binding is
// ambiguous. An empty name binds to an argument the agent names "", and a
// leading "_" is the gateway's own namespace (_capability). A renamed key
// binds only its argument and the gateway refuses a call carrying an argument
// named like the key under case folding, so a key renamed to itself under
// folding, or to another renamed key (a chain, or a cycle), would refuse the
// very argument it is meant to read.
func validateCaveatParam(cp map[string]string) error {
	keys := slices.Sorted(maps.Keys(cp))
	for _, ck := range keys {
		arg := cp[ck]
		switch {
		case ck == "" || arg == "":
			return fmt.Errorf("%q: %q: an empty constraint key or argument name", ck, arg)
		case strings.HasPrefix(ck, "_") || strings.HasPrefix(arg, "_"):
			return fmt.Errorf("%q: %q: names starting with _ are reserved for the broker", ck, arg)
		case ck != arg && strings.EqualFold(ck, arg):
			return fmt.Errorf("%q: %q renames the key to itself under a change of case; write %q: %q", ck, arg, ck, ck)
		}
	}
	for _, ck := range keys {
		arg := cp[ck]
		if ck == arg {
			continue
		}
		for _, other := range keys {
			if other == ck || other == cp[other] || !strings.EqualFold(arg, other) {
				continue
			}
			if strings.EqualFold(cp[other], ck) {
				return fmt.Errorf("%q: %q and %q: %q rename each other (a cycle)", ck, arg, other, cp[other])
			}
			return fmt.Errorf("%q: %q names the renamed key %q (%q: %q); bind each key to its argument directly", ck, arg, other, other, cp[other])
		}
	}
	return nil
}

// toolNameRE: a tool name becomes the /mcp/<name>/ route and a `claude mcp
// add` token, so it must be safe in a URL path and never collide with the
// reserved wildcard op. Underscores are admitted because MCP server names use
// them.
var toolNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// imageRE admits no whitespace or shell metacharacters.
var imageRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/@-]*$`)

var digestRE = regexp.MustCompile(`@[a-z0-9]+:[0-9a-fA-F]{32,}$`)

func (s Security) validateImage(field, ref string) error {
	if !imageRE.MatchString(ref) {
		return fmt.Errorf("config: %s %q has invalid characters", field, ref)
	}
	if len(s.AllowedImageRegistries) > 0 && !registryAllowed(ref, s.AllowedImageRegistries) {
		return fmt.Errorf("config: %s %q is not from an allowed registry (allowed: %s)", field, ref, strings.Join(s.AllowedImageRegistries, ", "))
	}
	if s.RequireImageDigest && !digestRE.MatchString(ref) {
		return fmt.Errorf("config: %s %q must be pinned by digest (…@sha256:<hex>); a mutable tag is not allowed", field, ref)
	}
	return nil
}

// registryAllowed matches whole path components, so "lever.local" does not
// allow "lever.localevil/x".
func registryAllowed(ref string, prefixes []string) bool {
	for _, p := range prefixes {
		if ref == p || strings.HasPrefix(ref, p+"/") {
			return true
		}
	}
	return false
}

// Validate checks the config's shape without touching the host; CheckHost
// does the host probes.
func (a *App) Validate() error {
	if a.IsHub() {
		return a.validateHub()
	}
	if a.Name == "" {
		return fmt.Errorf("config: name is required")
	}
	if !nameRE.MatchString(a.Name) {
		return fmt.Errorf("config: name %q must match %s (it becomes the jail machine name and a shell token)", a.Name, nameRE)
	}
	if err := validateBackend(a.Backend); err != nil {
		return err
	}
	if err := a.validateIdentity(); err != nil {
		return err
	}
	if a.ManagerCN() == operatorName || a.ManagerCN() == brokerName {
		return fmt.Errorf("config: broker.manager_identity %q is reserved — it is a name the broker's audit log gives the host operator or the broker itself", a.ManagerCN())
	}
	if !a.Broker.AutoReenrol.valid() {
		return fmt.Errorf("config: broker.auto_reenrol %q must be one of all|manager|off (or unset = all)", a.Broker.AutoReenrol)
	}
	if err := a.validateBrokerLimits(); err != nil {
		return err
	}
	if err := validateDisk(a.Disk); err != nil {
		return err
	}
	if err := validateLimaKeys(a, runtime.GOOS); err != nil {
		return err
	}
	if a.Tree == "" {
		return fmt.Errorf("config: tree is required")
	}
	if err := a.TreeBackup.validate(); err != nil {
		return err
	}
	if a.Manager.Image != "" {
		if err := a.Security.validateImage("manager.image", a.Manager.Image); err != nil {
			return err
		}
	}
	// manager.allow_ports opens a host-loopback port to the jailed agent. The
	// broker's admin port is unauthenticated and the egress allowlist is the
	// only thing isolating it from the guest, so it must never be listed.
	adminPort := a.EffectiveAdminPort()
	for _, p := range a.Manager.AllowPorts {
		if p == adminPort {
			return fmt.Errorf("config: manager.allow_ports must not include the broker admin port (%d) — this would hand the jailed agent a direct, unauthenticated path to /bootstrap, /revoke, /bump-epoch (the egress allowlist is the only thing isolating the host-loopback admin API from the guest)", adminPort)
		}
	}
	// Nor a first-party tool's backend port: the tool trusts the
	// X-Lever-Caller header the broker sets, so an agent dialling the port
	// directly could name any caller and skip mTLS binding, revocation and
	// audit. The per-boot tool secret is defence in depth, not a reason to
	// open the port.
	for _, t := range a.Broker.Tools {
		if t.External {
			continue
		}
		port, ok := backendPort(t.Backend)
		if !ok {
			continue
		}
		if slices.Contains(a.Manager.AllowPorts, port) {
			return fmt.Errorf("config: manager.allow_ports must not include %d, the backend port of first-party broker tool %q — the jailed agent could dial the tool directly and bypass the broker (mTLS caller binding, per-agent revocation, audit); agents reach a first-party tool only through the broker's /mcp/%s/ route", port, t.Name, t.Name)
		}
	}
	if a.Manager.PromptFile != "" && !confinedRel(a.Manager.PromptFile) {
		return fmt.Errorf("config: manager.prompt_file %q must be a relative path inside the instance root (no \"..\", not absolute)", a.Manager.PromptFile)
	}
	if a.Manager.InstructionsFile != "" && !confinedRel(a.Manager.InstructionsFile) {
		return fmt.Errorf("config: manager.instructions_file %q must be a relative path inside the instance root (no \"..\", not absolute)", a.Manager.InstructionsFile)
	}
	if err := validateImageTar("manager", a.Manager.Image, a.Manager.ImageTar); err != nil {
		return err
	}
	if err := validateClaude("manager", a.Manager.ClaudeSettings, a.Manager.AfterCompactNote); err != nil {
		return err
	}
	if a.Manager.DailyReset != "" {
		if _, err := dailyreset.Parse(a.Manager.DailyReset); err != nil {
			return fmt.Errorf("config: manager.daily_reset: %w", err)
		}
	}
	if err := a.validateResources("manager", a.Manager.Resources); err != nil {
		return err
	}
	if err := validAgentMaxOpen("manager.agent_messages", a.Manager.AgentMessages.MaxOpen); err != nil {
		return err
	}
	if err := a.validateWorkerCap(); err != nil {
		return err
	}
	if err := a.validateMessageQueue(); err != nil {
		return err
	}
	for _, g := range a.Workers {
		if err := a.validateWorker(g); err != nil {
			return err
		}
	}
	if err := a.validateWorkerDirsDisjoint(); err != nil {
		return err
	}
	if err := a.validateManagerReadOnly(); err != nil {
		return err
	}
	if err := a.validateSharedFolders(); err != nil {
		return err
	}
	if err := a.validateImageTarsDistinct(); err != nil {
		return err
	}
	if err := a.validateAgentImagesDistinct(); err != nil {
		return err
	}
	if err := a.validateBroker(); err != nil {
		return err
	}
	// After the broker's llm_auth checks: a mixed instance is named as such.
	if err := a.validateTemplates(); err != nil {
		return err
	}
	if err := a.validateTemplateCaches(); err != nil {
		return err
	}
	if err := a.validateRooms(); err != nil {
		return err
	}
	if err := a.validateHandles(); err != nil {
		return err
	}
	if err := a.validateMemoryFit(); err != nil {
		return err
	}
	if err := a.validateWhisperTools(); err != nil {
		return err
	}
	if err := a.validateTTSTools(); err != nil {
		return err
	}
	if err := a.validateLeverFilesTools(); err != nil {
		return err
	}
	if err := a.validateOperator(); err != nil {
		return err
	}
	if err := a.validateRemote(); err != nil {
		return err
	}
	return nil
}

// backendPort accepts the shapes broker.backendURL accepts. An unparsable
// value is not port-checked; the shape rules live elsewhere.
func backendPort(backend string) (int, bool) {
	if i := strings.Index(backend, "://"); i >= 0 {
		backend = backend[i+3:]
	}
	if i := strings.IndexByte(backend, '/'); i >= 0 {
		backend = backend[:i]
	}
	_, portStr, err := net.SplitHostPort(backend)
	if err != nil {
		return 0, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		return 0, false
	}
	return port, true
}

// managerAlias is reserved: the operator-directive channel resolves it to the
// manager whatever broker.manager_identity says (broker.resolveDirectiveAgent).
const managerAlias = "manager"

// operatorName is the actor the broker's audit log gives the host operator.
// No agent may carry it: its audit lines would read as the operator's.
const operatorName = "operator"

// brokerName is the actor the broker's audit log gives the broker's own
// loops (idle suspend, the max_runtime deadline), which may destroy as the
// operator does. No agent may carry it.
const brokerName = "broker"

// validateWorkerDirsDisjoint: sibling isolation rests on each worker
// mounting only its own subtree, so an overlap would let the outer worker
// read and write the inner one's whole workspace.
func (a *App) validateWorkerDirsDisjoint() error {
	dirs := a.AgentDirs()
	for i, outer := range dirs {
		for j, inner := range dirs {
			if i >= j {
				continue
			}
			// Case-folded, as every other overlap check: APFS ignores case,
			// so work/Proj and work/proj/sub are one tree on macOS.
			if fsutil.RelOverlapFold(outer.Dir, inner.Dir) {
				return fmt.Errorf("config: %s and %s overlap — one is the other, or contains it; "+
					"each worker must mount a subtree no other worker can reach, or it can read and write its sibling's workspace",
					outer, inner)
			}
		}
	}
	return nil
}

func (a *App) validateWorker(g Worker) error {
	if g.Name == "" || g.Dir == "" {
		return fmt.Errorf("config: worker needs name + dir (got %+v)", g)
	}
	if err := validateImageTar(fmt.Sprintf("workers[%s]", g.Name), g.Image, g.ImageTar); err != nil {
		return err
	}
	if !nameRE.MatchString(g.Name) {
		return fmt.Errorf("config: worker name %q must match %s", g.Name, nameRE)
	}
	if err := validAgentMaxOpen(fmt.Sprintf("workers[%s].agent_messages", g.Name), g.AgentMessages.MaxOpen); err != nil {
		return err
	}
	if _, err := g.SessionLimits(); err != nil {
		return fmt.Errorf("config: workers[%s].sessions: %w", g.Name, err)
	}
	if g.Name == a.ManagerCN() {
		return fmt.Errorf("config: worker name %q collides with the manager identity — a worker must not share the manager's CN", g.Name)
	}
	if g.Name == managerAlias {
		// An operator directive aimed at such a worker would reach the
		// manager instead. The ManagerCN check does not cover it when a
		// custom manager_identity moves the CN off this word.
		return fmt.Errorf("config: worker name %q is reserved — it is the alias the operator-directive channel resolves to the manager, so a worker of that name could never be addressed", g.Name)
	}
	if g.Name == operatorName || g.Name == brokerName {
		return fmt.Errorf("config: worker name %q is reserved — it is a name the broker's audit log gives the host operator or the broker itself", g.Name)
	}
	if g.Name == a.Name {
		// The manager's agent name is the app name and the broker routes
		// by name, so messages to such a worker would reach the manager.
		return fmt.Errorf("config: worker name %q collides with the manager agent (the app name) — rename the worker or the app", g.Name)
	}
	if filepath.IsAbs(g.Dir) || strings.HasPrefix(filepath.Clean(g.Dir), "..") {
		return fmt.Errorf("config: worker dir %q must be relative and inside the tree", g.Dir)
	}
	if filepath.Clean(g.Dir) == "." {
		// A "." dir would mount the whole tree into the worker, defeating
		// sibling isolation.
		return fmt.Errorf("config: worker %q dir must be a subdir of the tree, not %q (which collides with the manager's mount root)", g.Name, g.Dir)
	}
	if overlapsManagerSkill(g.Dir) {
		// The worker could write the manager's skill, which the manager
		// reads at every start and contacts' posts are gated on.
		return fmt.Errorf("config: worker %q dir %q overlaps the manager's skill (%s); choose a dir outside it", g.Name, g.Dir, ManagerSkillDir)
	}
	if g.Image != "" {
		if err := a.Security.validateImage(fmt.Sprintf("worker %q image", g.Name), g.Image); err != nil {
			return err
		}
	}
	if g.InstructionsFile != "" && !confinedRel(g.InstructionsFile) {
		return fmt.Errorf("config: worker %q instructions_file %q must be a relative path inside the instance root (no \"..\", not absolute)", g.Name, g.InstructionsFile)
	}
	if g.TaskFile != "" && !confinedRel(g.TaskFile) {
		return fmt.Errorf("config: worker %q task_file %q must be a relative path inside the instance root (no \"..\", not absolute)", g.Name, g.TaskFile)
	}
	if err := validateClaude(fmt.Sprintf("worker %q", g.Name), g.ClaudeSettings, g.AfterCompactNote); err != nil {
		return err
	}
	if err := a.validateWorkerEgress(g); err != nil {
		return err
	}
	return a.validateResources(fmt.Sprintf("worker %q", g.Name), g.Resources)
}

// WorkerEgressClosed reports whether g has no internet, by its own rules or
// by the jail's.
func (a *App) WorkerEgressClosed(g Worker) bool {
	return g.Egress == EgressClosed || a.ClosedInternetEgress()
}

// validateWorkerEgress is validateTemplateEgress for a configured worker.
func (a *App) validateWorkerEgress(g Worker) error {
	switch g.Egress {
	case "":
	case EgressOpen:
		if a.ClosedInternetEgress() {
			return fmt.Errorf("config: worker %q sets egress: open, but the instance's egress is closed; a worker cannot widen the jail (remove the key, or open the instance and close the other workers)", g.Name)
		}
	case EgressClosed:
		if a.EffectiveWorkerLLMAuth(g) != LLMAuthAPIKey {
			return fmt.Errorf("config: worker %q sets egress: closed, which needs llm_auth: api-key: a subscription agent must reach Anthropic itself, and a closed one reaches only the broker", g.Name)
		}
	default:
		return fmt.Errorf("config: worker %q egress %q invalid (want closed|open; unset follows the instance's egress)", g.Name, g.Egress)
	}
	return nil
}

// validateOperator checks the expiry pair even with the channel disabled, so
// a bad pair is caught at load rather than when allowed_signers is later set.
// opsig.MaxExpiry is the ceiling the directive-signing protocol assumes.
func (a *App) validateOperator() error {
	if a.Operator.AllowedSigners != "" && !confinedRel(a.Operator.AllowedSigners) {
		return fmt.Errorf("config: operator: allowed_signers %q must be a relative path inside the instance root (no \"..\", not absolute)", a.Operator.AllowedSigners)
	}
	if a.Operator.DirectiveExpiry < 0 {
		return fmt.Errorf("config: operator: directive_expiry %s must not be negative", a.Operator.DirectiveExpiry)
	}
	if a.Operator.DirectiveExpiryMax < 0 {
		return fmt.Errorf("config: operator: directive_expiry_max %s must not be negative", a.Operator.DirectiveExpiryMax)
	}
	if a.EffectiveDirectiveExpiryMax() > opsig.MaxExpiry {
		return fmt.Errorf("config: operator: directive_expiry_max %s exceeds the 24h hard ceiling", a.EffectiveDirectiveExpiryMax())
	}
	if a.EffectiveDirectiveExpiry() > a.EffectiveDirectiveExpiryMax() {
		return fmt.Errorf("config: operator: directive_expiry %s exceeds directive_expiry_max %s", a.EffectiveDirectiveExpiry(), a.EffectiveDirectiveExpiryMax())
	}
	return nil
}

// renewInterval is the agents' certificate renewal interval (lever-agent
// renew -interval): an api-key agent's LLM token is refreshed only then.
const renewInterval = 12 * time.Hour

// validateBrokerLimits refuses ports outside 1-65535 (0 is "the default"),
// the broker's two listeners on one port, and durations that cannot work.
func (a *App) validateBrokerLimits() error {
	for _, f := range []struct {
		key  string
		port int
	}{{"broker.jail_port", a.Broker.JailPort}, {"broker.admin_port", a.Broker.AdminPort}} {
		if f.port < 0 || f.port > 65535 {
			return fmt.Errorf("config: %s %d is not a TCP port (1-65535, or unset for the default)", f.key, f.port)
		}
	}
	if a.EffectiveJailPort() == a.EffectiveAdminPort() {
		return fmt.Errorf("config: broker.jail_port and broker.admin_port are both %d; the broker listens on each separately", a.EffectiveJailPort())
	}
	for _, p := range a.Manager.AllowPorts {
		if p < 1 || p > 65535 {
			return fmt.Errorf("config: manager.allow_ports lists %d, which is not a TCP port (1-65535)", p)
		}
	}
	if a.Broker.GrantTTL < 0 {
		return fmt.Errorf("config: broker.grant_ttl %s is negative", a.Broker.GrantTTL)
	}
	if a.Broker.TicketTTL < 0 {
		return fmt.Errorf("config: broker.ticket_ttl %s is negative", a.Broker.TicketTTL)
	}
	// An api-key agent's LLM token lives grant_ttl and is refreshed at each
	// renewal: a shorter lifetime leaves the agent without a token for the
	// rest of every cycle.
	if a.Broker.GrantTTL > 0 && a.Broker.GrantTTL <= renewInterval && a.AnyAPIKeyAgent() {
		return fmt.Errorf("config: broker.grant_ttl %s must be longer than the %s certificate renewal while an agent uses llm_auth: api-key (its LLM token is refreshed only at renewal)", a.Broker.GrantTTL, renewInterval)
	}
	return nil
}

// validateRemote rejects a remote block that could not serve safely. It is
// skipped while remote is disabled, so stale settings do not block loading.
func (a *App) validateRemote() error {
	if !a.Remote.Enabled {
		return nil
	}
	if a.Remote.Port < 0 || a.Remote.Port > 65535 {
		return fmt.Errorf("config: remote.port %d is not a TCP port (1-65535, or unset for %d)", a.Remote.Port, DefaultRemotePort)
	}
	rp := a.EffectiveRemotePort()
	if rp == a.EffectiveJailPort() || rp == a.EffectiveAdminPort() {
		return fmt.Errorf("config: remote: port %d collides with a broker listener", rp)
	}
	if slices.Contains(a.Manager.AllowPorts, rp) {
		// A trust boundary, not a bind collision: the proxy believes the
		// identity header only because just the authenticating front reaches
		// it. A port in manager.allow_ports gets an egress ACCEPT from the
		// jail, so any agent could set the header itself and ride the
		// operator's session (every agent's chat and terminal).
		return fmt.Errorf("config: remote: manager.allow_ports lists %d, which is the remote proxy's own port — "+
			"that grant lets any jailed agent reach the proxy directly and forge the %s header "+
			"it trusts, riding the operator's session (every agent's chat and terminal); remove %d from "+
			"manager.allow_ports, or move the proxy with remote.port", rp, a.EffectiveRemoteIdentityHeader(), rp)
	}
	if a.Remote.BaseURL == "" {
		return fmt.Errorf("config: remote: base_url is required when remote is enabled (without it the proxy refuses all requests)")
	}
	u, err := url.Parse(a.Remote.BaseURL)
	if err != nil || !u.IsAbs() || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("config: remote: base_url %q must be an absolute https URL", a.Remote.BaseURL)
	}
	if err := a.checkHubOrigins(); err != nil {
		return err
	}
	if err := validRemoteIdentityHeader(a.EffectiveRemoteIdentityHeader()); err != nil {
		return err
	}
	if err := a.validateRemoteBind(); err != nil {
		return err
	}
	seen := map[string]string{}
	for _, u := range a.Remote.AllowedUsers {
		au := u.Login
		if err := validRemoteLogin(au); err != nil {
			return err
		}
		if err := a.validRemoteUserTier(u); err != nil {
			return err
		}
		// A person id lowercases the login (ids.Person), so two entries
		// that differ only in case would be one person while the proxy
		// treats them as two logins.
		key := strings.ToLower(au)
		if prev, dup := seen[key]; dup {
			return fmt.Errorf("config: remote: allowed_users lists %q and %q, which lever treats as the same login (it lowercases logins); keep one", prev, au)
		}
		seen[key] = au
	}
	if len(a.Remote.LoginsWithTier(TierOperator)) == 0 {
		return fmt.Errorf("config: remote: allowed_users needs an operator login (an entry without tier, or tier: operator): the chat page and every chat in it belong to a verified login")
	}
	am := a.Remote.AgentMessages
	if am.FollowUpAfter != 0 && (am.FollowUpAfter < time.Hour || am.FollowUpAfter > 720*time.Hour) {
		return fmt.Errorf("config: remote: agent_messages.follow_up_after %v; use 1h to 720h (or leave it out for %v)", am.FollowUpAfter, DefaultAgentFollowUpAfter)
	}
	if err := validAgentMaxOpen("remote: agent_messages", am.MaxOpen); err != nil {
		return err
	}
	if am.MaxChars < 0 || am.MaxChars > MaxAgentMaxChars {
		return fmt.Errorf("config: remote: agent_messages.max_chars %d; use 1 to %d (or leave it out for %d)", am.MaxChars, MaxAgentMaxChars, DefaultAgentMaxChars)
	}
	if am.Enabled && len(a.Remote.LoginsWithTier(TierContact)) == 0 {
		return fmt.Errorf("config: remote: agent_messages is enabled but allowed_users has no tier: contact entry; agents message only contacts")
	}
	if lf := a.Remote.LabelsFile; lf != "" {
		if strings.Contains(lf, `\`) || path.Clean(lf) != lf || lf == "." || !filepath.IsLocal(filepath.FromSlash(lf)) {
			return fmt.Errorf("config: remote: labels_file %q must be a clean path relative to tree (no leading /, no ..)", lf)
		}
		if err := a.validLabelsFileOwner(lf); err != nil {
			return err
		}
	}
	if a.Remote.Push.Enabled {
		if err := validPushSubject(a.Remote.Push.Subject); err != nil {
			return err
		}
	}
	if th := a.Remote.Push.TestHosts; len(th) > 0 {
		if !a.Remote.Push.Enabled {
			return fmt.Errorf("config: remote: push.test_hosts is set but push is off — drop it")
		}
		if _, err := webpush.ParseTestHosts(strings.Join(th, ",")); err != nil {
			return fmt.Errorf("config: remote: push.test_hosts: each entry must be 127.0.0.1:<port> (TEST ONLY): %v", err)
		}
	}
	fl := a.Remote.Files
	if fl.MaxBytes < 0 || fl.MaxBytes > MaxFilesMaxBytes {
		return fmt.Errorf("config: remote: files.max_bytes %d; use 1 to %d (or leave it out for %d)", fl.MaxBytes, MaxFilesMaxBytes, DefaultFilesMaxBytes)
	}
	seenExt := map[string]bool{}
	for _, e := range fl.Extensions {
		if !filesExtRE.MatchString(e) {
			return fmt.Errorf("config: remote: files.extensions %q: lowercase letters and digits only, 1 to 10, no dot", e)
		}
		if slices.Contains(filesActiveExts, e) {
			return fmt.Errorf("config: remote: files.extensions %q is active content a browser runs; share it inside a zip", e)
		}
		if seenExt[e] {
			return fmt.Errorf("config: remote: files.extensions lists %q twice", e)
		}
		seenExt[e] = true
	}
	if fl.Enabled {
		// A worker mounted inside the manager's exchange would read and write
		// the manager's files. Case-folded: the tree may be on a
		// case-insensitive filesystem.
		for _, w := range a.Workers {
			if fsutil.RelOverlapFold(w.Dir, chatfiles.Dir) {
				return fmt.Errorf("config: remote: files is on, and worker %q dir %q overlaps %s, the manager's file exchange; move the worker", w.Name, w.Dir, chatfiles.Dir)
			}
		}
		for _, e := range a.Manager.ReadOnly {
			if fsutil.RelOverlapFold(e, chatfiles.Dir) {
				return fmt.Errorf("config: remote: files is on, and manager.read_only %q covers %s: the manager could not write the files it shares", e, chatfiles.Dir)
			}
		}
	}
	return a.validateVoice()
}

// validateVoice: the socket must match a whisper tool in broker.tools only
// when there is one, since the tool may also be run by hand.
func (a *App) validateVoice() error {
	v := a.Remote.Voice
	if v.MaxSeconds < 0 || v.MaxSeconds > MaxVoiceMaxSeconds {
		return fmt.Errorf("config: remote: voice.max_seconds %d; use 1 to %d (or leave it out for %d)", v.MaxSeconds, MaxVoiceMaxSeconds, DefaultVoiceMaxSeconds)
	}
	if !v.ReadAloud.valid() {
		return fmt.Errorf("config: remote: voice.read_aloud %q; use device, server or off", v.ReadAloud)
	}
	if !v.Enabled {
		return nil
	}
	if err := a.validateSpeech(); err != nil {
		return err
	}
	if v.Socket == "" {
		return fmt.Errorf("config: remote: voice.socket is required when voice is on: the -dictate-socket of the lever-tool-whisper entry in broker.tools")
	}
	if err := voice.CheckSocketPath(v.Socket); err != nil {
		return fmt.Errorf("config: remote: voice.socket: %w", err)
	}
	tools := a.WhisperTools()
	if len(tools) == 0 {
		return nil
	}
	w, ok := a.VoiceTool()
	if !ok {
		var names []string
		for _, t := range tools {
			names = append(names, fmt.Sprintf("%s (-dictate-socket %s)", t.Name, t.Socket))
		}
		return fmt.Errorf("config: remote: voice.socket %s is not the -dictate-socket of any whisper tool in broker.tools: %s; set them to the same path",
			v.Socket, strings.Join(names, ", "))
	}
	if a.EffectiveVoiceMaxSeconds() > w.EffectiveMaxSeconds() {
		return fmt.Errorf("config: remote: voice.max_seconds %d is more than broker tool %q's -max-seconds %d, which would refuse such a clip",
			a.EffectiveVoiceMaxSeconds(), w.Name, w.EffectiveMaxSeconds())
	}
	return nil
}

// validateSpeech: the socket must match a tts tool in broker.tools only when
// there is one, since the tool may also be run by hand.
func (a *App) validateSpeech() error {
	v := a.Remote.Voice
	if a.EffectiveReadAloud() != ReadAloudServer {
		return nil
	}
	if v.SpeakSocket == "" {
		return fmt.Errorf("config: remote: voice.speak_socket is required with read_aloud: server: the -speak-socket of the lever-tool-tts entry in broker.tools")
	}
	if err := voice.CheckSocketPath(v.SpeakSocket); err != nil {
		return fmt.Errorf("config: remote: voice.speak_socket: %w", err)
	}
	if v.SpeakSocket == v.Socket {
		return fmt.Errorf("config: remote: voice.speak_socket is voice.socket, the dictation socket; give lever-tool-tts its own")
	}
	tools := a.TTSTools()
	if len(tools) == 0 {
		return nil
	}
	if _, ok := a.SpeechTool(); !ok {
		var names []string
		for _, t := range tools {
			names = append(names, fmt.Sprintf("%s (-speak-socket %s)", t.Name, t.Socket))
		}
		return fmt.Errorf("config: remote: voice.speak_socket %s is not the -speak-socket of any tts tool in broker.tools: %s; set them to the same path",
			v.SpeakSocket, strings.Join(names, ", "))
	}
	return nil
}

func validPushSubject(s string) error {
	bad := fmt.Errorf("config: remote: push.subject %q must be mailto:<address> or an https URL (push services use it to contact this sender)", s)
	if s == "" || len(s) > 200 {
		return bad
	}
	for _, c := range []byte(s) {
		if c <= ' ' || c >= 0x7f {
			return bad
		}
	}
	if addr, ok := strings.CutPrefix(s, "mailto:"); ok {
		local, domain, found := strings.Cut(addr, "@")
		if !found || local == "" || domain == "" || strings.ContainsAny(addr, ",;?<>\"") || strings.Contains(domain, "@") {
			return bad
		}
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return bad
	}
	return nil
}

var filesExtRE = regexp.MustCompile(`^[a-z0-9]{1,10}$`)

// filesActiveExts are types a browser renders or runs. Downloads are
// attachments with nosniff and a sandbox CSP; refusing these too keeps one
// mistake in those headers from serving a page on lever's origin.
var filesActiveExts = []string{"html", "htm", "xhtml", "shtml", "svg", "js", "mjs", "xml"}

// validAgentMaxOpen refuses a max_open outside 1 to MaxAgentMaxOpen (0 is
// unset).
func validAgentMaxOpen(where string, n int) error {
	if n < 0 || n > MaxAgentMaxOpen {
		return fmt.Errorf("config: %s.max_open %d; use 1 to %d (or leave it out for the default, %d: one message and one reminder)", where, n, MaxAgentMaxOpen, DefaultAgentMaxOpen)
	}
	return nil
}

func (a *App) validRemoteUserTier(u RemoteUser) error {
	switch u.EffectiveTier() {
	case TierOperator:
		if len(u.Agents) > 0 {
			return fmt.Errorf("config: remote: allowed_users %q is an operator, which reaches every agent; remove its agents list, or set tier: contact", u.Login)
		}
		if len(u.See) > 0 {
			return fmt.Errorf("config: remote: allowed_users %q is an operator, which sees every agent; remove its see list", u.Login)
		}
		return nil
	case TierContact:
	default:
		return fmt.Errorf("config: remote: allowed_users %q has tier %q; use operator or contact", u.Login, u.Tier)
	}
	if len(u.Agents) == 0 {
		return fmt.Errorf("config: remote: allowed_users %q is a contact and must list its agents (agents: [<worker>, ...])", u.Login)
	}
	seen := map[string]bool{}
	for _, name := range u.Agents {
		if !a.knownAgent(name) {
			return fmt.Errorf("config: remote: allowed_users %q lists agent %q, which is not a declared worker or the manager (%s)", u.Login, name, a.Name)
		}
		if seen[name] {
			return fmt.Errorf("config: remote: allowed_users %q lists agent %q twice", u.Login, name)
		}
		seen[name] = true
	}
	seenSee := map[string]bool{}
	for _, name := range u.See {
		if !a.knownAgent(name) {
			return fmt.Errorf("config: remote: allowed_users %q lists agent %q in see, which is not a declared worker or the manager (%s)", u.Login, name, a.Name)
		}
		if slices.Contains(u.Agents, name) {
			return fmt.Errorf("config: remote: allowed_users %q lists agent %q in both agents and see; keep it in one", u.Login, name)
		}
		if seenSee[name] {
			return fmt.Errorf("config: remote: allowed_users %q lists agent %q twice in see", u.Login, name)
		}
		seenSee[name] = true
	}
	return nil
}

// validLabelsFileOwner refuses a labels file someone other than the manager
// would write: whoever writes it sets the text contacts see beside every
// agent's name. It must not be inside a worker's directory or the host's own
// directories (.lever, the state directory), which hold host-written secrets.
// Compared without case for case-insensitive filesystems. Not
// Unicode-normalised: both sides are operator-written config, not agent
// input.
func (a *App) validLabelsFileOwner(lf string) error {
	inside := func(p, dir string) bool {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
		return p == dir || strings.HasPrefix(p, dir+"/")
	}
	for _, d := range a.AgentDirs() {
		if c := filepath.ToSlash(filepath.Clean(d.Dir)); c != "." && inside(lf, c) {
			return fmt.Errorf("config: remote: labels_file %q is inside %s; that agent would write the labels contacts see — keep it outside every agent's dir", lf, d)
		}
	}
	for _, part := range strings.Split(lf, "/") {
		if strings.EqualFold(part, ".lever") || strings.EqualFold(part, state.DirName) {
			return fmt.Errorf("config: remote: labels_file %q is inside %s, a host directory; keep it in the manager's part of the tree", lf, part)
		}
	}
	if a.dir != "" {
		stateDir := filepath.ToSlash(filepath.Join(a.dir, state.DirName))
		if inside(filepath.ToSlash(filepath.Join(a.Tree, lf)), stateDir) {
			return fmt.Errorf("config: remote: labels_file %q is inside the state directory %s, a host directory", lf, stateDir)
		}
	}
	return nil
}

func (a *App) knownAgent(name string) bool {
	return name == a.Name || slices.ContainsFunc(a.Workers, func(w Worker) bool { return w.Name == name })
}

// validateRemoteBind accepts the proxy's listen address only where the jail
// cannot reach it: the proxy believes whatever identity header arrives, so
// anything that can connect is, to the proxy, the front.
//
// Loopback is reached from the jail only through the host alias, and
// validateRemote refuses the proxy port in manager.allow_ports. A
// non-loopback address must be one the jail's egress chain drops in every
// posture (egress.DroppedForJail); under open egress any agent could dial a
// public one and forge the header. The egress chain is not persisted in the
// guest, but apply and up apply it before starting any agent. Everyone else
// is the operator's host firewall, which lever cannot see.
//
// The wildcard is refused unless allow_wildcard_bind acknowledges it. A
// hostname is refused: the address it names can change after the check.
func (a *App) validateRemoteBind() error {
	if a.Remote.AllowWildcardBind && !a.RemoteBindWildcard() {
		return fmt.Errorf("config: remote: allow_wildcard_bind is set, but bind is %q, not 0.0.0.0 or \"::\" — drop it", a.EffectiveRemoteBind())
	}
	b := a.EffectiveRemoteBind()
	ip := net.ParseIP(b)
	switch {
	case ip == nil:
		return fmt.Errorf("config: remote: bind %q must be an IP address (no hostname: the address a name resolves to can change after this check)", b)
	case ip.IsLoopback():
		return nil
	case ip.IsUnspecified():
		if a.EffectiveRemoteIdentityHeader() == DefaultRemoteIdentityHeader {
			// The wildcard listens on the tailnet address too, and no
			// acknowledgement can make a forgeable Tailscale-User-Login safe.
			return fmt.Errorf("config: remote: bind %q listens on every host address, this host's tailnet address included, and "+
				"identity_header is %s: any tailnet peer could connect directly, bypassing `tailscale serve`, and set that header "+
				"to any login. allow_wildcard_bind cannot accept that; keep the loopback bind and use `tailscale serve`", b, DefaultRemoteIdentityHeader)
		}
		if !a.Remote.AllowWildcardBind {
			return fmt.Errorf("config: remote: bind %q listens on every host address, public ones included — anything that reaches "+
				"any of them can set %s to any login, and a public address is reachable from the jail under open egress. Bind "+
				"the one private address the front dials, or set allow_wildcard_bind: true to accept this", b, a.EffectiveRemoteIdentityHeader())
		}
		return nil
	case !egress.DroppedForJail(ip):
		return fmt.Errorf("config: remote: bind %s is not an address the jail's egress rules drop, so a jailed agent could dial "+
			"the proxy directly and set %s to any login; bind a private (RFC 1918, CGNAT, link-local or ULA) address "+
			"the front dials, or 127.0.0.1", b, a.EffectiveRemoteIdentityHeader())
	case ip.To4() == nil && ip.IsLinkLocalUnicast():
		// fe80::/10 is only listenable with a zone ("fe80::1%eth0"), which
		// ParseIP (and so this check) does not accept.
		return fmt.Errorf("config: remote: bind %s is an IPv6 link-local address, which cannot be listened on without an "+
			"interface zone; bind a ULA, RFC 1918 or CGNAT address instead", b)
	case a.EffectiveRemoteIdentityHeader() == DefaultRemoteIdentityHeader && inTailnetRange(ip):
		// Any tailnet peer could connect directly, not through `tailscale
		// serve`, which is what sets and overwrites the header.
		return fmt.Errorf("config: remote: bind %s is a tailnet address, and identity_header is %s: any tailnet peer could connect "+
			"to it directly and set that header to any login. Keep the default loopback bind and publish it with "+
			"`tailscale serve`, which sets the header", b, DefaultRemoteIdentityHeader)
	}
	return nil
}

// tailnetRanges are the ranges Tailscale assigns node addresses in.
var tailnetRanges = []string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"}

func inTailnetRange(ip net.IP) bool {
	for _, c := range tailnetRanges {
		if _, n, err := net.ParseCIDR(c); err == nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

// refusedIdentityHeaders are headers the proxy must never take a login from:
// each is set by the browser or by any hop rather than overwritten by the
// front alone, so trusting it would let a browser or an appending hop choose
// the identity.
var refusedIdentityHeaders = []string{
	// Tailscale's display name and avatar: set by `tailscale serve`, but
	// chosen by the user and not unique, so never an identity.
	"Tailscale-User-Name", "Tailscale-User-Profile-Pic",
	"Authorization", "Proxy-Authorization", "Cookie", "Set-Cookie",
	"Host", "Origin", "Referer", "Forwarded", "Via",
	"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "X-Forwarded-Prefix", "X-Real-Ip",
	"Connection", "Keep-Alive", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
	"Content-Length", "Content-Type", "User-Agent",
	"X-Api-Key", "X-Goog-Iap-Jwt-Assertion",
}

// refusedIdentityHeaderPrefixes: Sec-* is browser fetch metadata,
// Access-Control-* is CORS, and X-Forwarded-User-* is a hop's header any
// earlier hop can append to.
var refusedIdentityHeaderPrefixes = []string{"Sec-", "X-Forwarded-User-", "Access-Control-"}

// validRemoteIdentityHeader takes h in canonical form.
func validRemoteIdentityHeader(h string) error {
	if h == "" {
		return fmt.Errorf("config: remote: identity_header is empty")
	}
	for i := 0; i < len(h); i++ {
		if !isHeaderTokenChar(h[i]) {
			return fmt.Errorf("config: remote: identity_header %q is not a valid HTTP header name", h)
		}
	}
	if strings.Contains(h, "_") {
		// Some proxies map "_" to "-", so a client could send X_Login and
		// have a hop deliver it as X-Login next to the front's.
		return fmt.Errorf("config: remote: identity_header %q contains \"_\"; proxies drop or rewrite such headers inconsistently, "+
			"so a client-sent variant could reach the proxy as the front's header — use \"-\"", h)
	}
	for _, r := range refusedIdentityHeaders {
		if strings.EqualFold(h, r) {
			return fmt.Errorf("config: remote: identity_header %q is refused: it carries a browser credential, routing, a "+
				"user-chosen display value, or an identity the proxy strips — not a unique login only the front sets", h)
		}
	}
	for _, p := range refusedIdentityHeaderPrefixes {
		if len(h) >= len(p) && strings.EqualFold(h[:len(p)], p) {
			return fmt.Errorf("config: remote: identity_header %q is refused: %s* headers are set by the browser or by "+
				"any hop, never a login only the front sets", h, p)
		}
	}
	return nil
}

// isHeaderTokenChar: RFC 9110 tchar.
func isHeaderTokenChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

// validRemoteLogin: an entry is compared exactly with the front's header
// value, so it must be one login. The proxy
// refuses a comma-joined header value outright, so such an entry could never
// match.
func validRemoteLogin(l string) error {
	if strings.TrimSpace(l) == "" {
		return fmt.Errorf("config: remote: allowed_users contains an empty entry")
	}
	for _, r := range l {
		// A login is part of a person's id ("<instance>/<login>", split at
		// the first "/") and of a room key ("dm:<agent>:<login>"). ASCII
		// only: a lookalike letter or a hidden format character (Cf, all
		// non-ASCII) must not make two logins that read the same.
		if r == ',' || r == '/' || r == ':' || r <= ' ' || r >= 0x7f {
			return fmt.Errorf("config: remote: allowed_users entry %q must be a single login: printable ASCII only, no commas, slashes, colons or whitespace", l)
		}
	}
	// The login becomes part of a person id (ids.Person lower-cases it), so
	// it must pass the one login rule of package ids.
	if !utf8.ValidString(l) || !ids.ValidLogin(strings.ToLower(l)) {
		return fmt.Errorf("config: remote: allowed_users entry %q is not a login a person id can carry "+
			"(no \"/\", \":\", hidden characters or invalid UTF-8, at most %d bytes)", l, ids.MaxLogin)
	}
	return nil
}

// validateBroker fails closed on capability-config mistakes. A worker with no
// grants is fine: default deny.
func (a *App) validateBroker() error {
	if !a.Broker.LLMAuth.valid() {
		return fmt.Errorf("config: broker.llm_auth %q invalid (want subscription|api-key)", a.Broker.LLMAuth)
	}
	if !a.Manager.LLMAuth.valid() {
		return fmt.Errorf("config: manager.llm_auth %q invalid (want subscription|api-key)", a.Manager.LLMAuth)
	}
	for _, g := range a.Workers {
		if !g.LLMAuth.valid() {
			return fmt.Errorf("config: worker %s llm_auth %q invalid (want subscription|api-key)", g.Name, g.LLMAuth)
		}
	}
	// Mixed instances are unsupported: the OAuth credential is one jail-wide
	// secret and egress is jail-wide, so a subscription agent would put
	// the real token and open egress into the api-key agents' containers.
	// Resolved modes are compared, so a default that disagrees with a worker
	// override is caught too.
	if a.mixedLLMAuth() {
		return fmt.Errorf("config: llm_auth is mixed across the instance (both api-key and subscription agents) — this is unsupported; an instance must be uniformly api-key or uniformly subscription (see security-model-credentials.md §6.1)")
	}
	if !a.Egress.valid() {
		return fmt.Errorf("config: egress %q invalid (want open|closed)", a.Egress)
	}
	if a.Egress == EgressClosed {
		if _, anySub := a.llmAuthModes(); anySub {
			return fmt.Errorf("config: egress: closed requires every agent to be api-key (a subscription agent needs direct internet to reach Anthropic)")
		}
	}
	if a.AnyAPIKeyAgent() {
		switch {
		case a.Broker.APIKeyFile == "" && a.Broker.OAuthTokenFile == "":
			return fmt.Errorf("config: broker.api_key_file (a Console key) or broker.oauth_token_file (a Claude subscription token) is required when llm_auth is api-key")
		case a.Broker.APIKeyFile != "" && a.Broker.OAuthTokenFile != "":
			return fmt.Errorf("config: set one of broker.api_key_file and broker.oauth_token_file, not both: the /llm proxy sends one credential upstream")
		}
	} else if a.Broker.OAuthTokenFile != "" {
		return fmt.Errorf("config: broker.oauth_token_file is for api-key agents, which reach the model through the broker; in subscription mode the token is manager.credential_file")
	}
	if err := a.validateServiceHosts(); err != nil {
		return err
	}
	return a.validateBrokerGrants()
}

func (a *App) validateBrokerGrants() error {
	toolOps := map[string]map[string]bool{}
	// opKeys is, for an operation that declares its params, the constraint
	// keys a token for it may carry (the mint-time rule): a grant's values
	// may name only those.
	opKeys := map[[2]string]map[string]bool{}
	// llm is a reserved pseudo-tool: the broker's /llm proxy.
	toolOps[wire.ReservedLLMTool] = map[string]bool{wire.ReservedLLMOp: true}
	for _, t := range a.Broker.Tools {
		if t.Name == "" {
			return fmt.Errorf("config: broker.tools entry has empty name")
		}
		if !toolNameRE.MatchString(t.Name) {
			return fmt.Errorf("config: broker tool name %q must match %s (it becomes the /mcp/%s/ tool route and a claude mcp add token)", t.Name, toolNameRE, t.Name)
		}
		if _, dup := toolOps[t.Name]; dup {
			return fmt.Errorf("config: duplicate broker tool %q", t.Name)
		}
		if err := t.validate(); err != nil {
			return err
		}
		ops := map[string]bool{}
		if t.External && t.EffectiveGate() == GateCoarse {
			ops[wire.WildcardOp] = true
		}
		for _, o := range t.Operations {
			ops[o.Name] = true
			if len(o.Params) > 0 {
				keys := map[string]bool{}
				for _, k := range o.Params {
					keys[k] = true
				}
				for k := range o.CaveatParam {
					keys[k] = true
				}
				opKeys[[2]string{t.Name, o.Name}] = keys
			}
		}
		toolOps[t.Name] = ops
	}
	agents := map[string]bool{a.ManagerCN(): true}
	for _, g := range a.Workers {
		agents[g.Name] = true
	}
	for _, t := range a.Templates {
		agents[TemplateRefPrefix+t.Name] = true
	}
	checkCap := func(who, tool, op string) error {
		ops, ok := toolOps[tool]
		if !ok {
			return fmt.Errorf("config: %s grants tool %q which is not a declared broker.tool", who, tool)
		}
		if !ops[op] {
			if op == wire.WildcardOp {
				return fmt.Errorf("config: %s grants op %q on tool %q, but the wildcard is honored only for a gate: coarse external tool", who, op, tool)
			}
			return fmt.Errorf("config: %s grants %q on tool %q which has no such operation", who, op, tool)
		}
		return nil
	}
	checkAgentGrants := func(who string, obtain []Grant, delegate []DelegateGrant) error {
		seenGrant := map[[2]string]bool{} // value: the first listing had values
		for _, g := range obtain {
			if err := checkCap(who+".obtain", g.Tool, g.Op); err != nil {
				return err
			}
			k := [2]string{g.Tool, g.Op}
			if had, dup := seenGrant[k]; dup && (had || len(g.Values) > 0) {
				return fmt.Errorf("config: %s.obtain lists %s.%s twice and one has values; list it once", who, g.Tool, g.Op)
			}
			if _, dup := seenGrant[k]; !dup {
				seenGrant[k] = len(g.Values) > 0
			}
			if err := checkGrantValues(who+".obtain "+g.Tool+"."+g.Op, g.Values); err != nil {
				return err
			}
			if keys := opKeys[[2]string{g.Tool, g.Op}]; keys != nil {
				for k := range g.Values {
					if !keys[k] {
						return fmt.Errorf("config: %s.obtain %s.%s: values.%s is not a parameter of that operation, so no token could carry it", who, g.Tool, g.Op, k)
					}
				}
			}
			if g.Tool == wire.ReservedLLMTool && len(g.Values) > 0 {
				return fmt.Errorf("config: %s.obtain: the llm grant takes no values", who)
			}
		}
		for _, d := range delegate {
			if err := checkCap(who+".delegate", d.Tool, d.Op); err != nil {
				return err
			}
			for _, to := range d.To {
				if !agents[to] {
					if _, ok := templateRef(to); ok {
						return fmt.Errorf("config: %s delegates to %q, which names no declared template", who, to)
					}
					return fmt.Errorf("config: %s delegates to %q which is not a declared agent (name a template's instances as template:<name>)", who, to)
				}
			}
		}
		return nil
	}
	if err := checkAgentGrants("manager", a.Manager.Obtain, a.Manager.Delegate); err != nil {
		return err
	}
	for _, g := range a.Workers {
		if err := checkAgentGrants("worker "+g.Name, g.Obtain, g.Delegate); err != nil {
			return err
		}
	}
	for _, t := range a.Templates {
		if err := checkAgentGrants("template "+t.Name, t.Obtain, t.Delegate); err != nil {
			return err
		}
	}
	return nil
}

// checkGrantValues validates the values: of one obtain grant: a few keys,
// each with a few non-empty values, no key empty, no value twice.
func checkGrantValues(who string, values map[string][]string) error {
	if len(values) > maxGrantValueKeys {
		return fmt.Errorf("config: %s: values lists %d keys; at most %d", who, len(values), maxGrantValueKeys)
	}
	for k, vs := range values {
		switch {
		case k == "":
			return fmt.Errorf("config: %s: values has an empty key", who)
		case len(vs) == 0:
			return fmt.Errorf("config: %s: values.%s lists no value (a key with no value would allow nothing); remove it or list the values", who, k)
		case len(vs) > maxGrantValues:
			return fmt.Errorf("config: %s: values.%s lists %d values; at most %d", who, k, len(vs), maxGrantValues)
		}
		seen := map[string]bool{}
		for _, v := range vs {
			switch {
			case v == "" || len(v) > maxGrantValueLen:
				return fmt.Errorf("config: %s: values.%s has an empty or over-long value (at most %d bytes)", who, k, maxGrantValueLen)
			case seen[v]:
				return fmt.Errorf("config: %s: values.%s lists %q twice", who, k, v)
			}
			seen[v] = true
		}
	}
	return nil
}

// validateImageTar: the archive is host-only boot material, root-confined
// like prompt_file, and is matched by tag, so it needs an image that is not
// digest-pinned.
func validateImageTar(who, image, tar string) error {
	if tar == "" {
		return nil
	}
	if !confinedRel(tar) {
		return fmt.Errorf("config: %s.image_tar %q must be a relative path inside the instance root (no \"..\", not absolute)", who, tar)
	}
	if image == "" {
		return fmt.Errorf("config: %s.image_tar %q needs %s.image — the archive is matched against the image's tag (a worker with no image inherits the manager's image and its tar)", who, tar, who)
	}
	if strings.Contains(image, "@") {
		return fmt.Errorf("config: %s.image_tar %q cannot ship a digest-pinned image (%s): a docker archive is matched by tag, not by manifest digest", who, tar, image)
	}
	return nil
}

// validateAgentImagesDistinct: two configured refs that the jail's podman
// holds under one name (x and lever.local/x, or x:1 and
// docker.io/library/x:1) would each re-tag it on load, and one of the agents
// would run the other's image.
func (a *App) validateAgentImagesDistinct() error {
	from := map[string]string{}
	check := func(ref string) error {
		for _, name := range imageref.Names(ref) {
			if prev, ok := from[name]; ok && prev != ref {
				return fmt.Errorf("config: images %q and %q are both held in the jail as %s; name one image one way", prev, ref, name)
			}
		}
		for _, name := range imageref.Names(ref) {
			from[name] = ref
		}
		return nil
	}
	if err := check(a.ManagerImage()); err != nil {
		return err
	}
	for _, g := range a.workerShapes() {
		if err := check(a.WorkerImage(g)); err != nil {
			return err
		}
	}
	return nil
}

// validateImageTarsDistinct: bring-up loads each distinct ref once, so a
// second archive for the same ref would be silently ignored.
func (a *App) validateImageTarsDistinct() error {
	src := map[string]string{}
	check := func(ref, tar string) error {
		if ref == "" || tar == "" {
			return nil
		}
		if prev, ok := src[ref]; ok && prev != tar {
			return fmt.Errorf("config: image %q is shipped from two archives (%q and %q); one image ref must come from one image_tar", ref, prev, tar)
		}
		src[ref] = tar
		return nil
	}
	if err := check(a.ManagerImage(), a.Manager.ImageTar); err != nil {
		return err
	}
	for _, g := range a.workerShapes() {
		if g.Image == "" {
			continue
		}
		if err := check(a.WorkerImage(g), g.ImageTar); err != nil {
			return err
		}
	}
	return nil
}

// ManagerSkillDir is the manager's lever skill directory, relative to the
// tree.
const ManagerSkillDir = ".claude/skills/lever-operator"

// overlapsManagerSkill reports whether the tree-relative dir is the
// manager's skill directory, a directory inside it, or one of its parents
// (.claude, .claude/skills). It compares without case: the tree can sit
// on a case-insensitive filesystem, where .Claude is .claude.
func overlapsManagerSkill(dir string) bool {
	d := strings.ToLower(filepath.ToSlash(filepath.Clean(dir)))
	skill := strings.ToLower(ManagerSkillDir)
	return d == skill || strings.HasPrefix(d, skill+"/") || strings.HasPrefix(skill, d+"/")
}

// SizeBytes is a memory or disk size as Lima reads it, in bytes.
func SizeBytes(s string) (int64, bool) { return sizeBytes(s) }
