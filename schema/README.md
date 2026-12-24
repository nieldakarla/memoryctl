# Schema

The SQL that `memoryctl` applies. Both files are embedded in the binary (`embed.go`), so `memoryctl init` and
`memoryctl vector-init` work from an installed binary without this directory. Pass `--schema` or `--vector-file` to
apply a modified copy instead.

| File | Applied by | What it does |
|---|---|---|
| `schema.sql` | `memoryctl init` | Creates the `ops_memory` schema and its tables. Idempotent: safe to rerun after upgrading. |
| `vector.sql` | `memoryctl vector-init` | Optional. Enables the `pgvector` extension and adds a `vector(1536)` column with an index. |

All tables live in the `ops_memory` PostgreSQL schema, so the store can share a database with other data without
name clashes. A dedicated database is still the simplest setup.

## Tables

- `memory_items`: the records: checkpoints, decisions, tasks, blockers, issues, verifications, state snapshots,
  artifacts, features, notes. Each has a type, a status, a title, an optional Markdown body, tags and an optional
  `supersedes_item_id`. Old conclusions are marked `superseded`, not overwritten.
- `memory_links`: typed relations between items.
- `memory_events`: an append-only timeline of what happened to each item.
- `memory_refs`: pointers from an item to files, symbols, commits, docs, tests, logs, issues or URLs.
- `memory_chunks`: searchable text chunks of items, with their embeddings (`embedding_json`).

The allowed values for item types, statuses, link types, event types, ref kinds and source kinds are the `CHECK`
constraints in `schema.sql`.

## pgvector

`vector-init` is not needed for semantic search: `semantic-search` scores the embeddings stored in
`embedding_json` in Go. The `vector(1536)` column is filled only to allow SQL-side similarity queries later.

Its dimension is fixed at 1536, the size of the built-in `hash` embedder. With an external model of another dimension (for
example 384 or 768), `embed-sync` stores the embeddings in `embedding_json` and leaves the column `NULL`, so
`vector-init` has no benefit for that model, but does no harm.
