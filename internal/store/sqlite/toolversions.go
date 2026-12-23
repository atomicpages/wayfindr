package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

// SeedToolVersions implements store.Store. It takes the catalog's write
// lock, as ApplySync does: it writes tools, and the search index once the
// transaction commits, so that a search result carries a backfilled hash as
// GetTool does.
func (s *Store) SeedToolVersions(ctx context.Context, userID string, classOf func(json.RawMessage) store.ToolClass, now time.Time) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)

	if err != nil {
		return 0, fmt.Errorf("seed tool versions: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	tools, err := queryTools(ctx, tx, `WHERE user_id = ? ORDER BY connector, name`, userID)

	if err != nil {
		return 0, fmt.Errorf("seed tool versions: read catalog: %w", err)
	}

	var (
		seeded     int64
		backfilled []store.Tool
	)

	for _, t := range tools {
		if t.DefinitionHash == nil {
			t.DefinitionHash = store.DefinitionHash(t.Definition)

			if _, err := tx.ExecContext(ctx, `UPDATE tools SET definition_hash = ?
				WHERE user_id = ? AND connector = ? AND name = ? AND definition_hash IS NULL`,
				t.DefinitionHash, userID, t.Connector, t.Name); err != nil {
				return 0, fmt.Errorf("seed tool versions: hash %s.%s: %w", t.Connector, t.Name, err)
			}

			backfilled = append(backfilled, t)
		}

		var exists bool

		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM tool_versions
			WHERE user_id = ? AND connector = ? AND definition_hash = ?)`,
			userID, t.Connector, t.DefinitionHash).Scan(&exists)

		if err != nil {
			return 0, fmt.Errorf("seed tool versions: %s.%s: %w", t.Connector, t.Name, err)
		}

		// A version the first run made is left as it is: its class was
		// decided then, and classOf is not asked again.
		if exists {
			continue
		}

		class := classOf(t.Definition)

		if !class.Valid() {
			return 0, fmt.Errorf("seed tool versions: %s.%s: class %q is not a tool class", t.Connector, t.Name, class)
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO tool_versions
			(user_id, connector, name, definition_hash, class, definition, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			userID, t.Connector, t.Name, t.DefinitionHash, string(class), []byte(t.Definition),
			now.UnixMilli(), now.UnixMilli()); err != nil {
			return 0, fmt.Errorf("seed tool versions: version %s.%s: %w", t.Connector, t.Name, err)
		}

		seeded++
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("seed tool versions: commit: %w", err)
	}

	// Only a committed catalog reaches the index.
	for _, t := range backfilled {
		s.index.put(userID, t)
	}

	return seeded, nil
}

// keepVersions keeps the definition history in step with the catalog that
// tx has written for a sync of connector (ADR 0027), in that same
// transaction, so the catalog and its history never disagree. Each listed
// tool's version is made, or seen again at at: first_seen kept, last_seen
// moved, and retired_at cleared, since a definition that returns is
// current again. The version each change of definition and each removal
// replaced is retired at at, unless it retired already; its class becomes
// the change's previous class. A change of content hash alone replaced
// none, its definition being the catalog's still, so it retires none. A
// failure fails the whole sync, catalog and record included.
func keepVersions(ctx context.Context, tx *sql.Tx, userID, connector string, plan *store.CatalogPlan, at time.Time) error {
	classes, err := versionClasses(ctx, tx, userID, connector)

	if err != nil {
		return err
	}

	plan.Diff.TakePreviousClasses(classes)

	seen := at.UnixMilli()

	for _, t := range slices.Concat(plan.Insert, plan.Update, plan.Touch) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tool_versions
			(user_id, connector, name, definition_hash, class, definition, first_seen, last_seen)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (user_id, connector, definition_hash) DO UPDATE SET
				last_seen = excluded.last_seen, retired_at = NULL`,
			userID, connector, t.Name, store.DefinitionHash(t.Definition), string(t.Class), []byte(t.Definition),
			seen, seen); err != nil {
			return fmt.Errorf("version %s: %w", t.Name, err)
		}
	}

	// retire retires the version under the previous definition hash of c
	// at the sync, unless it retired already.
	retire := func(c store.ToolChange) error {
		if _, err := tx.ExecContext(ctx, `UPDATE tool_versions SET retired_at = ?
			WHERE user_id = ? AND connector = ? AND definition_hash = ? AND retired_at IS NULL`,
			seen, userID, connector, c.PreviousDefinitionHash); err != nil {
			return fmt.Errorf("retire version %s: %w", c.Name, err)
		}

		return nil
	}

	for _, c := range plan.Diff.Changed {
		// A change of the content hash alone replaces no version. The
		// content hash covers the embedded text, which the definition does
		// not hold, so a sync can list a definition the catalog already has
		// under another content hash: the first sync under a build that
		// changed the embedded text does, for every tool. PlanCatalog
		// reports it as a change, since either hash differing makes one,
		// with one hash as the previous and the new definition. That
		// hash's version is the catalog's own, so retiring it would break
		// ADR 0027's promise that retired_at is NULL while a version is
		// the catalog's.
		if bytes.Equal(c.PreviousDefinitionHash, c.DefinitionHash) {
			continue
		}

		if err := retire(c); err != nil {
			return err
		}
	}

	for _, c := range plan.Diff.Removed {
		if err := retire(c); err != nil {
			return err
		}
	}

	return nil
}

