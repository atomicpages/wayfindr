package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/atomicpages/wayfindr/internal/store"
)

// RecordCall implements store.Store. StartedAt is truncated to the
// millisecond, as SQLite stores it. The gateway mints the id itself when it
// seals a payload bound to the row, so that it knows the row's id before the
// call is queued; a supplied one is kept, in canonical form (store.RecordCallID).
func (s *Store) RecordCall(ctx context.Context, c store.Call) error {
	id, err := store.RecordCallID(c.ID)

	if err != nil {
		return fmt.Errorf("record call: %w", err)
	}

	var durationMS *int64

	if c.Duration != nil {
		ms := c.Duration.Milliseconds()
		durationMS = &ms
	}

	if _, err := s.pool.Exec(ctx, `INSERT INTO calls
		(id, user_id, client, token_name, connector, tool, started_at, duration_ms, result, error_kind, error_case, error_text, result_bytes,
			class, definition_hash, profile, token_instance, door, args_bytes, args_fp, result_fp, chain, round, approval, approval_created,
			args_sealed, result_sealed, args_cut, result_cut, captured)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25,
			$26, $27, $28, $29, $30)`,
		id, c.UserID, nullable(c.Client), nullable(c.TokenName), c.Connector, c.Tool, c.StartedAt.Truncate(time.Millisecond),
		durationMS, string(c.Result), nullable(c.ErrorKind), nullable(c.ErrorCase), nullable(c.ErrorText), c.ResultBytes,
		nullable(c.Class), nullableBytes(c.DefinitionHash), nullable(c.Profile), nullable(c.TokenInstance), nullable(c.Door),
		c.ArgsBytes, nullableBytes(c.ArgsFP), nullableBytes(c.ResultFP), nullable(c.Chain), c.Round,
		nullable(c.Approval), nullable(c.ApprovalCreated),
		nullableBytes(c.ArgsSealed), nullableBytes(c.ResultSealed), c.ArgsCut, c.ResultCut, c.Captured); err != nil {
		return fmt.Errorf("record call: %w", err)
	}

	return nil
}

// nullableBytes stores an absent hash, fingerprint, or sealed payload, nil
// or empty, as NULL, so an empty one and a missing one read back the same,
// as nullable does for text, and no CHECK sees an empty value. A sealed
// value is never empty, so none is lost that way.
func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}

	return b
}

// callColumns are the columns a call is read by, in the order ListCalls and
// GetCall scan them. The ids are cast to text, as a row scans them, and
// keep their names, which listCallsSQL's CTEs select them by. The sealed
// payloads are not among them: a listing never carries one, and only
// GetCall reads them, after these (getCallSQL). The cut flags and captured
// are, being a byte each.
const callColumns = `id::text AS id, user_id::text AS user_id, client, token_name, connector, tool, started_at,
	duration_ms, result, error_kind, error_case, error_text, result_bytes,
	class, definition_hash, profile, token_instance, door, args_bytes, args_fp, result_fp, chain, round, approval, approval_created,
	args_cut, result_cut, captured`

