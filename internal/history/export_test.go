package history

// SetBeforeMove runs f after a commit is built and before the branch moves to it.
func (s *Store) SetBeforeMove(f func()) { s.beforeMove = f }
