# §8 Key sequences

Part of the [Wayfindr technical design](../design.md). Go code cites this file
as "design §8".

**`call_tool` with an expiring OAuth token**

```
Client ─call_tool(linear.create_issue)─► gateway ─GetTool/validate─► Manager.Call
  Manager ─session.CallTool─► SDK transport ─RoundTrip─► Broker.Transport
    expiry-60s < now → singleflight refresh → seal+PutCredential → set Bearer
  ─► upstream ─200─► CallToolResult unchanged ─► Client
  (401 → forced refresh + one replay; 403 insufficient_scope → needs_auth step-up)
```

**`call_tool` from a remote client with an approval gate** (ADR 0024)

```
Client ─call_tool(slack.post_message, args)─► gateway ─…validate…─► gated? (rule matches, not exempt)
  gate: key = (client instance, tool, digest(args)); no entry → new pending entry
  ◄─ isError "needs the owner's approval … (approval a3f2)"   (upstream not touched)
Owner: wayfindr approvals / console ─POST /admin/approvals/a3f2/approve─► entry granted (1 hour); the daemon records
  one approval_granted event (ADR 0027): the id, its creation instant, the tool, the token instance, a keyed fingerprint
Client ─call_tool(same tool, same args)─► gate: granted → entry removed (spent) ─► Manager.Call ─► upstream ─► result
  (changed args → another key → another pending entry; a repeat while pending → the same id)
```

**First-time OAuth**

```
wayfindr auth login slack ─POST /admin/auth/slack─► Flows.Start (lookup, OAuth check; flow enters the table as starting)
  probe 401 challenge → discover (PRM → AS metadata → legacy) → register (client_id | CIMD | DCR) → state+PKCE → arm
◄─ {flow_id, authorize_url}; CLI opens browser, long-polls /admin/auth/flows/{id}
Browser → AS consent → 302 http://127.0.0.1:7777/oauth/callback?code&state[&iss]
  Flows.HandleCallback: consume state, config still current?, check iss, exchange code (+verifier, resource),
    seal+store under the row lock (config checked again there)
  OnCredentialChanged(CredentialChange{stored, grant}) → daemon: one credential_stored event (ADR 0027);
    (recovery, in the background) Manager.CredentialChanged → state ready
    (the new session's OnToolsChanged → Syncer.Request) → Syncer.Await
◄─ long-poll returns done with slack's row; CLI prints "Authorized slack." "slack is ready (42 tools)."
```

**A cloud agent signs in with OAuth** (ChatGPT, ADR 0022): the whole flow,
from the 401 challenge to a refresh, is the sequence diagram in
[§7.11](7.11-oauthserver.md).

**Revoke**

```
wayfindr auth logout slack ─DELETE /admin/credentials/slack─► recovery.revoke: take slack's turn
  (a recovery still running finishes first)
  Manager.Drop → session DELETE ─► Broker.Transport (token still stored) ─► upstream ends the session
  Broker.Revoke: cancel flows + delete the row (row lock) → OnCredentialChanged(CredentialChange{revoked;
    the grant only for an unattended grant's held token}) → daemon: one credential_revoked event, with a detail
    only when a grant is named; recovery queued on the turn
  give up the turn → (recovery) Manager.CredentialChanged → no token → needs_auth (no_credential)
◄─ {connector, result: slack's row in needs_auth}; CLI prints "Revoked the credential of slack." and the row
```

**A sync replaces a tool's definition** (ADR 0027)

```
Syncer.syncOnce: ListTools → fetch (tools list applied; each store.Tool carries its class)
  → ApplySync, one transaction: PlanCatalog sorts the list (insert, update, touch, delete) by the definition hash,
    tools + connector_sync are written, each listed tool's version is upserted and the one each change or removal
    replaced is retired → on commit, and only then, the CatalogDiff (each tool added, changed, or removed, with
    the hashes, the classes, and the fields that differed)
OnSync(SyncStats{Diff}) → daemon: poll.synced, operatorMetrics.synced, then toolEvents(diff), one event per tool
  → events.Record: off, a detail over 4 KiB, refused by CheckEvents, or a full queue (1024) → dropped and counted;
    else queued → the writer's RecordEvents batch → events rows
```

**A call reads against the definition it ran under** (ADR 0027)

```
gateway callCore: GetTool → Class + DefinitionHash (the schema cache's key) on the call row → call log
wayfindr calls show <id> → GET /admin/calls/{id} → admin.callDefinition:
    no hash on the row                           → definition {state: "none"}
    Store.GetToolVersion(user, connector, hash)  → version      → {state: "available", class, name, first_seen,
                                                                      last_seen, retired_at?, text}
                                                 → ErrNotFound  → {state: "missing", definition_hash}
                                                      (the definition was replaced before versions were kept)
startup (daemon.New): SeedToolVersions, one transaction, before any call or sync: backfill definition_hash, seed a version
prune (at start, then hourly, while [events] retention > 0): PruneEvents(before now − retention), then
  PruneToolVersions(before the same cutoff): retired versions only, and named by no retained call
  (definition_hash) nor event (definition_hash, previous_definition_hash); a current version is never a candidate
```
