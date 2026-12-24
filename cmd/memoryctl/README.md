# `memoryctl`

`memoryctl` is a local-first CLI for project memory: it stores the decisions, blockers, tasks and checkpoints of a
project in PostgreSQL, so coding agents (and people) can load a compact context before working instead of
rediscovering it.

It listens on no network port and calls no external service. `memoryctl mcp` serves the same memory to MCP clients
over stdin/stdout.

## Commands

- `init`: create the `ops_memory` schema (embedded in the binary; `--schema path` applies another file)
- `vector-init`: optional: add a `pgvector` column (needs the extension; see `schema/README.md`)
- `context`: load a compact session summary with checkpoint, blockers, decisions, tasks, and optional relevant hits
- `add`: create a memory item
- `checkpoint`: create a session checkpoint quickly
- `decision`: record a durable decision quickly
- `blocker`: record a blocker quickly
- `task`: record a task quickly
- `note`: record a general note quickly
- `list`: list memory items with filters
- `chunk-items`: split memory items into searchable chunks
- `embed-sync`: generate/store embeddings for chunks
- `semantic-search`: search chunk embeddings by similarity
- `search`: full-text search items
- `checkpoints`: list latest checkpoints
- `status`: update item status
- `link`: create a typed relationship between items
- `ref`: attach a file / symbol / commit / test / log / URL reference
- `import-handoff`: parse a Markdown handoff into a checkpoint plus linked section items
- `purge-imports`: safely delete imported handoff records by `source_kind`
- `rename-project`: move every record from one project key to another, in one transaction
- `mcp`: serve project memory as MCP tools over stdio (see [MCP server](#mcp-server))

## Database selection

- `--db url`, accepted by every command, wins.
- Otherwise `MEMORY_DATABASE_URL`.
- Otherwise memoryctl stops with an error. It does not read `DATABASE_URL`: that usually points at your application's
  database, and `init` would create the `ops_memory` schema there.

## Example

```bash
export MEMORY_DATABASE_URL=postgres://memory:memory@localhost:5433/memory
memoryctl init
memoryctl context --project acme-api --query "rate limiting"
memoryctl context --project acme-api --query "rate limiting" --full
memoryctl checkpoint \
  --project acme-api \
  --title "Rate limiter: token bucket in place, load test blocked"
memoryctl decision \
  --project acme-api \
  --title "Use a token bucket per API key" \
  --body "Fixed windows let clients burst at window edges; a token bucket smooths that."
memoryctl blocker \
  --project acme-api \
  --title "Staging Redis is shared with another team"
memoryctl task \
  --project acme-api \
  --title "Add a 429 response test for the bulk endpoint"
memoryctl add \
  --project acme-api \
  --type note \
  --title "Load test numbers before the refactor" \
  --status active \
  --tags perf,redis \
  --area rate-limiting
memoryctl search --project acme-api --query "token bucket"
memoryctl chunk-items --project acme-api
memoryctl embed-sync --project acme-api --provider hash
memoryctl semantic-search --project acme-api --query "burst traffic" --provider hash
memoryctl import-handoff \
  --project acme-api \
  --file docs/HANDOFF.md \
  --dry-run
memoryctl purge-imports --project acme-api --yes
memoryctl rename-project --from acme --to acme-api --yes
```

## Import behavior

- creates one `checkpoint` for the imported handoff
- creates one linked item per `##` / `###` section
- skips empty container-only headings so shell sections do not become noisy memory items
- attaches a file ref back to the source handoff for each imported item
- records an `imported` event for the checkpoint and imported sections
- supports `--dry-run` so you can inspect the plan before writing to PostgreSQL
- classifies each section with rules: built-in generic ones by default, or your own with `--rules file.json`

### Classification rules

Section rules match the section **heading**; the first match sets the item type, status and tags. A section that
matches no rule becomes an `active` note. Content rules match the heading **and body**; every match adds its tags, and
the first match that names an `area` or `platform` sets it. Matching ignores case and must start at a word boundary
(`decision` matches "Decisions"; `done` does not match "abandoned").

The built-in rules only look at headings: decision(s), blocker/blocked, implemented/done/shipped/completed, to
test/test next/to verify/verification, next step/todo/to do/follow-up, current state/current status/status. They
infer no tags, area or platform from content. A rules file replaces them entirely:

```json
{
  "sections": [
    { "match": ["decision"], "type": "decision", "status": "verified", "tags": ["decision"] },
    { "match": ["risk", "open question"], "type": "issue", "status": "watching" },
    { "match": ["next step", "todo"], "type": "task", "status": "proposed" }
  ],
  "content": [
    { "match": ["redis", "cache"], "tags": ["caching"], "area": "caching" },
    { "match": ["oauth", "login", "session token"], "tags": ["auth"], "area": "auth" },
    { "match": ["ios"], "platform": "ios" }
  ]
}
```

`type` and `status` must be values the schema allows (see the `CHECK` constraints in `schema/schema.sql`); the file is
validated before anything is written.

## Embeddings workflow

- run `chunk-items` first to populate `ops_memory.memory_chunks`
- run `embed-sync` to attach embeddings to those chunks
- run `semantic-search` to retrieve similar chunks by cosine similarity
- embeddings are stored in PostgreSQL even without `pgvector`
- `vector-init` is optional acceleration, not required for the workflow to work

### Providers

- `hash` (default): built in, offline, 1536 dimensions. It hashes words, so it finds shared vocabulary, not meaning.
  Use it to try the pipeline and in tests.
- `command`: runs any local command you give it (`--command` or `MEMORY_EMBEDDING_COMMAND`) through `sh -lc`. This is
  how you plug in a real model. memoryctl ships none and calls no external API.

### `command` provider contract

- memoryctl writes JSON to the command's stdin: `{"model":"<--model value>","dimensions":<n>,"texts":["...", "..."],"purpose":"passage"}`.
  `dimensions` is 0 unless `MEMORY_EMBEDDING_DIMENSIONS` is set. `purpose` is `"passage"` for `embed-sync` and
  `"query"` for `semantic-search`; commands that ignore unknown JSON fields keep working.
- The command writes JSON to stdout: `{"vectors":[[...], [...]]}`, one vector per text, in the same order.
- Vectors in one batch must all have the same length. Any length works; set `MEMORY_EMBEDDING_DIMENSIONS` to reject
  others. memoryctl normalizes them.
- Use the same `--provider`, `--command` and `--model` for `embed-sync` and `semantic-search`: vectors from different
  models are not comparable.
- The optional `vector-init` column is filled only by models that produce 1536-dimensional vectors; others work without
  it (see `schema/README.md`).

### Example: a local sentence-transformers model

A minimal embedder script, here with `intfloat/multilingual-e5-small` (384 dimensions, runs on CPU). Any model
`sentence-transformers` can load works the same way.

```python
#!/usr/bin/env python3
# embed.py: pip install sentence-transformers
import json, sys
from sentence_transformers import SentenceTransformer

request = json.load(sys.stdin)
model = SentenceTransformer("intfloat/multilingual-e5-small")
# e5 models expect different prefixes for queries and stored passages.
prefix = "query: " if request.get("purpose") == "query" else "passage: "
texts = [prefix + t for t in request["texts"]]
vectors = model.encode(texts, normalize_embeddings=True).tolist()
json.dump({"vectors": vectors}, sys.stdout)
```

```bash
export MEMORY_EMBEDDING_COMMAND="python3 /path/to/embed.py"
memoryctl chunk-items --project acme-api
memoryctl embed-sync --project acme-api --provider command --model e5-small
memoryctl semantic-search --project acme-api --provider command --model e5-small --query "burst traffic"
```

The script loads the model on every call, which costs a few seconds. For many calls, run the model in a small local
HTTP server and make the command a `curl` to it.

If your script embedded every text the same way before `purpose` existed (an earlier version of this example used
`query: ` for both sides), re-embed what is already stored once you switch: `embed-sync` only embeds chunks that have
no embedding by default, so old and new chunks would otherwise use different prefixes.

```bash
memoryctl embed-sync --project acme-api --provider command --model e5-small --missing-only=false
```

`--limit` defaults to 200 chunks per run; use `--limit` and `--offset` to cover a larger project.

## MCP server

`memoryctl mcp --project <key>` runs an [MCP](https://modelcontextprotocol.io) server over stdin/stdout, for an MCP
client such as Claude Code or Codex to start. Setup for both is in
[`docs/agent-setup.md`](../../docs/agent-setup.md#mcp-server).

Flags:

- `--project key` (required): the project every tool call reads and writes. Tools take no project argument, so an
  agent cannot reach another project.
- `--read-only`: register only `context` and `search`.
- `--db url`: as for every command; otherwise `MEMORY_DATABASE_URL`.

Tools, each returning the JSON the matching command prints:

| Tool | Matches | Registered with `--read-only` |
|---|---|---|
| `context` | `context [--query]` | yes |
| `search` | `search --query [--type] [--status] [--limit]` | yes |
| `record` | `decision`, `blocker`, `task`, `note`, `checkpoint`, with `supersedes` | no |
| `set_status` | `status --id --status` | no |
| `link` | `link --from --to --type [--created-by]` | no |
| `ref` | `ref --item --kind` with label, path, symbol, commit, lines and URL | no |

An item ID from another project gets the same error as a missing one. The server writes nothing but the protocol to
stdout; errors go to stderr.

## Daily workflow

- use `context` at the start of a work session
- use `checkpoint` once at the end of a session that produced durable progress (state, blockers, next step)
- use `decision` when something becomes a durable rule or direction
- use `blocker` for active risks or unresolved constraints
- use `task` for concrete next actions
- use `note` for smaller observations that do not deserve a stronger type
- keep any handoff file small and let PostgreSQL hold the detailed memory

## Context output

- `context` is compact by default to keep token cost low for session bootstrap
- use `context --full` only when you need full item bodies and metadata for deeper inspection
