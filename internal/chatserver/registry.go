package chatserver

import (
	"slices"

	"github.com/stevegeek/lever/v2/internal/identity"
)

// MaxInstances is how many instances one server serves; it is also the
// bound the store cache is shared by.
const MaxInstances = 64

// StateApproved is the state hello reports to a caller a central server
// serves.
const StateApproved = "approved"

// Registry is who a central server serves: its served list, fixed for the
// server's life. Handshakes, the records' trust and the pin keys read it.
type Registry struct {
	pins []identity.Pin
}

// newRegistry is the registry of pins, which must have passed
// identity.CheckPins.
func newRegistry(pins []identity.Pin) *Registry {
	return &Registry{pins: slices.Clone(pins)}
}

// Pins is every instance the server serves.
func (r *Registry) Pins() []identity.Pin { return r.pins }
