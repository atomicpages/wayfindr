package postgres

import (
	"context"
	"fmt"
	"math"

	"github.com/pgvector/pgvector-go"

	"github.com/atomicpages/wayfindr/internal/store"
)

// searchSQL is hybrid search (design §7.5) as one query. Its parameters are
// $1 user ID, $2 query text, $3 query vector (NULL for lexical-only), $4 the
// vector's model identity, $5 connector filter (empty or NULL for all),
// $6 offset, $7 limit.
//
// The lexical score is the SQLite store's BM25F, computed over the weighted
// search_text lexemes rather than ts_rank, which has no idf and no length
// normalization and so ranks noisy query words (to, the, in) too high.
// search_text stores lexemes unfolded; doc_tokens adds each lexeme's folded
// form (fold_plural) at query time, counted like the surface form, which
// matches the token stream SQLite's tokenizer indexes. So a singular query
// matches a plural-only tool. Query
// words get SQLite's weights: an exact hit, a 0.5 / 0.5 split between surface
// and folded forms, or, for a word of 4+ characters with neither, the
// vocabulary tokens whose trigram Jaccard similarity is at least 0.4,
// weighted by it. Trigrams come from token_trigrams (migration 0003) rather
// than pg_trgm, whose word characters follow the database's ctype, and the
// similarity is a float8, as SQLite's is.
// The tsvector merges the description and the parameter descriptions into
// weight D, so both get the description's weight (1.0) and one length.
//
// Sums run in a fixed order (fields A to D, terms by token) so that tools
// with identical text score identically and tie on qualified name.
const searchSQL = `
WITH docs AS (
  SELECT connector, name, qualified_name, search_text FROM tools WHERE user_id = $1
),
-- Every indexed word of at least two characters, plus its folded form when
-- folding changes it, with its count in each field.
doc_tokens AS (
  SELECT d.connector, d.name, tok.token,
         sum(l.fa) AS fa, sum(l.fb) AS fb, sum(l.fc) AS fc, sum(l.fd) AS fd
  FROM docs d
  CROSS JOIN LATERAL (
    SELECT u.lexeme,
           coalesce(cardinality(array_positions(u.weights, 'A')), 0)::float8 AS fa,
           coalesce(cardinality(array_positions(u.weights, 'B')), 0)::float8 AS fb,
           coalesce(cardinality(array_positions(u.weights, 'C')), 0)::float8 AS fc,
           coalesce(cardinality(array_positions(u.weights, 'D')), 0)::float8 AS fd
    FROM unnest(d.search_text) AS u
    WHERE char_length(u.lexeme) >= 2
  ) AS l
  CROSS JOIN LATERAL unnest(CASE WHEN fold_plural(l.lexeme) = l.lexeme THEN ARRAY[l.lexeme]
                                 ELSE ARRAY[l.lexeme, fold_plural(l.lexeme)] END) AS tok(token)
  GROUP BY d.connector, d.name, tok.token
),
doc_lengths AS (
  SELECT connector, name, sum(fa) AS la, sum(fb) AS lb, sum(fc) AS lc, sum(fd) AS ld
  FROM doc_tokens GROUP BY connector, name
),
stats AS (
  SELECT n, sum(la) / n AS avg_a, sum(lb) / n AS avg_b, sum(lc) / n AS avg_c, sum(ld) / n AS avg_d
  FROM doc_lengths, (SELECT count(*)::float8 AS n FROM docs) AS c
  GROUP BY n
),
vocab AS (
  SELECT token, count(*)::float8 AS df FROM doc_tokens GROUP BY token
),
words AS (
  SELECT w, fold_plural(w) AS f,
         EXISTS (SELECT 1 FROM vocab WHERE token = w) AS w_hit,
         EXISTS (SELECT 1 FROM vocab WHERE token = fold_plural(w)) AS f_hit
  FROM (SELECT DISTINCT u.lexeme AS w FROM unnest(to_tsvector('simple', search_words($2))) AS u
        WHERE char_length(u.lexeme) >= 2) AS q
),
-- Typo expansion: the trigram Jaccard similarity of each form of a word with
-- no exact hit and every vocabulary token, counted over shared trigrams.
typo_forms AS (
  SELECT DISTINCT x.form
  FROM words CROSS JOIN LATERAL unnest(ARRAY[w, f]) AS x(form)
  WHERE NOT w_hit AND NOT f_hit AND char_length(x.form) >= 4
),
form_grams AS (
  SELECT form, g.gram, count(*) OVER (PARTITION BY form)::float8 AS n
  FROM typo_forms CROSS JOIN LATERAL token_trigrams(form) AS g(gram)
),
vocab_grams AS (
  SELECT token, g.gram, count(*) OVER (PARTITION BY token)::float8 AS n
  FROM vocab CROSS JOIN LATERAL token_trigrams(token) AS g(gram)
  WHERE EXISTS (SELECT 1 FROM typo_forms)
),
similar_tokens AS (
  SELECT vg.token, count(*) / (min(fg.n) + min(vg.n) - count(*)) AS similarity
  FROM form_grams AS fg JOIN vocab_grams AS vg ON vg.gram = fg.gram
  GROUP BY fg.form, vg.token
),
term_candidates AS (
  SELECT w AS token, CASE WHEN f_hit AND f <> w THEN 0.5 ELSE 1 END::float8 AS weight
  FROM words WHERE w_hit
  UNION ALL
  SELECT f, CASE WHEN w_hit THEN 0.5 ELSE 1 END::float8
  FROM words WHERE f_hit AND f <> w
  UNION ALL
  SELECT fold_plural(token), similarity FROM similar_tokens WHERE similarity >= 0.4
),
terms AS (
  SELECT token, max(weight) AS weight FROM term_candidates GROUP BY token
),
lexical AS (
  SELECT dt.connector, dt.name,
         sum(tm.weight * ln(1 + (st.n - v.df + 0.5) / (v.df + 0.5)) * tf.tf / (1.2 + tf.tf)
             ORDER BY tm.token COLLATE "C") AS score
  FROM terms AS tm
  JOIN doc_tokens AS dt ON dt.token = tm.token
  JOIN vocab AS v ON v.token = tm.token
  JOIN doc_lengths AS dl ON dl.connector = dt.connector AND dl.name = dt.name
  CROSS JOIN stats AS st
  CROSS JOIN LATERAL (SELECT
      CASE WHEN dt.fa > 0 THEN 3.0::float8 * dt.fa / (1 - 0.75::float8 + 0.75::float8 * dl.la / st.avg_a) ELSE 0 END
    + CASE WHEN dt.fb > 0 THEN 2.0::float8 * dt.fb / (1 - 0.75::float8 + 0.75::float8 * dl.lb / st.avg_b) ELSE 0 END
    + CASE WHEN dt.fc > 0 THEN 1.5::float8 * dt.fc / (1 - 0.75::float8 + 0.75::float8 * dl.lc / st.avg_c) ELSE 0 END
    + CASE WHEN dt.fd > 0 THEN 1.0::float8 * dt.fd / (1 - 0.75::float8 + 0.75::float8 * dl.ld / st.avg_d) ELSE 0 END
    AS tf) AS tf
  GROUP BY dt.connector, dt.name
),
lexical_ranked AS (
  SELECT l.connector, l.name,
         row_number() OVER (ORDER BY l.score DESC, d.qualified_name COLLATE "C", d.connector COLLATE "C") AS rank
  FROM lexical AS l JOIN docs AS d ON d.connector = l.connector AND d.name = l.name
  WHERE l.score > 0
),
-- The CASE keeps <=> away from vectors of another length, which it rejects.
-- A cosine above 0 is a distance below 1; a zero vector's NaN is neither.
vector_ranked AS (
  SELECT connector, name,
         row_number() OVER (ORDER BY dist, qualified_name COLLATE "C", connector COLLATE "C") AS rank
  FROM (SELECT connector, name, qualified_name,
               CASE WHEN vector_dims(embedding) = vector_dims($3::vector) THEN embedding <=> $3::vector END AS dist
        FROM tools WHERE user_id = $1 AND embedding_model = $4) AS c
  WHERE dist < 1
  ORDER BY rank
  LIMIT 50
),
fused AS (
  SELECT connector, name, sum(1::float8 / (60 + rank)) AS score
  FROM (SELECT connector, name, rank FROM lexical_ranked
        UNION ALL
        SELECT connector, name, rank FROM vector_ranked) AS r
  GROUP BY connector, name
)
SELECT t.connector, t.definition, t.content_hash, t.embedding, t.embedding_model
FROM fused AS f
JOIN tools AS t ON t.user_id = $1 AND t.connector = f.connector AND t.name = f.name
WHERE coalesce(cardinality($5::text[]), 0) = 0 OR t.connector = ANY($5::text[])
ORDER BY f.score DESC, t.qualified_name COLLATE "C", t.connector COLLATE "C"
OFFSET $6 LIMIT $7`

