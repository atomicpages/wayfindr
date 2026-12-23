-- An index for the chain filter of the call log (wayfindr-c35t). ListCalls
-- lists the rounds of one chain for `wayfindr calls --chain <id>` and for
-- `wayfindr calls show <id>`, and with only calls_user_started that read
-- every one of the user's calls to find a few. The index gives the listing
-- an equality seek on the user and the chain. ListCalls writes the filter
-- as a plain `chain = $n`, and only when a chain is named, since the planner
-- cannot seek through `$n IS NULL OR chain = $n`. calls_user_started stays:
-- it serves the newest-first listing and the retention prune.

CREATE INDEX calls_user_chain ON calls (user_id, chain);
