package podmanrt

// MigrationPending reports whether the one-time move of the agents off
// scion is still to finish: the records file's gate is not "done" (an
// absent file is pending). Every lifecycle verb but Adopt and Delete is
// refused meanwhile.
func (r *Runtime) MigrationPending() (bool, error) {
	f, err := r.c.Store.Load()
	if err != nil {
		return false, err
	}
	return f.Migration != MigrationDone, nil
}

// SetMigrationDone writes the gate "done". Only the migration calls it,
// once no agent is left to move.
func (r *Runtime) SetMigrationDone() error {
	return r.c.Store.Update(func(f *File) error {
		f.Migration = MigrationDone
		return nil
	})
}
