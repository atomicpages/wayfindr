package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/atomicpages/wayfindr/internal/store"
)

// eventColumns are the columns an event is read by, in the order scanEvent
// reads them. The ids are cast to text, as a row scans them; so is detail,
// whose jsonb text is its own key order.
const eventColumns = `id::text AS id, user_id::text AS user_id, at, kind, connector, subject,
	definition_hash, previous_definition_hash, detail::text`

// RecordEvents implements store.Store. One transaction, so a batch is
// written whole or not at all. Each ID is minted here, a UUIDv7, so that it
// orders with at, as a call's does. At is truncated to the millisecond, as
// SQLite stores it.
func (s *Store) RecordEvents(ctx context.Context, events []store.Event) error {
	if err := store.CheckEvents(events); err != nil {
		return fmt.Errorf("record events: %w", err)
	}

	if len(events) == 0 {
		return nil
	}

	tx, err := s.pool.Begin(ctx)

	if err != nil {
		return fmt.Errorf("record events: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	for _, e := range events {
		id, err := uuid.NewV7()

		if err != nil {
			return fmt.Errorf("record events: new id: %w", err)
		}

		if _, err := tx.Exec(ctx, `INSERT INTO events
			(id, user_id, at, kind, connector, subject, definition_hash, previous_definition_hash, detail)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			id.String(), e.UserID, e.At.Truncate(time.Millisecond), string(e.Kind), e.Connector, e.Subject,
			nullableBytes(e.DefinitionHash), nullableBytes(e.PreviousDefinitionHash), jsonArg(e.Detail)); err != nil {
			return fmt.Errorf("record events: %w", err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("record events: commit: %w", err)
	}

	return nil
}

// jsonArg is s as an argument for a jsonb column: the JSON text itself, and
// NULL when s is empty, which is no detail. A string is sent as it is,
// never marshalled, so an object stays an object.
func jsonArg(s string) any {
	if s == "" {
		return nil
	}

	return s
}

// listEventsSQL lists the user's events that match the filters, newest
// first, with ties on at going to the newer id. $1 is the user, $2 the
// lower bound on at (NULL for none), and $3 and $4 keep only the listed
// connectors and kinds when non-empty. $5 limits.
const listEventsSQL = `SELECT ` + eventColumns + `
	FROM events
	WHERE user_id = $1
	  AND ($2::timestamptz IS NULL OR at >= $2)
	  AND (coalesce(cardinality($3::text[]), 0) = 0 OR connector = ANY($3::text[]))
	  AND (coalesce(cardinality($4::text[]), 0) = 0 OR kind = ANY($4::text[]))
	ORDER BY at DESC, id DESC
	LIMIT $5`

// ListEvents implements store.Store.
func (s *Store) ListEvents(ctx context.Context, f store.EventFilter) ([]store.Event, error) {
	if f.Limit <= 0 {
		return nil, errors.New("list events: limit must be positive")
	}

	var since *time.Time

	if !f.Since.IsZero() {
		since = &f.Since
	}

	rows, err := s.pool.Query(ctx, listEventsSQL, f.UserID, since, f.Connectors, kindNames(f.Kinds), f.Limit)

	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}

	defer rows.Close()

	var events []store.Event

	for rows.Next() {
		e, err := scanEvent(rows)

		if err != nil {
			return nil, fmt.Errorf("list events: %w", err)
		}

		events = append(events, e)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}

	return events, nil
}

// kindNames is kinds as the text they are stored as.
func kindNames(kinds []store.EventKind) []string {
	names := make([]string, len(kinds))

	for i, k := range kinds {
		names[i] = string(k)
	}

	return names
}

// scanEvent reads one row of eventColumns.
func scanEvent(row rowScanner) (store.Event, error) {
	var (
		e      store.Event
		kind   string
		detail *string
	)

	if err := row.Scan(&e.ID, &e.UserID, &e.At, &kind, &e.Connector, &e.Subject,
		&e.DefinitionHash, &e.PreviousDefinitionHash, &detail); err != nil {
		return store.Event{}, err
	}

	e.Kind = store.EventKind(kind)
	e.Detail = deref(detail)

	return e, nil
}

// PruneEvents implements store.Store.
func (s *Store) PruneEvents(ctx context.Context, userID string, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM events WHERE user_id = $1 AND at < $2`, userID, before)

	if err != nil {
		return 0, fmt.Errorf("prune events: %w", err)
	}

	return tag.RowsAffected(), nil
}

// PruneToolVersions implements store.Store. Every reference is a plain
// equality on user, connector, and hash, which the reference indexes of
// 0019_events.sql serve; an event's two hashes are two lookups, one per
// index.
func (s *Store) PruneToolVersions(ctx context.Context, userID string, retiredBefore time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM tool_versions
		WHERE user_id = $1 AND retired_at IS NOT NULL AND retired_at < $2
		  AND NOT EXISTS (SELECT 1 FROM calls c
			WHERE c.user_id = tool_versions.user_id AND c.connector = tool_versions.connector
			  AND c.definition_hash = tool_versions.definition_hash)
		  AND NOT EXISTS (SELECT 1 FROM events e
			WHERE e.user_id = tool_versions.user_id AND e.connector = tool_versions.connector
			  AND e.definition_hash = tool_versions.definition_hash)
		  AND NOT EXISTS (SELECT 1 FROM events e
			WHERE e.user_id = tool_versions.user_id AND e.connector = tool_versions.connector
			  AND e.previous_definition_hash = tool_versions.definition_hash)`,
		userID, retiredBefore.Truncate(time.Millisecond))

	if err != nil {
		return 0, fmt.Errorf("prune tool versions: %w", err)
	}

	return tag.RowsAffected(), nil
}
