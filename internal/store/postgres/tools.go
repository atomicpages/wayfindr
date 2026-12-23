package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pgvector/pgvector-go"

	"github.com/atomicpages/wayfindr/internal/store"
)

const toolColumns = `connector, definition, definition_hash, content_hash, embedding, embedding_model`

// storedColumns are the columns a sync reads of each stored entry, in the
// order storedTools reads them: what PlanCatalog compares a listed tool with.
const storedColumns = `name, content_hash, definition_hash, definition`

// ApplySync implements store.Store. Only a successful sync writes the
// catalog, and so takes lockCatalog; a failed one writes only its record,
// which the search tables do not derive from.
func (s *Store) ApplySync(ctx context.Context, userID string, o store.SyncOutcome) (store.CatalogDiff, error) {
	tx, err := s.pool.Begin(ctx)

	if err != nil {
		return store.CatalogDiff{}, fmt.Errorf("apply sync %s: %w", o.Connector, err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var plan store.CatalogPlan

	if o.Error == "" {
		if plan, err = writeCatalog(ctx, tx, userID, o); err != nil {
			return store.CatalogDiff{}, fmt.Errorf("apply sync %s: %w", o.Connector, err)
		}
	}

	if err := recordSync(ctx, tx, userID, o); err != nil {
		return store.CatalogDiff{}, fmt.Errorf("apply sync %s: %w", o.Connector, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return store.CatalogDiff{}, fmt.Errorf("apply sync %s: commit: %w", o.Connector, err)
	}

	// The diff describes what was just committed; a failed listing changed nothing.
	return plan.Diff, nil
}

// writeCatalog makes o.Tools connector's complete catalog in tx, keeps the
// definition history in step with it, and returns the plan it executed.
// The triggers on tools keep the search tables in step.
func writeCatalog(ctx context.Context, tx pgx.Tx, userID string, o store.SyncOutcome) (store.CatalogPlan, error) {
	if err := lockCatalog(ctx, tx, userID); err != nil {
		return store.CatalogPlan{}, err
	}

	existing, err := storedTools(ctx, tx, userID, o.Connector)

	if err != nil {
		return store.CatalogPlan{}, err
	}

	plan, err := store.PlanCatalog(o.Connector, existing, o.Tools)

	if err != nil {
		return store.CatalogPlan{}, err
	}

	// Every write stores the hash of the definition it stores, computed
	// here, so no caller has to remember to; the tools' own hashes are
	// never read.
	for _, t := range plan.Insert {
		if _, err := tx.Exec(ctx, `INSERT INTO tools (user_id, connector, name, definition, definition_hash, content_hash, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, now())`, userID, o.Connector, t.Name, []byte(t.Definition),
			store.DefinitionHash(t.Definition), t.ContentHash); err != nil {
			return store.CatalogPlan{}, fmt.Errorf("write %q: %w", t.Name, err)
		}
	}

	for _, t := range plan.Update {
		if _, err := tx.Exec(ctx, `UPDATE tools SET definition = $1, definition_hash = $2, content_hash = $3, embedding = NULL,
			embedding_model = NULL, updated_at = now() WHERE user_id = $4 AND connector = $5 AND name = $6`,
			[]byte(t.Definition), store.DefinitionHash(t.Definition), t.ContentHash, userID, o.Connector, t.Name); err != nil {
			return store.CatalogPlan{}, fmt.Errorf("write %q: %w", t.Name, err)
		}
	}

	for _, t := range plan.Touch {
		// The definition is rewritten, and its hash moves with it: a
		// change of definition alone ends up here, its content hash the
		// same.
		if _, err := tx.Exec(ctx, `UPDATE tools SET definition = $1, definition_hash = $2, updated_at = now()
			WHERE user_id = $3 AND connector = $4 AND name = $5`,
			[]byte(t.Definition), store.DefinitionHash(t.Definition), userID, o.Connector, t.Name); err != nil {
			return store.CatalogPlan{}, fmt.Errorf("write %q: %w", t.Name, err)
		}
	}

	for _, name := range plan.Delete {
		if _, err := tx.Exec(ctx, `DELETE FROM tools WHERE user_id = $1 AND connector = $2 AND name = $3`,
			userID, o.Connector, name); err != nil {
			return store.CatalogPlan{}, fmt.Errorf("delete %q: %w", name, err)
		}
	}

	// In the same transaction: a sync that cannot keep the history writes
	// no catalog either.
	if err := keepVersions(ctx, tx, userID, o.Connector, &plan, o.At); err != nil {
		return store.CatalogPlan{}, err
	}

	return plan, nil
}

// storedTools reads the connector's stored catalog as PlanCatalog takes it,
// by tool name. It runs in the sync's transaction, so what it reads is what
// the sync is about to overwrite.
func storedTools(ctx context.Context, tx pgx.Tx, userID, connector string) (map[string]store.StoredTool, error) {
	rows, err := tx.Query(ctx, `SELECT `+storedColumns+` FROM tools WHERE user_id = $1 AND connector = $2`,
		userID, connector)

	if err != nil {
		return nil, fmt.Errorf("read stored tools: %w", err)
	}

	defer rows.Close()

	existing := map[string]store.StoredTool{}

	for rows.Next() {
		var (
			name       string
			definition []byte
			old        store.StoredTool
		)

		if err := rows.Scan(&name, &old.ContentHash, &old.DefinitionHash, &definition); err != nil {
			return nil, fmt.Errorf("read stored tools: %w", err)
		}

		old.Definition = definition
		existing[name] = old
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read stored tools: %w", err)
	}

	return existing, nil
}

// lockCatalog serialises the transactions that write userID's catalog, and
// is taken before any row lock. Two concurrent replacements of one connector
// would otherwise both see a tool as new and collide on insert. And every
// catalog write updates the search index's shared vocabulary rows (migration
// 0004), which two writers could lock in different orders and deadlock.
// Catalog writes are rare (a sync per connector), so serialising one user's
// costs little; other users' writes do not wait.
func lockCatalog(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('wayfindr catalog ' || $1, 0))`,
		userID); err != nil {
		return fmt.Errorf("lock catalog: %w", err)
	}

	return nil
}

// DeleteCatalog implements store.Store.
func (s *Store) DeleteCatalog(ctx context.Context, userID, connector string, at time.Time) error {
	tx, err := s.pool.Begin(ctx)

	if err != nil {
		return fmt.Errorf("delete catalog %s: %w", connector, err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	if err := lockCatalog(ctx, tx, userID); err != nil {
		return fmt.Errorf("delete catalog %s: %w", connector, err)
	}

	if _, err := tx.Exec(ctx, `UPDATE tool_versions SET retired_at = $1
		WHERE user_id = $2 AND connector = $3 AND retired_at IS NULL`, at.Truncate(time.Millisecond), userID, connector); err != nil {
		return fmt.Errorf("delete catalog %s: versions: %w", connector, err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM tools WHERE user_id = $1 AND connector = $2`, userID, connector); err != nil {
		return fmt.Errorf("delete catalog %s: tools: %w", connector, err)
	}

	if _, err := tx.Exec(ctx, `DELETE FROM connector_sync WHERE user_id = $1 AND connector = $2`, userID, connector); err != nil {
		return fmt.Errorf("delete catalog %s: sync record: %w", connector, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("delete catalog %s: commit: %w", connector, err)
	}

	return nil
}

// ToolCounts implements store.Store.
func (s *Store) ToolCounts(ctx context.Context, userID string) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, `SELECT connector, COUNT(*) FROM tools
		WHERE user_id = $1 GROUP BY connector`, userID)

	if err != nil {
		return nil, fmt.Errorf("count tools: %w", err)
	}

	defer rows.Close()
	counts := map[string]int{}

	for rows.Next() {
		var (
			connector string
			n         int64
		)

		if err := rows.Scan(&connector, &n); err != nil {
			return nil, fmt.Errorf("count tools: %w", err)
		}

		counts[connector] = int(n)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count tools: %w", err)
	}

	return counts, nil
}

