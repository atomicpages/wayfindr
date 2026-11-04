package sqlite

import "database/sql"

// DB exposes the store's connection pool to the external test package, so
// tests can inspect per-connection settings without a production accessor.
func DB(s *Store) *sql.DB { return s.db }
