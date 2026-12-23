package sqlite

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

const toolColumns = `connector, definition, definition_hash, content_hash, embedding, embedding_model`

// storedColumns are the columns a sync reads of each stored entry, in the
// order storedTools reads them: what PlanCatalog compares a listed tool with.
const storedColumns = `name, content_hash, definition_hash, definition`

// ApplySync implements store.Store.
func (s *Store) ApplySync(ctx context.Context, userID string, o store.SyncOutcome) (store.CatalogDiff, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)

	if err != nil {
		return store.CatalogDiff{}, fmt.Errorf("apply sync %s: %w", o.Connector, err)
	}

	defer func() { _ = tx.Rollback() }()

	var (
		plan   store.CatalogPlan
		stored []store.Tool
	)

	if o.Error == "" {
		if plan, stored, err = s.writeCatalog(ctx, tx, userID, o); err != nil {
			return store.CatalogDiff{}, fmt.Errorf("apply sync %s: %w", o.Connector, err)
		}
	}

	if err := recordSync(ctx, tx, userID, o); err != nil {
		return store.CatalogDiff{}, fmt.Errorf("apply sync %s: %w", o.Connector, err)
	}

	if err := tx.Commit(); err != nil {
		return store.CatalogDiff{}, fmt.Errorf("apply sync %s: commit: %w", o.Connector, err)
	}

	// Only a committed catalog reaches the index.
	if o.Error == "" {
		s.index.replaceConnector(userID, o.Connector, stored)
	}

	// The diff describes what was just committed; a failed listing changed nothing.
	return plan.Diff, nil
}