// GetTool implements store.Store.
func (s *Store) GetTool(ctx context.Context, userID, connector, name string) (store.Tool, error) {
	row := s.pool.QueryRow(ctx, `SELECT `+toolColumns+` FROM tools
		WHERE user_id = $1 AND connector = $2 AND name = $3`, userID, connector, name)
	t, err := scanTool(row)

	if errors.Is(err, pgx.ErrNoRows) {
		return store.Tool{}, fmt.Errorf("get tool %s.%s: %w", connector, name, store.ErrNotFound)
	}

	if err != nil {
		return store.Tool{}, fmt.Errorf("get tool %s.%s: %w", connector, name, err)
	}

	return t, nil
}

// pendingWhere selects a user's entries not embedded by one model, with the
// user ID as $1 and the model ID as $2. PendingEmbeddings and
// CountPendingEmbeddings share it, so the count is of what the list holds.
const pendingWhere = `user_id = $1 AND embedding_model IS DISTINCT FROM $2`

// PendingEmbeddings implements store.Store. The "C" collation orders names
// bytewise, as SQLite does, whatever the database's default collation is.
func (s *Store) PendingEmbeddings(ctx context.Context, userID, modelID string, limit int) ([]store.Tool, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("pending embeddings: limit %d must be positive", limit)
	}

	rows, err := s.pool.Query(ctx, `SELECT `+toolColumns+` FROM tools
		WHERE `+pendingWhere+`
		ORDER BY connector COLLATE "C", name COLLATE "C" LIMIT $3`, userID, modelID, limit)

	if err != nil {
		return nil, fmt.Errorf("pending embeddings: %w", err)
	}

	defer rows.Close()
	var tools []store.Tool

	for rows.Next() {
		t, err := scanTool(rows)

		if err != nil {
			return nil, fmt.Errorf("pending embeddings: %w", err)
		}

		tools = append(tools, t)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("pending embeddings: %w", err)
	}

	return tools, nil
}

