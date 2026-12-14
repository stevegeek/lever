package podmanrt

import (
	"fmt"
	"slices"
)

// MigrationPending reports whether the upgrade from Lever 1.x
// (lever-upgrade-1x import) is still to finish moving the agents: the
// records file's gate is not "done" (an absent file is pending). The import
// runs again while it is.
func (r *Runtime) MigrationPending() (bool, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return false, err
	}
	return f.Migration != MigrationDone, nil
}

// AgentMigrated reports whether agent's lifecycle verbs may run: the gate
// is done, or the import has started (partial) and agent is not among the
// agents it has still to move. agent "" is a new agent (a spawn before its
// name is drawn): it needs only an import that has started.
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

// BeginMigration records the agents a migration is to move, every one the
// hub still holds a record of: each waits (gate partial), adopted or not,
// until ReleaseMigrated takes it off the list once its hub record is gone,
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
			if !slices.Contains(unmoved, n) {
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

// ReleaseMigrated takes agent off the gate's unmoved list. The migration
// calls it only once the hub's delete of the agent's record is confirmed:
// the hub's delete revokes every credential it issued the agent, so an
// agent whose verbs open holds no hub credential that still works.
func (r *Runtime) ReleaseMigrated(agent string) error {
	if err := CheckName(agent); err != nil {
		return err
	}
	return r.c.Store.Update(func(f *File) error {
		f.Unmoved = slices.DeleteFunc(f.Unmoved, func(n string) bool { return n == agent })
		return nil
	})
}

// Unmoved is the agents the migration has still to move, while it is not
// done: each is refused every verb until it is moved.
func (r *Runtime) Unmoved() ([]string, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return nil, err
	}
	if f.Migration == MigrationDone {
		return nil, nil
	}
	return slices.Clone(f.Unmoved), nil
}
