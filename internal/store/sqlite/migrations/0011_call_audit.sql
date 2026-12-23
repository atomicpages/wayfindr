-- What each call resolved to (ADR 0014, amended): the audit columns of a
-- call. All are nullable. Rows from before this migration keep NULL, and
-- nothing is backfilled. None holds an argument or a result: the
-- fingerprints are keyed digests, and the rest is metadata.
--
-- The hash and the two fingerprints are checked for their length, as
-- Postgres checks them (0015_call_audit.sql), so a wrong-length one is
-- refused by either driver and never stored. length() counts the bytes of
-- a BLOB. NULL passes a CHECK, so a call that set none is never refused.

ALTER TABLE calls ADD COLUMN class TEXT;                                                 -- 'read' | 'write' | 'destructive': the class of the catalog entry at call time; NULL when no entry was resolved
ALTER TABLE calls ADD COLUMN definition_hash BLOB CHECK (length(definition_hash) = 32);  -- 32 bytes: SHA-256 of the definition the call was validated against; NULL when no entry was resolved
ALTER TABLE calls ADD COLUMN profile TEXT;                                               -- the profile the request named; NULL for none
ALTER TABLE calls ADD COLUMN token_instance TEXT;                                        -- the client token's instance, such as 'nightly@1763000000000'; NULL when unknown
ALTER TABLE calls ADD COLUMN door TEXT;                                                  -- 'mcp' | 'admin': which entry took the call
ALTER TABLE calls ADD COLUMN args_bytes INTEGER;                                         -- size of the arguments as sent; 0 for none
ALTER TABLE calls ADD COLUMN args_fp BLOB CHECK (length(args_fp) = 16);                  -- 16 bytes: the argument fingerprint
ALTER TABLE calls ADD COLUMN result_fp BLOB CHECK (length(result_fp) = 16);              -- 16 bytes: the result fingerprint; NULL when no result came back, and for input_required
ALTER TABLE calls ADD COLUMN chain TEXT;                                                 -- the id shared by every round of one logical call
ALTER TABLE calls ADD COLUMN round INTEGER;                                              -- 1 for a plain call, then 2, 3, ... for each answer
ALTER TABLE calls ADD COLUMN approval TEXT;                                              -- the approval id of a pending, denied, or expired refusal, or of the approval the call spent; NULL when no approval was involved
ALTER TABLE calls ADD COLUMN approval_created TEXT;                                      -- when that approval entry was created, RFC 3339 with nanoseconds in UTC: the exact form `wayfindr approvals` sends back, so a row joins the decision it was shown for. TEXT on purpose, not a time as the other timestamps here: a timestamp keeps only microseconds