// Search implements store.Store.
func (s *Store) Search(ctx context.Context, q store.SearchQuery) (store.SearchPage, error) {
	if q.Page < 1 || q.Size < 1 {
		return store.SearchPage{}, fmt.Errorf("search: page %d and size %d must be positive", q.Page, q.Size)
	}
	// One row past the page says whether there is another. A page so far out
	// that its offset would overflow is past any catalog.
	if q.Page-1 > (math.MaxInt64-q.Size-1)/q.Size {
		return store.SearchPage{}, nil
	}
	offset, limit := (q.Page-1)*q.Size, q.Size+1

	var vec *pgvector.Vector
	if q.Vector != nil {
		v := pgvector.NewVector(q.Vector)
		vec = &v
	}
	rows, err := s.pool.Query(ctx, searchSQL, q.UserID, q.Text, vec, q.ModelID, q.Connectors, offset, limit)
	if err != nil {
		return store.SearchPage{}, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	var page store.SearchPage
	for rows.Next() {
		t, err := scanTool(rows)
		if err != nil {
			return store.SearchPage{}, fmt.Errorf("search: %w", err)
		}
		page.Tools = append(page.Tools, t)
	}
	if err := rows.Err(); err != nil {
		return store.SearchPage{}, fmt.Errorf("search: %w", err)
	}
	if len(page.Tools) > q.Size {
		page.Tools, page.HasMore = page.Tools[:q.Size], true
	}
	return page, nil
}
