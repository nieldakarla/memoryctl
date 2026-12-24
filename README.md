# memoryctl

Project memory for AI coding agents: a local-first Go CLI that keeps a project's decisions and their reasons, blockers,
tasks and checkpoints in PostgreSQL, and hands an agent a compact, task-specific context before it starts working.

```console
$ memoryctl context --project acme-api --query "rate limit"
{
  "latest_checkpoint": { "id": 6, "title": "Rate limiter: load tested, buckets sized by plan", ... },
  "open_blockers": [],
  "recent_decisions": [ { "id": 5, "title": "Rate-limit per API key with a token bucket sized by plan tier", ... } ],
  "active_tasks": [ { "id": 3, "title": "Add a 429 response test for the bulk endpoint", ... } ]
}
```

## Why

Coding agents start every session cold. They can re-read the code and `git log`, but those don't say **why** the code
is the way it is, what was tried and rejected, what is blocked, or where the last session stopped. So agents ask again,
re-litigate settled decisions, or quietly revert them.

memoryctl stores only that missing part:

- **decisions with their reasons**, superseded rather than overwritten when they change;
- **blockers** and their next action;
- **tasks** not tracked anywhere else;
- **checkpoints**: where a session left off, written for the next one;
- links between items, and refs to files, symbols, commits, tests and URLs.

Agents load it with one command at the start of a task and write to it with one command per record, either through
the CLI or as tools of `memoryctl mcp`, a local MCP server. Everything stays in your PostgreSQL; nothing listens on the
network, and nothing is sent to an external API.

It has been used daily for seven months (April to November 2026) on a production project, where Codex, Claude and its
author wrote 799 items.

## Quickstart (5 minutes)

You need PostgreSQL 14+; the compose file below runs one in Docker (Docker Desktop, Colima, OrbStack, ...).

```bash
# 1. Install: download a binary for macOS, Linux or Windows from the releases page,
#    https://github.com/nunseik/memoryctl/releases, or build it with Go 1.25+:
go install github.com/nunseik/memoryctl/cmd/memoryctl@latest
memoryctl version

# 2. Start PostgreSQL (with pgvector available) on localhost:5433
curl -fsSLO https://raw.githubusercontent.com/nunseik/memoryctl/main/docker-compose.yml
docker compose up -d --wait

# 3. Point memoryctl at it and create the schema
export MEMORY_DATABASE_URL=postgres://memory:memory@localhost:5433/memory
memoryctl init

# 4. Record something and read it back
memoryctl decision --project demo --title "Use a token bucket per API key" \
  --body "Fixed windows let clients burst at window edges."
memoryctl task --project demo --title "Add a 429 test for the bulk endpoint"
memoryctl context --project demo --query "token bucket"
```

Then [set up your agents](docs/agent-setup.md) so they do step 4 on their own.

## Commands

All commands take `--project <key>` (except `init` and `vector-init`), accept `--db <url>` to override
`MEMORY_DATABASE_URL`, and print JSON.

| Command | What it does |
|---|---|
| `init` | Create the `ops_memory` schema. Idempotent. The SQL is embedded in the binary. |
| `context [--query text] [--full]` | Latest checkpoint, open blockers, recent decisions, active tasks; with `--query`, narrowed to the topic plus other relevant hits. |
| `decision`, `blocker`, `task`, `note`, `checkpoint` | Record an item of that type with sensible default status and tags. |
| `add --type kind` | Record any item type, with every field (`--supersedes`, `--priority`, `--confidence`, ...). |
| `status --id n --status value` | Resolve, supersede, archive, ... an item. |
| `list`, `search --query text`, `checkpoints` | Browse and full-text search. |
| `link --from n --to n --type relation` | Relate items (`implements`, `blocks`, `supersedes`, ...). |
| `ref --item n --kind file\|symbol\|commit\|...` | Point an item at code or a URL. |
| `chunk-items`, `embed-sync`, `semantic-search` | Optional semantic search over embeddings ([details](cmd/memoryctl/README.md#embeddings-workflow)). |
| `import-handoff --file handoff.md` | Turn an existing Markdown handoff document into linked items. |
| `purge-imports`, `rename-project` | Maintenance. Both ask for `--yes`. |
| `mcp [--read-only]` | Serve `context`, `search`, `record`, `set_status`, `link` and `ref` as MCP tools over stdio ([setup](docs/agent-setup.md#mcp-server)). |

The full reference is in [`cmd/memoryctl/README.md`](cmd/memoryctl/README.md); the data model is in
[`schema/README.md`](schema/README.md).

## Agent setup

The CLI is the easy part; the instructions that make agents use it well are the product.
[docs/agent-setup.md](docs/agent-setup.md) has:

- a [`MEMORY_WORKFLOW.md`](docs/MEMORY_WORKFLOW.md) template: when to load context, what to record and what not to;
- snippets for `CLAUDE.md` (Claude Code) and `AGENTS.md` (Codex and others);
- [MCP server setup](docs/agent-setup.md#mcp-server) for Claude Code and Codex, as an alternative to shelling out;
- a [Claude Code skill](integrations/claude-code/memoryctl/SKILL.md).

[docs/example-session.md](docs/example-session.md) walks through two agent sessions on one task, with real output.

## Semantic search and local models

Full-text search works out of the box. Semantic search is optional: `embed-sync` embeds items with either the built-in
`hash` embedder (offline, lexical, for testing) or **any local command** you provide, such as a
sentence-transformers model. memoryctl ships no model and calls no API.
See [the embeddings section](cmd/memoryctl/README.md#embeddings-workflow) for the contract and an example script.

## Limitations

- **Agents are imperfect users.** In long sessions they over-record (progress notes, one item per small step) or skip
  recording (most often the closing checkpoint and resolving blockers). Short, always-loaded instructions help; an
  occasional human review of `memoryctl list` keeps the store useful.
- **PostgreSQL is required.** There is no embedded database yet.
- **Full-text search does not stem.** It uses PostgreSQL's `simple` configuration so it works in any language, which
  means `limiting` does not match `limit`. Query with base words.
- **Semantic search scans in memory.** It scores all of a project's embeddings in Go: fine for thousands of chunks, not
  for millions. The optional pgvector column (`vector-init`) is fixed at 1536 dimensions and stays empty for
  models that produce another size.
- **No access control.** Anyone who can connect to the database can read and write every project in it.

## Development

```bash
go test ./...                     # unit and CLI tests
docker compose up -d --wait
MEMORYCTL_TEST_DATABASE_URL=postgres://memory:memory@localhost:5433/memory go test ./...   # plus PostgreSQL integration tests
```

## License

[MIT](LICENSE)
