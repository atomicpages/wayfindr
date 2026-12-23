-- What each call resolved to (ADR 0014, amended): the audit columns of a
-- call. All are nullable. Rows from before this migration keep NULL, and
-- nothing is backfilled. None holds an argument or a result: the
-- fingerprints are keyed digests, and the rest is metadata.

ALTER TABLE calls ADD COLUMN class text;
ALTER TABLE calls ADD COLUMN definition_hash bytea CHECK (octet_length(definition_hash) = 32);
ALTER TABLE calls ADD COLUMN profile text;
ALTER TABLE calls ADD COLUMN token_instance text;
ALTER TABLE calls ADD COLUMN door text;
ALTER TABLE calls ADD COLUMN args_bytes bigint;
ALTER TABLE calls ADD COLUMN args_fp bytea CHECK (octet_length(args_fp) = 16);
ALTER TABLE calls ADD COLUMN result_fp bytea CHECK (octet_length(result_fp) = 16);
ALTER TABLE calls ADD COLUMN chain text;
ALTER TABLE calls ADD COLUMN round integer;
ALTER TABLE calls ADD COLUMN approval text;
ALTER TABLE calls ADD COLUMN approval_created text;  -- when that approval entry was created, RFC 3339 with nanoseconds in UTC: the exact form `wayfindr approvals` sends back. TEXT on purpose: a timestamptz keeps only microseconds
