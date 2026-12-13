package apply

import (
	"maps"

	"github.com/stevegeek/lever/internal/conduit"
	"github.com/stevegeek/lever/internal/config"
)

// AgentGatewayPort is lever-agent's plaintext gateway in every agent
// (agent.LocalGatewayAddr). Anything that reaches it acts as the agent,
// with the agent's capabilities, so no tunnel or SSH forward may.
const AgentGatewayPort = 8462

// ConduitPolicy is the conduit restriction lever starts the hub with on a
// scion that has the controls: SSH off (`lever ssh` is gone, stage 3),
// lever's own listener in the agent denied to every tunnel and forward, and
// no SSH socket forwarding. The hub holds no agent record from stage 3, so
// conduit reaches no agent either way.
func ConduitPolicy(app *config.App) conduit.Policy {
	return conduit.Policy{
		DisableSSH:                 true,
		DenyPorts:                  []int{AgentGatewayPort},
		DisableSSHSocketForwarding: true,
	}.Normalized()
}

// HubEnv is the env of every hub start: HubAuthEnv, plus ConduitPolicy's when
// the jail's scion has the conduit controls. A scion without them would ignore
// the policy, so lever never relies on it there and keeps conduit off.
func HubEnv(instanceID, keyFingerprint string, app *config.App, conduitControls bool) map[string]string {
	env := HubAuthEnv(instanceID, keyFingerprint)
	if conduitControls {
		maps.Copy(env, ConduitPolicy(app).HubEnv())
	}
	return env
}