// CountPendingEmbeddings implements store.Store.
func (s *Store) CountPendingEmbeddings(ctx context.Context, userID, modelID string) (int64, error) {
	var n int64

	err := s.pool.QueryRow(ctx, `SELECT COUNT(*) FROM tools WHERE `+pendingWhere,
		userID, modelID).Scan(&n)

	if err != nil {
		return 0, fmt.Errorf("count pending embeddings: %w", err)
	}

	return n, nil
}

// SetEmbeddings implements store.Store.
func (s *Store) SetEmbeddings(ctx context.Context, userID, modelID string, vecs []store.ToolVector) error {
	tx, err := s.pool.Begin(ctx)

	if err != nil {
		return fmt.Errorf("set embeddings: %w", err)
	}

	defer func() { _ = tx.Rollback(ctx) }()

	for _, v := range vecs {
		// The content_hash condition skips rows that changed after the
		// caller read them; they stay pending for the next pass.
		if _, err := tx.Exec(ctx, `UPDATE tools SET embedding = $1, embedding_model = $2
			WHERE user_id = $3 AND connector = $4 AND name = $5 AND content_hash = $6`,
			pgvector.NewVector(v.Vector), modelID, userID, v.Connector, v.Name, v.ContentHash); err != nil {
			return fmt.Errorf("set embeddings: %s.%s: %w", v.Connector, v.Name, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("set embeddings: commit: %w", err)
	}

	return nil
}

// scanTool reads one row of toolColumns, then any columns after them into
// extra.
func scanTool(row pgx.Row, extra ...any) (store.Tool, error) {
	var (
		connector  string
		definition []byte
		defHash    []byte
		hash       []byte
		embedding  *pgvector.Vector
		model      *string
	)

	if err := row.Scan(append([]any{&connector, &definition, &defHash, &hash, &embedding, &model}, extra...)...); err != nil {
		return store.Tool{}, err
	}

	t, err := store.NewTool(connector, definition, hash)

	if err != nil {
		return store.Tool{}, err
	}

	t.DefinitionHash = defHash

	if embedding != nil {
		t.Embedding = embedding.Slice()
	}

	if model != nil {
		t.EmbeddingModel = *model
	}

	return t, nil
}
