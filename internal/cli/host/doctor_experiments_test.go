package host

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/state"
)

func TestCheckHubExperiments(t *testing.T) {
	pinned := &state.HubExperimentsRecord{Off: pinnedOffNames(), Asked: pinnedOffNames(), Revision: 2, PinnedAt: time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name    string
		known   scopeKnownFunc
		rec     *state.HubExperimentsRecord
		hub     func(h *fakeExperimentsHub)
		wantOK  bool
		warn    bool
		wantSub string
	}{
		{name: "pinned and off", known: knowsExperiments(true), rec: pinned, wantOK: true, wantSub: "pinned off by lever on 2026-10-13T12:00:00Z"},
		{name: "federation is read from the record", known: knowsExperiments(true), rec: pinned, wantOK: true,
			wantSub: "(hub.conduit, hub.artifacts, hub.triggers); hub.chat_thread_groups, federation.project_visitors, hub.attachment_artifacts, hub.port_view, hub.conduit_deliver, hub.agent_plugins, hub.agent_delegation, hub.async_agent_start, hub.github_triggers, hub.exec_schedules, hub.exec_containers, hub.system_one, hub.code_span_mentions, hub.agent_secrets, lifecycle.idle_suspend, hub.suspend_screen, hub.message_policies, web.decisions, hub.runtime_orphan_reconcile, hub.reincarnate_harness_switch, hub.custom_default_user_role, hub.command_requests, hub.template_drift_warning, hub.agent_move_bundle, tokenomics.usage_ledger, tokenomics.token_budgets, tokenomics.trajectory_capture, lifecycle.never_suspend, hub.artifacts_transfer, hub.decision_retention, hub.mcp_server, hub.large_uploads, agent_policy.telemetry_enforcement, agent_policy.limit_ceilings, agent_policy.duration_backstop, hub.artifacts_review_requests, hub.flat_runtime_brokers, hub.scim_provisioning, hub.jira_integration, hub.jira_triggers, project.template_bundles, project.applications, git.project_ssh_key, scm.multi_provider, hub.github_extra_repos, web.chat_reactions, hub.conversation_lifecycle, hub.workspace_migration, hub.message_delivery_status, hub.public_ingress, tokenomics.analytics_export, tokenomics.cloud_logging_usage_forwarder, hub.rule_proposals, hub.chat_triggers, hub.trigger_fire_reclaim, hub.system_one_evaluate, hub.system_one_batching, hub.native_suspend, tokenomics.pricing pinned off on the same apply, which no route can show"},
		{name: "triggers live", known: knowsExperiments(true), rec: pinned,
			hub: func(h *fakeExperimentsHub) { h.overrides["hub.triggers"] = true }, wantSub: "hub.triggers on at the hub"},
		{name: "an older lever never asked for the new ones", known: knowsExperiments(true),
			rec:    &state.HubExperimentsRecord{Off: newScionPinned, Asked: append(slices.Clone(newScionPinned), threadGroupsExperiment), PinnedAt: time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)},
			wantOK: true, warn: true, wantSub: "never looked for hub.triggers, hub.github_triggers"},
		{name: "conduit live", known: knowsExperiments(true), rec: pinned,
			hub: func(h *fakeExperimentsHub) { h.overrides["hub.conduit"] = true }, wantSub: "hub.conduit on at the hub"},
		{name: "artifacts live, never pinned", known: knowsExperiments(true),
			hub: func(h *fakeExperimentsHub) { h.overrides["hub.artifacts"] = true }, wantSub: "hub.artifacts on at the hub"},
		{name: "live although the jail's scion says it has none", known: knowsExperiments(false),
			hub: func(h *fakeExperimentsHub) { h.overrides["hub.conduit"] = true }, wantSub: "hub.conduit on"},
		{name: "never pinned", known: knowsExperiments(true), wantOK: true, warn: true, wantSub: "off by scion's default only"},
		{name: "recorded not applicable, scion now has them", known: knowsExperiments(true),
			rec: &state.HubExperimentsRecord{NotApplicable: true}, wantOK: true, warn: true, wantSub: "not pinned them off"},
		{name: "older scion", known: knowsExperiments(false), wantOK: true, wantSub: "has no hub experiments"},
		{name: "older scion, recorded not applicable", known: knowsExperiments(false),
			rec: &state.HubExperimentsRecord{NotApplicable: true}, wantOK: true, wantSub: "has no hub experiments"},
		{name: "hub registers none", known: knowsExperiments(true), rec: &state.HubExperimentsRecord{Asked: pinnedOffNames(), Revision: 1},
			wantOK: true, wantSub: "registers none"},
		{name: "an older lever's pin", known: knowsExperiments(true),
			rec:    &state.HubExperimentsRecord{Off: []string{"hub.conduit", "hub.artifacts"}, Revision: 2},
			wantOK: true, warn: true, wantSub: "never looked for hub.chat_thread_groups, federation.project_visitors"},
		{name: "older scion registers only two", known: knowsExperiments(true),
			rec:    &state.HubExperimentsRecord{Off: []string{"hub.conduit", "hub.artifacts"}, Asked: pinnedOffNames(), Revision: 2},
			wantOK: true, wantSub: "pinned off by lever"},
		{name: "thread groups served once graduated", known: knowsExperiments(true), rec: pinned,
			hub: func(h *fakeExperimentsHub) { h.served = []string{"/api/v1/thread-groups"} }, wantOK: true, wantSub: "pinned off by lever"},
		{name: "hub down", known: knowsExperiments(true), rec: pinned,
			hub: func(h *fakeExperimentsHub) { h.probeErr = errors.New("connection refused") }, wantOK: true, wantSub: "not checked"},
		{name: "controller PAT refused", known: knowsExperiments(true), rec: pinned,
			hub: func(h *fakeExperimentsHub) { h.probeStatus = 401 }, wantSub: "could not probe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := state.ForConfig(t.TempDir())
			if tc.rec != nil {
				if err := st.SaveHubExperimentsRecord(*tc.rec); err != nil {
					t.Fatal(err)
				}
			}
			h := newFakeExperimentsHub()
			if tc.hub != nil {
				tc.hub(h)
			}
			r := checkHubExperiments(context.Background(), st, false, tc.known, &hubapi.Client{T: h})
			if r.name != "scion conduit and artifacts" {
				t.Fatalf("row name = %q", r.name)
			}
			if r.ok != tc.wantOK || !strings.Contains(r.detail, tc.wantSub) {
				t.Fatalf("row = %+v, want ok=%v detail~%q", r, tc.wantOK, tc.wantSub)
			}
			if isWarn := r.ok && r.fix != ""; isWarn != tc.warn {
				t.Fatalf("warning = %v, want %v: %+v", isWarn, tc.warn, r)
			}
			if !r.ok && r.fix == "" {
				t.Fatalf("a failed row needs a fix: %+v", r)
			}
			if strings.Contains(r.detail, " on at the hub") && !strings.Contains(r.fix, "`lever apply`") {
				t.Fatalf("live fix = %q, want the apply repair", r.fix)
			}
		})
	}
}

