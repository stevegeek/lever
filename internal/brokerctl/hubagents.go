package brokerctl

import (
	"github.com/stevegeek/lever/internal/hubapi"
	"github.com/stevegeek/lever/internal/proc"
	"github.com/stevegeek/lever/internal/scion"
	"github.com/stevegeek/lever/internal/state"
)

// HubJailTransport is the Hub REST transport, run in the jail with the
// controller PAT: the hub binds the jail's loopback and the Lima template
// suppresses guest-to-host forwards, so a host-side call could not reach
// it. The PAT is read per call so a re-mint is picked up.
func HubJailTransport(jr proc.Runner, st state.State) *hubapi.JailCurl {
	return &hubapi.JailCurl{
		Runner:  jr,
		BaseURL: scion.DefaultHubEndpoint,
		Token:   func() string { t, _ := st.LoadControllerPAT(); return t },
	}
}
