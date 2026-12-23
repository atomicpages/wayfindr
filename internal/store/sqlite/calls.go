package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/atomicpages/wayfindr/internal/store"
)

// RecordCall implements store.Store. The gateway mints the id itself when it
// seals a payload bound to the row, so that it knows the row's id before the
// call is queued; a supplied one is kept, in canonical form (store.RecordCallID).
func (s *Store) RecordCall(ctx context.Context, c store.Call) error {
	id, err := store.RecordCallID(c.ID)

	if err != nil {
		return fmt.Errorf("record call: %w", err)
	}

	var durationMS sql.NullInt64

	if c.Duration != nil {
		durationMS = sql.NullInt64{Int64: c.Duration.Milliseconds(), Valid: true}
	}

	if _, err := s.db.ExecContext(ctx, `INSERT INTO calls
		(id, user_id, client, token_name, connector, tool, started_at, duration_ms, result, error_kind, error_case, error_text, result_bytes,
			class, definition_hash, profile, token_instance, door, args_bytes, args_fp, result_fp, chain, round, approval, approval_created,
			args_sealed, result_sealed, args_cut, result_cut, captured)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, c.UserID, nullString(c.Client), nullString(c.TokenName), c.Connector, c.Tool, c.StartedAt.UnixMilli(),
		durationMS, string(c.Result), nullString(c.ErrorKind), nullString(c.ErrorCase), nullString(c.ErrorText), c.ResultBytes,
		nullString(c.Class), nullBytes(c.DefinitionHash), nullString(c.Profile), nullString(c.TokenInstance), nullString(c.Door),
		c.ArgsBytes, nullBytes(c.ArgsFP), nullBytes(c.ResultFP), nullString(c.Chain), c.Round,
		nullString(c.Approval), nullString(c.ApprovalCreated),
		nullBytes(c.ArgsSealed), nullBytes(c.ResultSealed), c.ArgsCut, c.ResultCut, c.Captured); err != nil {
		return fmt.Errorf("record call: %w", err)
	}

	return nil
}

// nullBytes stores an absent hash, fingerprint, or sealed payload, nil or
// empty, as NULL, so an empty one and a missing one read back the same, as
// nullString does for text, and no length CHECK sees an empty value. A
// sealed value is never empty, so none is lost that way.
func nullBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}

	return b
}

// callColumns are the columns a call is read by, in the order ListCalls and
// GetCall scan them. The sealed payloads are not among them: a listing never
// carries one, and only GetCall reads them, after these (getCallSQL). The
// cut flags and captured are, being a few bytes each.
const callColumns = `id, user_id, client, token_name, connector, tool, started_at,
	duration_ms, result, error_kind, error_case, error_text, result_bytes,
	class, definition_hash, profile, token_instance, door, args_bytes, args_fp, result_fp, chain, round, approval, approval_created,
	args_cut, result_cut, captured`

// listCallsSQL lists the user's calls that match the filters, newest first.
// It comes in two shapes. A listing that names a chain gets the chain's
// line, listCallsSQLOnChain, and its filtered is materialized
// (listCallsSQLWithChain); no other listing gets either.
//
// filtered applies the filters: ?1 is the user, ?2 is the lower bound on
// started_at (0 for none), ?3 drops ok calls when true, ?4, a JSON array,
// keeps only its connectors when ?5 is not 0, and ?6 with ?7, ?8 with ?9,
// and ?10 with ?11 do the same for the token names, the qualified tool
// names (connector || '.' || tool), and the classes. listCallsSQLOnChain
// keeps only the rounds of the chain ?14 names.
//
// counts numbers the matching requests (GLOSSARY: Matching requests) of each
// group of filtered, one token instance, connector, tool, and argument
// fingerprint, over the rows that were dispatched (duration_ms present) and
// have every key and a chain. A row with a NULL key is in no group, and
// equals no group's, since NULL joins with nothing. listed then joins each
// filtered row to its group's count only when the row itself was
// dispatched, and gives every other row 0. ?12 keeps only rows that read
// two or more, and ?13 limits after that, so a listed row carries the count
// of the whole listing, not of the page.
//
// The chain's equality is in the statement only when the filter names a
// chain, because the planner has to see it to seek calls_user_chain:
// written for every listing as `(?14 IS NULL OR chain = ?14)`, it read the
// user's whole log to find one chain's rounds, index or no index. That
// listing also materializes filtered. counts and listed each read it, and
// the second read, under the ORDER BY, kept calls_user_started and the
// chain as a filter, since without statistics, which the daemon never
// gathers, the planner rates it the cheaper way to be in started_at order:
// the index served one read of two, and one chain's lookup over 100,000
// calls took 77 ms, against 0.4 once both sought. Materialized, filtered
// is read once, by the seek, and the chain's few rounds are sorted from
// there. The other listings stay as they are: listed reads them in
// started_at order and stops at the limit, which a materialized copy of
// the whole listing, 2.5 times slower to list, could not. ?14 is numbered
// last, after ?12 and ?13, which follow it in the text, so that the line
// moves no other parameter.
const (
	// listCallsSQLWith opens the statement, with filtered read from the
	// table again by each CTE that uses it, counts and listed.
	listCallsSQLWith = `WITH filtered AS (`

	// listCallsSQLWithChain opens it for a listing that names a chain,
	// with filtered materialized: read from the table once, into rows
	// both CTEs scan.
	listCallsSQLWithChain = `WITH filtered AS MATERIALIZED (`

	// listCallsSQLFiltered is filtered's body, up to the filters every
	// listing has.
	listCallsSQLFiltered = `
	SELECT ` + callColumns + `
	FROM calls
	WHERE user_id = ?1
	  AND (?2 = 0 OR started_at >= ?2)
	  AND (NOT ?3 OR result <> 'ok')
	  AND (?5 = 0 OR connector IN (SELECT value FROM json_each(?4)))
	  AND (?7 = 0 OR token_name IN (SELECT value FROM json_each(?6)))
	  AND (?9 = 0 OR connector || '.' || tool IN (SELECT value FROM json_each(?8)))
	  AND (?11 = 0 OR class IN (SELECT value FROM json_each(?10)))`

	// listCallsSQLOnChain keeps only the rounds of one chain, ?14.
	listCallsSQLOnChain = `
	  AND chain = ?14`

	// listCallsSQLListed closes filtered and is the rest of the statement:
	// it counts the matching requests, joins each row to its count, and
	// lists. ?12 keeps only rows that read two or more, and ?13 limits
	// after that.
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
WHERE (NOT ?12 OR repeats >= 2)
ORDER BY started_at DESC, id DESC
LIMIT ?13`

	// listCallsSQL is every listing, and listCallsSQLByChain one that
	// names a chain.
	listCallsSQL        = listCallsSQLWith + listCallsSQLFiltered + listCallsSQLListed
	listCallsSQLByChain = listCallsSQLWithChain + listCallsSQLFiltered + listCallsSQLOnChain + listCallsSQLListed
)

// ListCalls implements store.Store.
func (s *Store) ListCalls(ctx context.Context, f store.CallFilter) ([]store.Call, error) {
	if f.Limit <= 0 {
		return nil, errors.New("list calls: limit must be positive")
	}

	var since int64 // 0: no lower bound

	if !f.Since.IsZero() {
		since = f.Since.UnixMilli()
	}

	query, args := listCallsSQL, []any{
		f.UserID, since, f.ErrorsOnly,
		jsonArray(f.Connectors), len(f.Connectors),
		jsonArray(f.Tokens), len(f.Tokens),
		jsonArray(f.Tools), len(f.Tools),
		jsonArray(f.Classes), len(f.Classes),
		f.Repeats, f.Limit,
	}

	// A named chain takes the statement's other shape: its equality, as
	// the last parameter, and a filtered read once.
	if f.Chain != "" {
		query, args = listCallsSQLByChain, append(args, f.Chain)
	}

	rows, err := s.db.QueryContext(ctx, query, args...)

	if err != nil {
		return nil, fmt.Errorf("list calls: %w", err)
	}

	defer func() { _ = rows.Close() }()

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

// getCallSQL reads one call of the user, sealed payloads included: ?1 is
// the user and ?2 the call. It is the one statement that selects them.
const getCallSQL = `SELECT ` + callColumns + `, args_sealed, result_sealed FROM calls WHERE user_id = ?1 AND id = ?2`

// GetCall implements store.Store.
func (s *Store) GetCall(ctx context.Context, userID, id string) (store.Call, error) {
	id, ok := store.CanonicalCallID(id)

	if !ok {
		return store.Call{}, fmt.Errorf("get call: %w", store.ErrNotFound)
	}

	var argsSealed, resultSealed []byte

	c, err := scanCall(s.db.QueryRowContext(ctx, getCallSQL, userID, id), &argsSealed, &resultSealed)

	if errors.Is(err, sql.ErrNoRows) {
		return store.Call{}, fmt.Errorf("get call: %w", store.ErrNotFound)
	}

	if err != nil {
		return store.Call{}, fmt.Errorf("get call: %w", err)
	}

	c.ArgsSealed, c.ResultSealed = argsSealed, resultSealed

	return c, nil
}

// rowScanner is a row as database/sql hands one over: *sql.Row or *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

// scanCall scans one row of callColumns into a Call, then extra, the
// columns a query adds after them.
func scanCall(row rowScanner, extra ...any) (store.Call, error) {
	var (
		c                 store.Call
		client, tokenName sql.NullString
		errKind, errCase  sql.NullString
		errText           sql.NullString
		startedAt         int64
		durationMS        sql.NullInt64
		resultBytes       sql.NullInt64
		result            string

		// The audit columns, in callColumns' order.
		class, profile      sql.NullString
		tokenInstance, door sql.NullString
		chain, approval     sql.NullString
		approvalCreated     sql.NullString
		argsBytes           sql.NullInt64
		round               sql.NullInt64
	)

	if err := row.Scan(append([]any{&c.ID, &c.UserID, &client, &tokenName, &c.Connector, &c.Tool, &startedAt,
		&durationMS, &result, &errKind, &errCase, &errText, &resultBytes,
		&class, &c.DefinitionHash, &profile, &tokenInstance, &door, &argsBytes, &c.ArgsFP, &c.ResultFP,
		&chain, &round, &approval, &approvalCreated,
		&c.ArgsCut, &c.ResultCut, &c.Captured}, extra...)...); err != nil {
		return store.Call{}, err
	}

	c.Client = client.String
	c.TokenName = tokenName.String
	c.StartedAt = time.UnixMilli(startedAt)
	c.Result = store.CallResult(result)
	c.ErrorKind = errKind.String
	c.ErrorCase = errCase.String
	c.ErrorText = errText.String
	c.Class = class.String
	c.Profile = profile.String
	c.TokenInstance = tokenInstance.String
	c.Door = door.String
	c.Chain = chain.String
	c.Approval = approval.String
	c.ApprovalCreated = approvalCreated.String

	if resultBytes.Valid {
		c.ResultBytes = &resultBytes.Int64
	}

	if argsBytes.Valid {
		c.ArgsBytes = &argsBytes.Int64
	}

	if round.Valid {
		r := int(round.Int64)
		c.Round = &r
	}

	if durationMS.Valid {
		d := time.Duration(durationMS.Int64) * time.Millisecond
		c.Duration = &d
	}

	return c, nil
}

// jsonArray is list as the JSON array listCallsSQL's IN clauses read with
// json_each. A []string always encodes.
func jsonArray(list []string) string {
	b, _ := json.Marshal(list)

	return string(b)
}

// PruneCalls implements store.Store.
func (s *Store) PruneCalls(ctx context.Context, userID string, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM calls WHERE user_id = ? AND started_at < ?`,
		userID, before.UnixMilli())

	if err != nil {
		return 0, fmt.Errorf("prune calls: %w", err)
	}

	n, err := res.RowsAffected()

	if err != nil {
		return 0, fmt.Errorf("prune calls: %w", err)
	}

	return n, nil
}

// PruneCallPayloads implements store.Store. Only rows that hold a payload
// match, so each reports its own and a second prune over them reports 0;
// captured and the cut flags are not set, so each row keeps them.
func (s *Store) PruneCallPayloads(ctx context.Context, userID string, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE calls SET args_sealed = NULL, result_sealed = NULL
		WHERE user_id = ? AND started_at < ? AND (args_sealed IS NOT NULL OR result_sealed IS NOT NULL)`,
		userID, before.UnixMilli())

	if err != nil {
		return 0, fmt.Errorf("prune call payloads: %w", err)
	}

	n, err := res.RowsAffected()

	if err != nil {
		return 0, fmt.Errorf("prune call payloads: %w", err)
	}

	return n, nil
}
