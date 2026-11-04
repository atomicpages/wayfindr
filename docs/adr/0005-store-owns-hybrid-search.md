# 0005 — Each store implements hybrid search; SQLite computes cosine in Go

Status: Accepted (2026-11-03). Amended 2026-11-03: SQLite lexical search moved
from FTS5 to an in-memory index; a top-K neighbor cutoff replaced the similarity
floor, because a fixed floor depends on the embedding model.

## Context

A local catalog holds at most a few thousand entries. sqlite-vec would need a
cgo or WASM driver (ADR 0002). Postgres deployments have `pgvector` and should
let the database do the work.

## Decision

There is one `Store` interface with exactly two implementations. Each one
implements the whole hybrid search: lexical matches plus the top-K vector
neighbors, fused with reciprocal-rank fusion, then paginated.

- **SQLite (default)**: SQLite is persistence only. The store keeps an
  in-memory index of the catalog (loaded at open, updated on every write) and
  runs both lexical scoring (BM25 over tokenized fields plus trigram similarity
  for typo tolerance) and cosine similarity in Go. FTS5 was rejected because its
  trigram tokenizer matches substrings but does not tolerate typos
  (`creat_isue` must find `create_issue`).
- **Postgres**: `pgvector` (`<=>` cosine) plus `pg_trgm` and full-text search,
  fused in SQL.

Embeddings are optional. The provider is any OpenAI-compatible `/v1/embeddings`
endpoint (`base_url`, `model`, `dimensions`, optional `api_key`). If it is not
configured, or unreachable, search is fuzzy-only for the affected entries and
queries.

What gets embedded: the qualified name, title, description, and parameter names
and descriptions. Entries are re-embedded only when their content hash changes.
Changing the model or its dimensions re-embeds the whole catalog.

## Consequences

- First run needs no API key.
- At SQLite scale, a brute-force scan takes under a millisecond. If catalogs
  ever reach hundreds of thousands of entries, revisit this.
- Ranking must be deterministic so that pages are stable.