func TestCheckHubExperimentsCorruptRecord(t *testing.T) {
	st := state.ForConfig(t.TempDir())
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(st.HubExperiments(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := checkHubExperiments(context.Background(), st, false, knowsExperiments(true), &hubapi.Client{T: newFakeExperimentsHub()})
	if r.ok || !strings.Contains(r.fix, "hub-experiments.json") {
		t.Fatalf("row = %+v, want a failure naming the record", r)
	}
}

type runtimeHub struct {
	status int
	body   string
	err    error
}

func (h runtimeHub) Do(_ context.Context, method, path string) (int, []byte, error) {
	if method != "GET" || path != "/api/v1/system/runtime" {
		return 404, nil, nil
	}
	return h.status, []byte(h.body), h.err
}

func TestCheckHubRuntime(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hub     runtimeHub
		wantOK  bool
		wantSub string
	}{
		{"podman", runtimeHub{status: 200, body: `{"detected":"podman","configured":"podman","available":true}`}, true, "podman"},
		{"switched by an agent", runtimeHub{status: 200, body: `{"configured":"docker"}`}, false, `"docker", not podman`},
		{"unset", runtimeHub{status: 200, body: `{"configured":""}`}, false, `"", not podman`},
		{"refused", runtimeHub{status: 401, body: `{}`}, false, "could not read it"},
		{"hub down", runtimeHub{err: errors.New("connection refused")}, true, "not checked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := checkHubRuntime(context.Background(), &hubapi.Client{T: tc.hub})
			if r.name != "hub container runtime" || r.ok != tc.wantOK || !strings.Contains(r.detail, tc.wantSub) {
				t.Fatalf("row = %+v, want ok=%v detail~%q", r, tc.wantOK, tc.wantSub)
			}
			if !r.ok && r.fix == "" {
				t.Fatalf("a failed row needs a fix: %+v", r)
			}
		})
	}
}
