package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/atomicpages/wayfindr/internal/store"
)

// eventColumns are the columns an event is read by, in the order scanEvent
// reads them.
const eventColumns = `id, user_id, at, kind, connector, subject, definition_hash, previous_definition_hash, detail`

// RecordEvents implements store.Store. One transaction, so a batch is
// written whole or not at all. Each ID is minted here, a UUIDv7, so that it
// orders with at, as a call's does.
func (s *Store) RecordEvents(ctx context.Context, events []store.Event) error {
	if err := store.CheckEvents(events); err != nil {
		return fmt.Errorf("record events: %w", err)
	}

	if len(events) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)

	if err != nil {
		return fmt.Errorf("record events: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	for _, e := range events {
		id, err := uuid.NewV7()

		if err != nil {
			return fmt.Errorf("record events: new id: %w", err)
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO events
			(id, user_id, at, kind, connector, subject, definition_hash, previous_definition_hash, detail)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id.String(), e.UserID, e.At.UnixMilli(), string(e.Kind), e.Connector, e.Subject,
			nullBytes(e.DefinitionHash), nullBytes(e.PreviousDefinitionHash), nullString(e.Detail)); err != nil {
			return fmt.Errorf("record events: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("record events: commit: %w", err)
	}

	return nil
}

// listEventsSQL lists the user's events that match the filters, newest
// first, with ties on at going to the newer id. ?1 is the user, ?2 the
// lower bound on at (0 for none), ?3, a JSON array, keeps only its
// connectors when ?4 is not 0, and ?5 with ?6 do the same for the kinds. ?7
// limits.
const listEventsSQL = `SELECT ` + eventColumns + `
	FROM events
	WHERE user_id = ?1
	  AND (?2 = 0 OR at >= ?2)
	  AND (?4 = 0 OR connector IN (SELECT value FROM json_each(?3)))
	  AND (?6 = 0 OR kind IN (SELECT value FROM json_each(?5)))
	ORDER BY at DESC, id DESC
	LIMIT ?7`

// ListEvents implements store.Store.
func (s *Store) ListEvents(ctx context.Context, f store.EventFilter) ([]store.Event, error) {
	if f.Limit <= 0 {
		return nil, errors.New("list events: limit must be positive")
	}

	var since int64 // 0: no lower bound

	if !f.Since.IsZero() {
		since = f.Since.UnixMilli()
	}

	rows, err := s.db.QueryContext(ctx, listEventsSQL, f.UserID, since,
		jsonArray(f.Connectors), len(f.Connectors),
		jsonArray(kindNames(f.Kinds)), len(f.Kinds),
		f.Limit)

	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}

	defer func() { _ = rows.Close() }()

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
		at     int64
		kind   string
		detail sql.NullString
	)

	if err := row.Scan(&e.ID, &e.UserID, &at, &kind, &e.Connector, &e.Subject,
		&e.DefinitionHash, &e.PreviousDefinitionHash, &detail); err != nil {
		return store.Event{}, err
	}

	e.At = time.UnixMilli(at)
	e.Kind = store.EventKind(kind)
	e.Detail = detail.String

	return e, nil
}

// PruneEvents implements store.Store.
func (s *Store) PruneEvents(ctx context.Context, userID string, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE user_id = ? AND at < ?`,
		userID, before.UnixMilli())

	if err != nil {
		return 0, fmt.Errorf("prune events: %w", err)
	}

	n, err := res.RowsAffected()

	if err != nil {
		return 0, fmt.Errorf("prune events: %w", err)
	}

	return n, nil
}

// PruneToolVersions implements store.Store. Every reference is a plain
// equality on user, connector, and hash, which the reference indexes of
// 0015_events.sql serve; an event's two hashes are two lookups, one per
// index.
func (s *Store) PruneToolVersions(ctx context.Context, userID string, retiredBefore time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM tool_versions
		WHERE user_id = ? AND retired_at IS NOT NULL AND retired_at < ?
		  AND NOT EXISTS (SELECT 1 FROM calls c
			WHERE c.user_id = tool_versions.user_id AND c.connector = tool_versions.connector
			  AND c.definition_hash = tool_versions.definition_hash)
		  AND NOT EXISTS (SELECT 1 FROM events e
			WHERE e.user_id = tool_versions.user_id AND e.connector = tool_versions.connector
			  AND e.definition_hash = tool_versions.definition_hash)
		  AND NOT EXISTS (SELECT 1 FROM events e
			WHERE e.user_id = tool_versions.user_id AND e.connector = tool_versions.connector
			  AND e.previous_definition_hash = tool_versions.definition_hash)`,
		userID, retiredBefore.UnixMilli())

	if err != nil {
		return 0, fmt.Errorf("prune tool versions: %w", err)
	}

	n, err := res.RowsAffected()

	if err != nil {
		return 0, fmt.Errorf("prune tool versions: %w", err)
	}

	return n, nil
}
