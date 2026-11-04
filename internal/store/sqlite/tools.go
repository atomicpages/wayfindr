package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"

	"github.com/atomicpages/wayfindr/internal/store"
)

const toolColumns = `connector, definition, content_hash, embedding, embedding_model`

// ReplaceTools implements store.Store.
func (s *Store) ReplaceTools(ctx context.Context, userID, connector string, tools []store.Tool) ([]string, error) {
	incoming := make(map[string]store.Tool, len(tools))
	for _, t := range tools {
		// Validate up front: the parsed fields are derived from the definition
		// on every read, so a definition that doesn't parse can't be stored.
		parsed, err := store.NewTool(connector, t.Definition, t.ContentHash)
		if err != nil {
			return nil, fmt.Errorf("replace tools %s: tool %q: %w", connector, t.Name, err)
		}
		if parsed.Name != t.Name {
			return nil, fmt.Errorf("replace tools %s: tool %q: definition name is %q", connector, t.Name, parsed.Name)
		}
		if _, dup := incoming[t.Name]; dup {
			return nil, fmt.Errorf("replace tools %s: duplicate tool %q", connector, t.Name)
		}
		incoming[t.Name] = t
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("replace tools %s: %w", connector, err)
	}
	defer func() { _ = tx.Rollback() }()

	existing, err := contentHashes(ctx, tx, userID, connector)
	if err != nil {
		return nil, fmt.Errorf("replace tools %s: %w", connector, err)
	}

	now := s.now().UnixMilli()
	var changed []string
	for name, t := range incoming {
		old, ok := existing[name]
		switch {
		case !ok:
			_, err = tx.ExecContext(ctx, `INSERT INTO tools (user_id, connector, name, definition, content_hash, updated_at)
				VALUES (?, ?, ?, ?, ?, ?)`, userID, connector, name, []byte(t.Definition), t.ContentHash, now)
			changed = append(changed, name)
		case !bytes.Equal(old, t.ContentHash):
			// The embedded text changed, so the old embedding is stale.
			_, err = tx.ExecContext(ctx, `UPDATE tools SET definition = ?, content_hash = ?, embedding = NULL,
				embedding_model = NULL, updated_at = ? WHERE user_id = ? AND connector = ? AND name = ?`,
				[]byte(t.Definition), t.ContentHash, now, userID, connector, name)
			changed = append(changed, name)
		default:
			_, err = tx.ExecContext(ctx, `UPDATE tools SET definition = ?, updated_at = ?
				WHERE user_id = ? AND connector = ? AND name = ?`,
				[]byte(t.Definition), now, userID, connector, name)
		}
		if err != nil {
			return nil, fmt.Errorf("replace tools %s: write %q: %w", connector, name, err)
		}
	}
	for name := range existing {
		if _, keep := incoming[name]; keep {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM tools WHERE user_id = ? AND connector = ? AND name = ?`,
			userID, connector, name); err != nil {
			return nil, fmt.Errorf("replace tools %s: delete %q: %w", connector, name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("replace tools %s: commit: %w", connector, err)
	}
	sort.Strings(changed)
	return changed, nil
}

func contentHashes(ctx context.Context, tx *sql.Tx, userID, connector string) (map[string][]byte, error) {
	rows, err := tx.QueryContext(ctx, `SELECT name, content_hash FROM tools WHERE user_id = ? AND connector = ?`,
		userID, connector)
	if err != nil {
		return nil, fmt.Errorf("read content hashes: %w", err)
	}
	defer func() { _ = rows.Close() }()
	hashes := map[string][]byte{}
	for rows.Next() {
		var name string
		var hash []byte
		if err := rows.Scan(&name, &hash); err != nil {
			return nil, fmt.Errorf("read content hashes: %w", err)
		}
		hashes[name] = hash
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read content hashes: %w", err)
	}
	return hashes, nil
}

// DeleteTools implements store.Store.
func (s *Store) DeleteTools(ctx context.Context, userID, connector string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM tools WHERE user_id = ? AND connector = ?`, userID, connector); err != nil {
		return fmt.Errorf("delete tools %s: %w", connector, err)
	}
	return nil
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

// PendingEmbeddings implements store.Store.
func (s *Store) PendingEmbeddings(ctx context.Context, userID, modelID string, limit int) ([]store.Tool, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("pending embeddings: limit %d must be positive", limit)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+toolColumns+` FROM tools
		WHERE user_id = ? AND (embedding_model IS NULL OR embedding_model <> ?)
		ORDER BY connector, name LIMIT ?`, userID, modelID, limit)
	if err != nil {
		return nil, fmt.Errorf("pending embeddings: %w", err)
	}
	defer func() { _ = rows.Close() }()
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

// SetEmbeddings implements store.Store.
func (s *Store) SetEmbeddings(ctx context.Context, userID, modelID string, vecs []store.ToolVector) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set embeddings: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, v := range vecs {
		// The content_hash condition skips rows that changed after the
		// caller read them; they stay pending for the next pass.
		if _, err := tx.ExecContext(ctx, `UPDATE tools SET embedding = ?, embedding_model = ?
			WHERE user_id = ? AND connector = ? AND name = ? AND content_hash = ?`,
			encodeVector(v.Vector), modelID, userID, v.Connector, v.Name, v.ContentHash); err != nil {
			return fmt.Errorf("set embeddings: %s.%s: %w", v.Connector, v.Name, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set embeddings: commit: %w", err)
	}
	return nil
}

// Search implements store.Store. Lexical and hybrid search over the
// in-memory index are not built yet.
func (s *Store) Search(_ context.Context, _ store.SearchQuery) (store.SearchPage, error) {
	return store.SearchPage{}, fmt.Errorf("sqlite search: not implemented: %w", errors.ErrUnsupported)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanTool(row scanner) (store.Tool, error) {
	var (
		connector  string
		definition []byte
		hash       []byte
		embedding  []byte
		model      sql.NullString
	)
	if err := row.Scan(&connector, &definition, &hash, &embedding, &model); err != nil {
		return store.Tool{}, err
	}
	t, err := store.NewTool(connector, definition, hash)
	if err != nil {
		return store.Tool{}, err
	}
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
