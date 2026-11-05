package catalog

// Waiters reports how many Sync calls wait on the rerun queued for
// connector, so a test can release a blocked run once its callers have
// joined.
//
// The lister's gate cannot stand in: a caller joins the rerun inside Sync
// without touching the lister, so only the Syncer can tell that it has.
func Waiters(s *Syncer, connector string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flights[job{connector: connector}]
	if !ok || f.next == nil {
		return 0
	}
	return f.next.waiters
}
