-- The captured payloads of a call (ADR 0026,
-- docs/internal/plans/audit-trail.md): the arguments as sent and the result
-- the agent got back, each sealed with the master key by the gateway, as a
-- credential's token is. The store holds them as opaque bytes and never
-- opens them; only the admin API does. A sealed value's length varies with
-- its plaintext, so there is no CHECK on it.
--
-- Sealing always adds a version byte, a nonce, and a tag, so a sealed value
-- is never empty: a captured call that sent no arguments stores a sealed
-- empty value, which is told from NULL. NULL is a payload that was never
-- captured (the call's class was not selected, or no result came back) and
-- one that the payload prune (PruneCallPayloads) cleared.
--
-- captured is set when the row's payloads were sealed and outlives them: the
-- prune clears the blobs and leaves it, so a row still says it was
-- captured, since deleted. args_cut and result_cut say the payload was cut
-- at capture_max_bytes. Rows from before this migration keep NULL and 0.

ALTER TABLE calls ADD COLUMN args_sealed BLOB;                                                -- the sealed arguments; NULL when not captured, or once the prune cleared them
ALTER TABLE calls ADD COLUMN result_sealed BLOB;                                              -- the sealed result; NULL when no result was captured, or once the prune cleared them
ALTER TABLE calls ADD COLUMN args_cut INTEGER NOT NULL DEFAULT 0 CHECK (args_cut IN (0, 1));     -- 1: the arguments were cut at the cap
ALTER TABLE calls ADD COLUMN result_cut INTEGER NOT NULL DEFAULT 0 CHECK (result_cut IN (0, 1)); -- 1: the result was cut at the cap
ALTER TABLE calls ADD COLUMN captured INTEGER NOT NULL DEFAULT 0 CHECK (captured IN (0, 1));     -- 1: this row's payloads were sealed; kept after the prune clears them
