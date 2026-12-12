package podmanrt

import (
	"fmt"
	"slices"
)

// MigrationPending reports whether the one-time move of the agents off
// scion is still to finish: the records file's gate is not "done" (an
// absent file is pending). The migration runs again while it is.
func (r *Runtime) MigrationPending() (bool, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return false, err
	}
	return f.Migration != MigrationDone, nil
}

// AgentMigrated reports whether agent's lifecycle verbs may run: the gate
// is done, or a migration read the hub and agent is not among the agents
// it has still to move. agent "" is a new agent (a spawn before its name
// is drawn): it needs only a migration that has read the hub.
func (r *Runtime) AgentMigrated(agent string) (bool, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return false, err
	}
	return f.migrated(agent), nil
}

func (f File) migrated(agent string) bool {
	switch f.Migration {
	case MigrationDone:
		return true
	case MigrationPartial:
		return !slices.Contains(f.Unmoved, agent)
	}
	return false
}

// gate is ErrMigrationPending, naming agent, when agent must wait for the
// migration.
func (f File) gate(agent string) error {
	if f.migrated(agent) {
		return nil
	}
	return fmt.Errorf("%w (agent %q)", ErrMigrationPending, agent)
}

// BeginMigration records the agents a migration found on the hub: names
// without a record wait (gate partial) until Adopt takes them off the list
// or the gate is done. Each run replaces the list. A done gate is left.
func (r *Runtime) BeginMigration(names []string) error {
	for _, n := range names {
		if err := CheckName(n); err != nil {
			return err
		}
	}
	return r.c.Store.Update(func(f *File) error {
		if f.Migration == MigrationDone {
			return nil
		}
		unmoved := []string{}
		for _, n := range names {
			if f.index(n) < 0 && !slices.Contains(unmoved, n) {
				unmoved = append(unmoved, n)
			}
		}
		slices.Sort(unmoved)
		f.Migration, f.Unmoved = MigrationPartial, unmoved
		return nil
	})
}

// SetMigrationDone writes the gate "done". Only the migration calls it,
// once no agent is left to move.
func (r *Runtime) SetMigrationDone() error {
	return r.c.Store.Update(func(f *File) error {
		f.Migration, f.Unmoved = MigrationDone, nil
		return nil
	})
}
