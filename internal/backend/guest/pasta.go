package guest

import (
	"strconv"
	"strings"
)

// pastaDropInPath is a drop-in so lever never clobbers a base
// containers.conf.
const pastaDropInPath = "$HOME/.config/containers/containers.conf.d/10-lever-pasta.conf"

// pastaDropInModern is for a pasta with --map-host-loopback (passt 2024-08
// and later). lever adds no pasta options. podman adds its own: --no-map-gw
// (the same as --map-host-loopback none, so no address in an agent's netns
// is translated to the guest's loopback, where the hub listens), and from
// podman 5.3 --map-guest-addr 169.254.1.2, which is translated to the
// guest's own non-loopback address. That address reaches no hub (the hub
// binds 127.0.0.1 only, scion.HubBindHost) and the egress chain drops it in
// both postures (192.168/16 on Lima; the closed posture's loopback ACCEPT
// admits only 127.0.0.0/8 and ::1). Spike S1: agents still reach the broker
// through the host alias and DNS behaves as before.
const pastaDropInModern = `[network]
default_rootless_network_cmd = "pasta"
pasta_options = []
`

// pastaDropInGateway is for an older pasta (Ubuntu 24.04's passt 2024-02-20,
// under podman 4.9) with no --map-host-loopback. podman 4.9 passes
// --no-map-gw itself unless told --map-gw; lever writes it as well, so the
// gateway is never translated to the guest's loopback even if podman's
// default changes. The script picks this drop-in only when the installed
// pasta's help lists --no-map-gw, and the option is a plain flag, so podman
// passing it a second time is harmless. -4 keeps pasta IPv4-only, as before.
const pastaDropInGateway = `[network]
default_rootless_network_cmd = "pasta"
pasta_options = ["-4", "--no-map-gw"]
`

// Exit statuses of pastaDropInScript.
const (
	pastaExitUnknown = 3 // no pasta, or one lever does not know
	pastaExitLive    = 4 // the drop-in would change while containers run
)

// pastaLiveFix ends both of the script's live-change refusals on stderr.
// The caller recognises the refusal by it as well as by pastaExitLive: the
// exit status reached lever as 1 through Lima's shell in a live run.
const pastaLiveFix = "run lever stop, then lever up"

// pastaDropInScript writes the podman drop-in that matches the guest's pasta,
// deciding in the guest from `pasta --help`. Agents run in their own pasta
// netns, which keeps each container's 127.0.0.1 private. Both drop-ins set
// default_rootless_network_cmd because podman 4.9 defaults to slirp4netns.
// The script fails (exit 3) rather than leave agents on slirp4netns or write
// options the installed pasta rejects.
//
// A running container keeps the pasta process, and so the address
// translation, it started with: a new drop-in reaches only containers
// started after it. Before 2.0 agents ran with --map-host-loopback
// 169.254.1.2 (the hub on the guest's loopback), and an agent the
// migration could not move off scion (a refused record check, a suspend
// that timed out) keeps running in that container. So when the drop-in
// would change while any container of the run user runs, or podman cannot
// say, the script changes nothing and fails (exit 4): the operator powers
// the jail off (`lever stop`), which ends every container, and runs
// `lever up` again. An unchanged drop-in is left alone.
func pastaDropInScript() string {
	var b strings.Builder
	b.WriteString(`set -e
if ! command -v pasta >/dev/null 2>&1; then
  echo "lever: the guest has no pasta (package passt); agents need it for their own network namespace" >&2
  exit ` + strconv.Itoa(pastaExitUnknown) + `
fi
help=$(pasta --help 2>&1 || true)
mkdir -p "$HOME/.config/containers/containers.conf.d"
dropin="` + pastaDropInPath + `"
next="$dropin.lever-new"
case "$help" in
*--map-host-loopback*)
  cat > "$next" <<'LEVER_EOF'
`)
	b.WriteString(pastaDropInModern)
	b.WriteString(`LEVER_EOF
  ;;
*--no-map-gw*)
  cat > "$next" <<'LEVER_EOF'
`)
	b.WriteString(pastaDropInGateway)
	b.WriteString(`LEVER_EOF
  ;;
*)
  echo "lever: the guest's pasta is of a version lever does not know (no --map-host-loopback or --no-map-gw in its help)" >&2
  exit ` + strconv.Itoa(pastaExitUnknown) + `
  ;;
esac
if [ -e "$dropin" ] && ! cmp -s "$next" "$dropin"; then
  if ! running=$(timeout 60 podman ps -q); then
    rm -f "$next"
    echo "lever: the pasta drop-in changes, and podman could not list the running containers; ` + pastaLiveFix + `" >&2
    exit ` + strconv.Itoa(pastaExitLive) + `
  fi
  if [ -n "$running" ]; then
    rm -f "$next"
    echo "lever: the pasta drop-in changes, but containers are running with the old one (they keep its network mapping until they end); ` + pastaLiveFix + `" >&2
    exit ` + strconv.Itoa(pastaExitLive) + `
  fi
fi
mv -f "$next" "$dropin"
`)
	return b.String()
}