// versionClasses is the class of each of the connector's versions, keyed
// by its definition hash as a byte string.
func versionClasses(ctx context.Context, tx *sql.Tx, userID, connector string) (map[string]store.ToolClass, error) {
	rows, err := tx.QueryContext(ctx, `SELECT definition_hash, class FROM tool_versions
		WHERE user_id = ? AND connector = ?`, userID, connector)

	if err != nil {
		return nil, fmt.Errorf("read versions: %w", err)
	}

	defer func() { _ = rows.Close() }()

	classes := map[string]store.ToolClass{}

	for rows.Next() {
		var (
			hash  []byte
			class string
		)

		if err := rows.Scan(&hash, &class); err != nil {
			return nil, fmt.Errorf("read versions: %w", err)
		}

		classes[string(hash)] = store.ToolClass(class)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read versions: %w", err)
	}

	return classes, nil
}

// toolVersionColumns are the columns a version is read by, in the order
// scanToolVersion reads them.
const toolVersionColumns = `connector, name, definition_hash, class, definition, first_seen, last_seen, retired_at`

// GetToolVersion implements store.Store.
func (s *Store) GetToolVersion(ctx context.Context, userID, connector string, definitionHash []byte) (store.ToolVersion, error) {
	v, err := scanToolVersion(s.db.QueryRowContext(ctx, `SELECT `+toolVersionColumns+` FROM tool_versions
		WHERE user_id = ? AND connector = ? AND definition_hash = ?`, userID, connector, definitionHash))

	if errors.Is(err, sql.ErrNoRows) {
		return store.ToolVersion{}, fmt.Errorf("get tool version: %w", store.ErrNotFound)
	}

	if err != nil {
		return store.ToolVersion{}, fmt.Errorf("get tool version: %w", err)
	}

	v.UserID = userID

	return v, nil
}

// scanToolVersion reads one row of toolVersionColumns.
func scanToolVersion(row scanner) (store.ToolVersion, error) {
	var (
		v                   store.ToolVersion
		class               string
		definition          []byte
		firstSeen, lastSeen int64
		retiredAt           sql.NullInt64
	)

	if err := row.Scan(&v.Connector, &v.Name, &v.DefinitionHash, &class, &definition, &firstSeen, &lastSeen, &retiredAt); err != nil {
		return store.ToolVersion{}, err
	}

	v.Class = store.ToolClass(class)
	v.Definition = definition
	v.FirstSeen = time.UnixMilli(firstSeen)
	v.LastSeen = time.UnixMilli(lastSeen)

	if retiredAt.Valid {
		at := time.UnixMilli(retiredAt.Int64)
		v.RetiredAt = &at
	}

	return v, nil
}
