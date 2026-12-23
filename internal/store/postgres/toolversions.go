package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/atomicpages/wayfindr/internal/store"
)

// SeedToolVersions implements store.Store. It takes the catalog's lock, as
// a sync does, so the two never interleave: a sync that replaced a row
// between the read and the write would leave a version that is no longer
// the catalog's, unretired.
func (s *Store) SeedToolVersions(ctx context.Context, userID string, classOf func(json.RawMessage) store.ToolClass, now time.Time) (int64, error) {
	tx, err := s.pool.Begin(ctx)

	if err != nil {
		return 0, fmt.Errorf("seed tool versions: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockCatalog(ctx, tx, userID); err != nil {
		return 0, fmt.Errorf("seed tool versions: %w", err)
	}

	rows, err := tx.Query(ctx, `SELECT connector, name, definition, definition_hash FROM tools
		WHERE user_id = $1 ORDER BY connector COLLATE "C", name COLLATE "C"`, userID)

	if err != nil {
		return 0, fmt.Errorf("seed tool versions: read catalog: %w", err)
	}

	tools, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (toolRow, error) {
		var t toolRow

		err := row.Scan(&t.connector, &t.name, &t.definition, &t.hash)

		return t, err
	})

	if err != nil {
		return 0, fmt.Errorf("seed tool versions: read catalog: %w", err)
	}

	// Kept to the millisecond, as SQLite keeps it.
	at := now.Truncate(time.Millisecond)

	var seeded int64

	for _, t := range tools {
		if t.hash == nil {
			t.hash = store.DefinitionHash(t.definition)

			if _, err := tx.Exec(ctx, `UPDATE tools SET definition_hash = $4
				WHERE user_id = $1 AND connector = $2 AND name = $3 AND definition_hash IS NULL`,
				userID, t.connector, t.name, t.hash); err != nil {
				return 0, fmt.Errorf("seed tool versions: hash %s.%s: %w", t.connector, t.name, err)
			}
		}

		var exists bool

		err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tool_versions
			WHERE user_id = $1 AND connector = $2 AND definition_hash = $3)`,
			userID, t.connector, t.hash).Scan(&exists)

		if err != nil {
			return 0, fmt.Errorf("seed tool versions: %s.%s: %w", t.connector, t.name, err)
		}

		// A version the first run made is left as it is: its class was
		// decided then, and classOf is not asked again.
		if exists {
			continue
		}

		class := classOf(t.definition)

		if !class.Valid() {
			return 0, fmt.Errorf("seed tool versions: %s.%s: class %q is not a tool class", t.connector, t.name, class)
		}

		if _, err := tx.Exec(ctx, `INSERT INTO tool_versions
			(user_id, connector, name, definition_hash, class, definition, first_seen, last_seen)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)`,
			userID, t.connector, t.name, t.hash, string(class), t.definition, at); err != nil {
			return 0, fmt.Errorf("seed tool versions: version %s.%s: %w", t.connector, t.name, err)
		}

		seeded++
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("seed tool versions: commit: %w", err)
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
func keepVersions(ctx context.Context, tx pgx.Tx, userID, connector string, plan *store.CatalogPlan, at time.Time) error {
	classes, err := versionClasses(ctx, tx, userID, connector)

	if err != nil {
		return err
	}

	plan.Diff.TakePreviousClasses(classes)

	// Kept to the millisecond, as SQLite keeps it.
	seen := at.Truncate(time.Millisecond)

	for _, t := range slices.Concat(plan.Insert, plan.Update, plan.Touch) {
		if _, err := tx.Exec(ctx, `INSERT INTO tool_versions
			(user_id, connector, name, definition_hash, class, definition, first_seen, last_seen)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
			ON CONFLICT (user_id, connector, definition_hash) DO UPDATE SET
				last_seen = EXCLUDED.last_seen, retired_at = NULL`,
			userID, connector, t.Name, store.DefinitionHash(t.Definition), string(t.Class), []byte(t.Definition), seen); err != nil {
			return fmt.Errorf("version %s: %w", t.Name, err)
		}
	}

	// retire retires the version under the previous definition hash of c
	// at the sync, unless it retired already.
	retire := func(c store.ToolChange) error {
		if _, err := tx.Exec(ctx, `UPDATE tool_versions SET retired_at = $1
			WHERE user_id = $2 AND connector = $3 AND definition_hash = $4 AND retired_at IS NULL`,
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
func versionClasses(ctx context.Context, tx pgx.Tx, userID, connector string) (map[string]store.ToolClass, error) {
	rows, err := tx.Query(ctx, `SELECT definition_hash, class FROM tool_versions
		WHERE user_id = $1 AND connector = $2`, userID, connector)

	if err != nil {
		return nil, fmt.Errorf("read versions: %w", err)
	}

	defer rows.Close()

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

// toolRow is one tools row as SeedToolVersions reads it: what it takes to
// hash the definition and make the version.
type toolRow struct {
	connector, name string
	definition      []byte
	// hash is the stored definition hash, nil for a row not backfilled.
	hash []byte
}

// toolVersionColumns are the columns a version is read by, in the order
// GetToolVersion scans them.
const toolVersionColumns = `connector, name, definition_hash, class, definition, first_seen, last_seen, retired_at`

// GetToolVersion implements store.Store.
func (s *Store) GetToolVersion(ctx context.Context, userID, connector string, definitionHash []byte) (store.ToolVersion, error) {
	var (
		v          store.ToolVersion
		class      string
		definition []byte
	)

	err := s.pool.QueryRow(ctx, `SELECT `+toolVersionColumns+` FROM tool_versions
		WHERE user_id = $1 AND connector = $2 AND definition_hash = $3`, userID, connector, definitionHash).
		Scan(&v.Connector, &v.Name, &v.DefinitionHash, &class, &definition, &v.FirstSeen, &v.LastSeen, &v.RetiredAt)

	if errors.Is(err, pgx.ErrNoRows) {
		return store.ToolVersion{}, fmt.Errorf("get tool version: %w", store.ErrNotFound)
	}

	if err != nil {
		return store.ToolVersion{}, fmt.Errorf("get tool version: %w", err)
	}

	v.UserID = userID
	v.Class = store.ToolClass(class)
	v.Definition = definition

	return v, nil
}
