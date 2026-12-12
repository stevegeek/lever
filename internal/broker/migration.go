package broker

import (
	"errors"
	"net/http"

	"github.com/stevegeek/lever/internal/agentrt"
)

// migrationRefusal is what every worker and spawned agent lifecycle verb
// answers while the agents' move off scion is pending.
const migrationRefusal = "busy: workers and spawned agents are being moved off scion; run `lever up` to finish the upgrade, then try again"

// migrationReady refuses a lifecycle verb with 503 while the one-time move
// of the agents off scion has not finished (DispatchConfig.MigrationPending).
// An unreadable gate refuses too. It changes nothing.
func (b *Broker) migrationReady(w http.ResponseWriter, actor, verb, name string) bool {
	if b.migrationPending == nil {
		return true
	}
	pending, err := b.migrationPending()
	switch {
	case err != nil:
		b.audit("worker", actor, "error", verb+" "+name+": reading the migration gate: "+err.Error())
	case pending:
		b.audit("worker", actor, "deny", verb+" "+name+": the agents' move off scion is pending")
	default:
		return true
	}
	refuse(w, ReasonBusy, migrationRefusal, http.StatusServiceUnavailable)
	return false
}

// refuseMigrationErr answers err with migrationReady's 503 when the runtime
// refused for the same reason, and reports whether it did.
func (b *Broker) refuseMigrationErr(w http.ResponseWriter, actor, verb, name string, err error) bool {
	if !errors.Is(err, agentrt.ErrMigrationPending) {
		return false
	}
	b.audit("worker", actor, "deny", verb+" "+name+": the agents' move off scion is pending")
	refuse(w, ReasonBusy, migrationRefusal, http.StatusServiceUnavailable)
	return true
}
