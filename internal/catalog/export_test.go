package catalog

// Waiters reports how many Sync calls wait on the rerun queued for
// connector, so a test can release a blocked run once its callers have
// joined.
func Waiters(s *Syncer, connector string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.flights[job{connector: connector}]
	if !ok || f.next == nil {
		return 0
	}
	return f.next.waiters
}
