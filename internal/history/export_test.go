package history

// SetBeforeMove runs f after a commit is built and before the branch moves to it.
func (s *Store) SetBeforeMove(f func()) { s.beforeMove = f }

// Dir returns the store folder.
func (s *Store) Dir() string { return s.dir }