// writeCatalog makes o.Tools connector's complete catalog in tx, keeps the
// definition history in step with it, and returns the plan it executed and
// the rows it leaves, which the index mirrors once tx commits (kept
// embeddings included).
func (s *Store) writeCatalog(ctx context.Context, tx *sql.Tx, userID string, o store.SyncOutcome) (store.CatalogPlan, []store.Tool, error) {
	existing, err := storedTools(ctx, tx, userID, o.Connector)

	if err != nil {
		return store.CatalogPlan{}, nil, err
	}

	plan, err := store.PlanCatalog(o.Connector, existing, o.Tools)

	if err != nil {
		return store.CatalogPlan{}, nil, err
	}

	now := s.now().UnixMilli()

	// Every write stores the hash of the definition it stores, computed
	// here, so no caller has to remember to; the tools' own hashes are
	// never read.
	for _, t := range plan.Insert {
		if _, err := tx.ExecContext(ctx, `INSERT INTO tools (user_id, connector, name, definition, definition_hash, content_hash, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, userID, o.Connector, t.Name, []byte(t.Definition),
			store.DefinitionHash(t.Definition), t.ContentHash, now); err != nil {
			return store.CatalogPlan{}, nil, fmt.Errorf("write %q: %w", t.Name, err)
		}
	}

	for _, t := range plan.Update {
		if _, err := tx.ExecContext(ctx, `UPDATE tools SET definition = ?, definition_hash = ?, content_hash = ?, embedding = NULL,
			embedding_model = NULL, updated_at = ? WHERE user_id = ? AND connector = ? AND name = ?`,
			[]byte(t.Definition), store.DefinitionHash(t.Definition), t.ContentHash, now, userID, o.Connector, t.Name); err != nil {
			return store.CatalogPlan{}, nil, fmt.Errorf("write %q: %w", t.Name, err)
		}
	}

	for _, t := range plan.Touch {
		// The definition is rewritten, and its hash moves with it: a
		// change of definition alone ends up here, its content hash the
		// same.
		if _, err := tx.ExecContext(ctx, `UPDATE tools SET definition = ?, definition_hash = ?, updated_at = ?
			WHERE user_id = ? AND connector = ? AND name = ?`,
			[]byte(t.Definition), store.DefinitionHash(t.Definition), now, userID, o.Connector, t.Name); err != nil {
			return store.CatalogPlan{}, nil, fmt.Errorf("write %q: %w", t.Name, err)
		}
	}

	for _, name := range plan.Delete {
		if _, err := tx.ExecContext(ctx, `DELETE FROM tools WHERE user_id = ? AND connector = ? AND name = ?`,
			userID, o.Connector, name); err != nil {
			return store.CatalogPlan{}, nil, fmt.Errorf("delete %q: %w", name, err)
		}
	}

	// In the same transaction: a sync that cannot keep the history writes
	// no catalog either.
	if err := keepVersions(ctx, tx, userID, o.Connector, &plan, o.At); err != nil {
		return store.CatalogPlan{}, nil, err
	}

	stored, err := queryTools(ctx, tx, `WHERE user_id = ? AND connector = ?`, userID, o.Connector)

	if err != nil {
		return store.CatalogPlan{}, nil, fmt.Errorf("read back: %w", err)
	}

	return plan, stored, nil
}

// storedTools reads the connector's stored catalog as PlanCatalog takes it,
// by tool name. It runs in the sync's transaction, so what it reads is what
// the sync is about to overwrite.
func storedTools(ctx context.Context, tx *sql.Tx, userID, connector string) (map[string]store.StoredTool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+storedColumns+` FROM tools WHERE user_id = ? AND connector = ?`,
		userID, connector)

	if err != nil {
		return nil, fmt.Errorf("read stored tools: %w", err)
	}

	defer func() { _ = rows.Close() }()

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

// DeleteCatalog implements store.Store.
func (s *Store) DeleteCatalog(ctx context.Context, userID, connector string, at time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)

	if err != nil {
		return fmt.Errorf("delete catalog %s: %w", connector, err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `UPDATE tool_versions SET retired_at = ?
		WHERE user_id = ? AND connector = ? AND retired_at IS NULL`, at.UnixMilli(), userID, connector); err != nil {
		return fmt.Errorf("delete catalog %s: versions: %w", connector, err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM tools WHERE user_id = ? AND connector = ?`, userID, connector); err != nil {
		return fmt.Errorf("delete catalog %s: tools: %w", connector, err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM connector_sync WHERE user_id = ? AND connector = ?`, userID, connector); err != nil {
		return fmt.Errorf("delete catalog %s: sync record: %w", connector, err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("delete catalog %s: commit: %w", connector, err)
	}

	s.index.deleteConnector(userID, connector)

	return nil
}

// ToolCounts implements store.Store.
func (s *Store) ToolCounts(ctx context.Context, userID string) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT connector, COUNT(*) FROM tools
		WHERE user_id = ? GROUP BY connector`, userID)

	if err != nil {
		return nil, fmt.Errorf("count tools: %w", err)
	}

	defer func() { _ = rows.Close() }()
	counts := map[string]int{}

	for rows.Next() {
		var (
			connector string
			n         int
		)

		if err := rows.Scan(&connector, &n); err != nil {
			return nil, fmt.Errorf("count tools: %w", err)
		}

		counts[connector] = n
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("count tools: %w", err)
	}

	return counts, nil
}

// GetTool implements store.Store.
func (s *Store) GetTool(ctx context.Context, userID, connector, name string) (store.Tool, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+toolColumns+` FROM tools
		WHERE user_id = ? AND connector = ? AND name = ?`, userID, connector, name)
	t, err := scanTool(row)

	if errors.Is(err, sql.ErrNoRows) {
		return store.Tool{}, fmt.Errorf("get tool %s.%s: %w", connector, name, store.ErrNotFound)
	}

	if err != nil {
		return store.Tool{}, fmt.Errorf("get tool %s.%s: %w", connector, name, err)
	}

	return t, nil
}

// pendingWhere selects a user's entries not embedded by one model, with the
// user ID and the model ID as its two arguments. PendingEmbeddings and
// CountPendingEmbeddings share it, so the count is of what the list holds.
const pendingWhere = `user_id = ? AND (embedding_model IS NULL OR embedding_model <> ?)`

// PendingEmbeddings implements store.Store.
func (s *Store) PendingEmbeddings(ctx context.Context, userID, modelID string, limit int) ([]store.Tool, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("pending embeddings: limit %d must be positive", limit)
	}

	tools, err := queryTools(ctx, s.db, `WHERE `+pendingWhere+`
		ORDER BY connector, name LIMIT ?`, userID, modelID, limit)

	if err != nil {
		return nil, fmt.Errorf("pending embeddings: %w", err)
	}

	return tools, nil
}