// listCallsSQL lists the user's calls that match the filters, newest first.
// It comes in two shapes, which differ only in listCallsSQLOnChain: a
// listing that names a chain gets that line, and no other listing does.
//
// filtered applies the filters: $1 is the user, $2 is the lower bound on
// started_at (NULL for none), $3 drops ok calls when true, and $4, $5, $6,
// and $7 keep only the listed connectors, token names, qualified tool names
// (connector || '.' || tool), and classes when non-empty.
// listCallsSQLOnChain keeps only the rounds of the chain $10 names.
//
// counts numbers the matching requests (GLOSSARY: Matching requests) of each
// group of filtered, one token instance, connector, tool, and argument
// fingerprint, over the rows that were dispatched (duration_ms present) and
// have every key and a chain. A row with a NULL key is in no group, and
// equals no group's, since NULL joins with nothing. listed then joins each
// filtered row to its group's count only when the row itself was
// dispatched, and gives every other row 0. $8 keeps only rows that read
// two or more, and $9 limits after that, so a listed row carries the count
// of the whole listing, not of the page.
//
// The chain's equality is in the statement only when the filter names a
// chain, so that the planner seeks calls_user_chain with it, as it does on
// SQLite: written for every listing as `$10::text IS NULL OR chain = $10`,
// a parameter that is NULL for most listings, it could only filter the
// user's calls row by row. $10 is numbered last, after $8 and $9, which
// follow it in the text, so that the line moves no other parameter; an
// unused $n would also have no type for Postgres to infer.
const (
	// listCallsSQLFiltered is the statement up to the filters every
	// listing has.
	listCallsSQLFiltered = `WITH filtered AS (
	SELECT ` + callColumns + `
	FROM calls
	WHERE user_id = $1
	  AND ($2::timestamptz IS NULL OR started_at >= $2)
	  AND (NOT $3 OR result <> 'ok')
	  AND (coalesce(cardinality($4::text[]), 0) = 0 OR connector = ANY($4::text[]))
	  AND (coalesce(cardinality($5::text[]), 0) = 0 OR token_name = ANY($5::text[]))
	  AND (coalesce(cardinality($6::text[]), 0) = 0 OR connector || '.' || tool = ANY($6::text[]))
	  AND (coalesce(cardinality($7::text[]), 0) = 0 OR class = ANY($7::text[]))`

	// listCallsSQLOnChain keeps only the rounds of one chain, $10.
	listCallsSQLOnChain = `
	  AND chain = $10`

	// listCallsSQLListed counts the matching requests, joins each row to
	// its count, and lists: $8 keeps only rows that read two or more, and
	// $9 limits after that.
	listCallsSQLListed = `
),
counts AS (
	SELECT token_instance, connector, tool, args_fp, COUNT(DISTINCT chain) AS repeats
	FROM filtered
	WHERE duration_ms IS NOT NULL AND token_instance IS NOT NULL AND args_fp IS NOT NULL AND chain IS NOT NULL
	GROUP BY token_instance, connector, tool, args_fp
),
listed AS (
	SELECT filtered.*, COALESCE(counts.repeats, 0) AS repeats
	FROM filtered
	LEFT JOIN counts ON filtered.duration_ms IS NOT NULL
		AND counts.token_instance = filtered.token_instance
		AND counts.connector = filtered.connector
		AND counts.tool = filtered.tool
		AND counts.args_fp = filtered.args_fp
)
SELECT ` + callColumns + `, repeats
FROM listed
WHERE (NOT $8 OR repeats >= 2)
ORDER BY started_at DESC, id DESC
LIMIT $9`

	// listCallsSQL is every listing, and listCallsSQLByChain one that
	// names a chain.
	listCallsSQL        = listCallsSQLFiltered + listCallsSQLListed
	listCallsSQLByChain = listCallsSQLFiltered + listCallsSQLOnChain + listCallsSQLListed
)

// ListCalls implements store.Store.
func (s *Store) ListCalls(ctx context.Context, f store.CallFilter) ([]store.Call, error) {
	if f.Limit <= 0 {
		return nil, errors.New("list calls: limit must be positive")
	}

	var since *time.Time

	if !f.Since.IsZero() {
		since = &f.Since
	}

	query, args := listCallsSQL, []any{f.UserID, since, f.ErrorsOnly,
		f.Connectors, f.Tokens, f.Tools, f.Classes, f.Repeats, f.Limit}

	// The chain's equality joins the statement only when a chain is
	// named, as its last parameter.
	if f.Chain != "" {
		query, args = listCallsSQLByChain, append(args, f.Chain)
	}

	rows, err := s.pool.Query(ctx, query, args...)

	if err != nil {
		return nil, fmt.Errorf("list calls: %w", err)
	}

	defer rows.Close()

	var calls []store.Call

	for rows.Next() {
		var repeats int64

		c, err := scanCall(rows, &repeats)

		if err != nil {
			return nil, fmt.Errorf("list calls: %w", err)
		}

		c.Repeats = int(repeats)
		calls = append(calls, c)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list calls: %w", err)
	}

	return calls, nil
}

