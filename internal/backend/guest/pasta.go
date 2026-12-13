package guest

import "strings"

// pastaDropInPath is a drop-in so lever never clobbers a base
// containers.conf.
const pastaDropInPath = "$HOME/.config/containers/containers.conf.d/10-lever-pasta.conf"

// pastaDropInModern is for a pasta with --map-host-loopback (passt 2024-08
// and later). It maps nothing: no address in an agent's netns leads to the
// guest's loopback, where the hub listens, so no agent can open a connection
// to the hub (stage 3; spike S1 showed agents still reach the broker through
// the host alias and DNS behaves as before).
const pastaDropInModern = `[network]
default_rootless_network_cmd = "pasta"
pasta_options = []
`

// pastaDropInGateway is for an older pasta (Ubuntu 24.04's passt 2024-02-20,
// under podman 4.9) with no --map-host-loopback. podman 4.9 passes
// --no-map-gw itself, so the gateway does not lead to the guest's loopback
// either. -4 keeps pasta IPv4-only, as before.
const pastaDropInGateway = `[network]
default_rootless_network_cmd = "pasta"
pasta_options = ["-4"]
`

// pastaDropInScript writes the podman drop-in that matches the guest's pasta,
// deciding in the guest from `pasta --help`. Agents run in their own pasta
// netns, which keeps each container's 127.0.0.1 private. Both drop-ins set
// default_rootless_network_cmd because podman 4.9 defaults to slirp4netns.
// The script fails (exit 3) rather than leave agents on slirp4netns or write
// options the installed pasta rejects.
func pastaDropInScript() string {
	var b strings.Builder
	b.WriteString(`set -e
if ! command -v pasta >/dev/null 2>&1; then
  echo "lever: the guest has no pasta (package passt); agents need it for their own network namespace" >&2
  exit 3
fi
help=$(pasta --help 2>&1 || true)
mkdir -p "$HOME/.config/containers/containers.conf.d"
case "$help" in
*--map-host-loopback*)
  cat > "` + pastaDropInPath + `" <<'LEVER_EOF'
`)
	b.WriteString(pastaDropInModern)
	b.WriteString(`LEVER_EOF
  ;;
*--no-map-gw*)
  cat > "` + pastaDropInPath + `" <<'LEVER_EOF'
`)
	b.WriteString(pastaDropInGateway)
	b.WriteString(`LEVER_EOF
  ;;
*)
  echo "lever: the guest's pasta is of a version lever does not know (no --map-host-loopback or --no-map-gw in its help)" >&2
  exit 3
  ;;
esac
`)
	return b.String()
}