// CountPendingEmbeddings implements store.Store.
func (s *Store) CountPendingEmbeddings(ctx context.Context, userID, modelID string) (int64, error) {
	var n int64

	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tools WHERE `+pendingWhere,
		userID, modelID).Scan(&n)

	if err != nil {
		return 0, fmt.Errorf("count pending embeddings: %w", err)
	}

	return n, nil
}

// SetEmbeddings implements store.Store.
func (s *Store) SetEmbeddings(ctx context.Context, userID, modelID string, vecs []store.ToolVector) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)

	if err != nil {
		return fmt.Errorf("set embeddings: %w", err)
	}

	defer func() { _ = tx.Rollback() }()
	var stored []store.ToolVector

	for _, v := range vecs {
		// The content_hash condition skips rows that changed after the
		// caller read them; they stay pending for the next pass.
		res, err := tx.ExecContext(ctx, `UPDATE tools SET embedding = ?, embedding_model = ?
			WHERE user_id = ? AND connector = ? AND name = ? AND content_hash = ?`,
			encodeVector(v.Vector), modelID, userID, v.Connector, v.Name, v.ContentHash)

		if err != nil {
			return fmt.Errorf("set embeddings: %s.%s: %w", v.Connector, v.Name, err)
		}

		n, err := res.RowsAffected()

		if err != nil {
			return fmt.Errorf("set embeddings: %s.%s: %w", v.Connector, v.Name, err)
		}

		if n > 0 {
			stored = append(stored, v)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set embeddings: commit: %w", err)
	}

	for _, v := range stored {
		s.index.setEmbedding(userID, v.Connector, v.Name, modelID, v.Vector)
	}

	return nil
}

// Search implements store.Store over the in-memory index: BM25F lexical
// candidates fused with the cosine top 50 when q carries a vector (design
// §7.5).
func (s *Store) Search(_ context.Context, q store.SearchQuery) (store.SearchPage, error) {
	page, err := s.index.search(q)

	if err != nil {
		return store.SearchPage{}, fmt.Errorf("search: %w", err)
	}

	return page, nil
}

// queryTools reads the tools rows matching where, in the shape scanTool reads.
func queryTools(ctx context.Context, q querier, where string, args ...any) ([]store.Tool, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+toolColumns+` FROM tools `+where, args...)

	if err != nil {
		return nil, err
	}

	defer func() { _ = rows.Close() }()
	var tools []store.Tool

	for rows.Next() {
		t, err := scanTool(rows)

		if err != nil {
			return nil, err
		}

		tools = append(tools, t)
	}

	if err := rows.Err(); err != nil {
		return nil, err
	}

	return tools, nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadIndex builds the search index from every stored catalog entry.
func loadIndex(ctx context.Context, db *sql.DB) (*index, error) {
	rows, err := db.QueryContext(ctx, `SELECT user_id, `+toolColumns+` FROM tools`)

	if err != nil {
		return nil, fmt.Errorf("load search index: %w", err)
	}

	defer func() { _ = rows.Close() }()
	idx := newIndex()

	for rows.Next() {
		var userID string
		t, err := scanTool(rows, &userID)

		if err != nil {
			return nil, fmt.Errorf("load search index: %w", err)
		}

		idx.put(userID, t)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("load search index: %w", err)
	}

	return idx, nil
}

type scanner interface {
	Scan(dest ...any) error
}

// scanTool reads one row of toolColumns, after any leading columns that
// lead says where to put.
func scanTool(row scanner, lead ...any) (store.Tool, error) {
	var (
		connector  string
		definition []byte
		defHash    []byte
		hash       []byte
		embedding  []byte
		model      sql.NullString
	)

	if err := row.Scan(append(lead, &connector, &definition, &defHash, &hash, &embedding, &model)...); err != nil {
		return store.Tool{}, err
	}

	t, err := store.NewTool(connector, definition, hash)

	if err != nil {
		return store.Tool{}, err
	}

	t.DefinitionHash = defHash
	t.Embedding, err = decodeVector(embedding)

	if err != nil {
		return store.Tool{}, err
	}

	t.EmbeddingModel = model.String

	return t, nil
}

// encodeVector stores a vector as little-endian float32s (design §5).
func encodeVector(v []float32) []byte {
	if v == nil {
		return nil
	}

	b := make([]byte, 4*len(v))

	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}

	return b
}

func decodeVector(b []byte) ([]float32, error) {
	if b == nil {
		return nil, nil
	}

	if len(b)%4 != 0 {
		return nil, fmt.Errorf("embedding is %d bytes, not a multiple of 4", len(b))
	}

	v := make([]float32, len(b)/4)

	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}

	return v, nil
}
