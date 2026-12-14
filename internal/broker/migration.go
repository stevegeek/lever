package broker

import (
	"errors"
	"net/http"

	"github.com/stevegeek/lever/internal/agentrt"
)

// migrationRefusal is what a lifecycle verb answers for an agent the
// upgrade from 1.x has still to move (podmanrt's records file gate, held by
// lever-upgrade-1x import): name, or "" for a new agent (a spawn).
func migrationRefusal(name string) string {
	if name == "" {
		return "busy: the upgrade from Lever 1.x has not finished; run `lever-upgrade-1x import`, then try again"
	}
	return "busy: agent " + name + " has not been moved by the upgrade from Lever 1.x yet; run `lever-upgrade-1x import` to finish it"
}

// migrationReady refuses a lifecycle verb on name with 503 while the
// migration has still to move it (DispatchConfig.AgentMigrated). name ""
// is a new agent. An unreadable gate refuses too. It changes nothing.
func (b *Broker) migrationReady(w http.ResponseWriter, actor, verb, name string) bool {
	if b.agentMigrated == nil {
		return true
	}
	what := name
	if what == "" {
		what = "a new agent"
	}
	ok, err := b.agentMigrated(name)
	switch {
	case err != nil:
		b.audit("worker", actor, "error", verb+" "+what+": reading the migration gate: "+err.Error())
	case !ok:
		b.audit("worker", actor, "deny", verb+" "+what+": its move by the upgrade is pending")
	default:
		return true
	}
	refuse(w, ReasonBusy, migrationRefusal(name), http.StatusServiceUnavailable)
	return false
}

// refuseMigrationErr answers err with migrationReady's 503 when the runtime
// refused for the same reason, and reports whether it did.
func (b *Broker) refuseMigrationErr(w http.ResponseWriter, actor, verb, name string, err error) bool {
	if !errors.Is(err, agentrt.ErrMigrationPending) {
		return false
	}
	b.audit("worker", actor, "deny", verb+" "+name+": its move by the upgrade is pending")
	refuse(w, ReasonBusy, migrationRefusal(name), http.StatusServiceUnavailable)
	return true
}