// getCallSQL reads one call of the user, sealed payloads included: $1 is
// the user and $2 the call. It is the one statement that selects them.
const getCallSQL = `SELECT ` + callColumns + `, args_sealed, result_sealed FROM calls WHERE user_id = $1 AND id = $2`

// GetCall implements store.Store.
func (s *Store) GetCall(ctx context.Context, userID, id string) (store.Call, error) {
	// Postgres refuses an id that is not a UUID as invalid input (22P02),
	// so it is turned into ErrNotFound before it gets that far.
	id, ok := store.CanonicalCallID(id)

	if !ok {
		return store.Call{}, fmt.Errorf("get call: %w", store.ErrNotFound)
	}

	var argsSealed, resultSealed []byte

	c, err := scanCall(s.pool.QueryRow(ctx, getCallSQL, userID, id), &argsSealed, &resultSealed)

	if errors.Is(err, pgx.ErrNoRows) {
		return store.Call{}, fmt.Errorf("get call: %w", store.ErrNotFound)
	}

	if err != nil {
		return store.Call{}, fmt.Errorf("get call: %w", err)
	}

	c.ArgsSealed, c.ResultSealed = argsSealed, resultSealed

	return c, nil
}

// rowScanner is a row as pgx hands one over: pgx.Row or pgx.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanCall scans one row of callColumns into a Call, then extra, the
// columns a query adds after them.
func scanCall(row rowScanner, extra ...any) (store.Call, error) {
	var (
		c                 store.Call
		client, tokenName *string
		errKind, errCase  *string
		errText           *string
		durationMS        *int64
		resultBytes       *int64
		result            string

		// The audit columns, in callColumns' order.
		class, profile      *string
		tokenInstance, door *string
		chain, approval     *string
		approvalCreated     *string
	)

	if err := row.Scan(append([]any{&c.ID, &c.UserID, &client, &tokenName, &c.Connector, &c.Tool, &c.StartedAt,
		&durationMS, &result, &errKind, &errCase, &errText, &resultBytes,
		&class, &c.DefinitionHash, &profile, &tokenInstance, &door, &c.ArgsBytes, &c.ArgsFP, &c.ResultFP,
		&chain, &c.Round, &approval, &approvalCreated,
		&c.ArgsCut, &c.ResultCut, &c.Captured}, extra...)...); err != nil {
		return store.Call{}, err
	}

	c.Client = deref(client)
	c.TokenName = deref(tokenName)
	c.Result = store.CallResult(result)
	c.ErrorKind = deref(errKind)
	c.ErrorCase = deref(errCase)
	c.ErrorText = deref(errText)
	c.ResultBytes = resultBytes
	c.Class = deref(class)
	c.Profile = deref(profile)
	c.TokenInstance = deref(tokenInstance)
	c.Door = deref(door)
	c.Chain = deref(chain)
	c.Approval = deref(approval)
	c.ApprovalCreated = deref(approvalCreated)

	if durationMS != nil {
		d := time.Duration(*durationMS) * time.Millisecond
		c.Duration = &d
	}

	return c, nil
}

// PruneCalls implements store.Store.
func (s *Store) PruneCalls(ctx context.Context, userID string, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM calls WHERE user_id = $1 AND started_at < $2`, userID, before)

	if err != nil {
		return 0, fmt.Errorf("prune calls: %w", err)
	}

	return tag.RowsAffected(), nil
}

// PruneCallPayloads implements store.Store. Only rows that hold a payload
// match, so each reports its own and a second prune over them reports 0;
// captured and the cut flags are not set, so each row keeps them.
func (s *Store) PruneCallPayloads(ctx context.Context, userID string, before time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE calls SET args_sealed = NULL, result_sealed = NULL
		WHERE user_id = $1 AND started_at < $2 AND (args_sealed IS NOT NULL OR result_sealed IS NOT NULL)`, userID, before)

	if err != nil {
		return 0, fmt.Errorf("prune call payloads: %w", err)
	}

	return tag.RowsAffected(), nil
}
