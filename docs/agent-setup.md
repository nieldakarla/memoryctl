# Setting up agents

memoryctl only helps if agents use it at the right moments: load context before working, record decisions with their
reasons, close what is done, and leave one checkpoint. They do that when the instructions they always read tell them
to. This page gives you those instructions.

There are three pieces. Use the ones your tools support.

1. **A workflow file** in your repository: the rules for reading and writing memory.
   Start from [`MEMORY_WORKFLOW.md`](MEMORY_WORKFLOW.md).
2. **A short pointer** in the file your agent always loads (`CLAUDE.md`, `AGENTS.md`), so the rules apply without
   filling every session's context with them.
3. **Optionally, a Claude Code skill** that carries the commands, loaded only when memory is relevant.

Agents can run the CLI, or call memoryctl's tools through its [MCP server](#mcp-server). The workflow file and the
pointer are useful either way.

## 1. Pick a project key and an environment

Choose one project key per repository (for example `acme-api`) and use it everywhere. Several repositories can share
one database; the key keeps them apart.

Every agent process needs `MEMORY_DATABASE_URL`. Set it in your shell profile or in your agent's environment settings,
not in a committed file if it contains a password.

## 2. Add the workflow file

Copy [`MEMORY_WORKFLOW.md`](MEMORY_WORKFLOW.md) to your repository root, replace `<project-key>`, and adjust the areas.
Keep it short: agents read it when they are about to write memory.

## 3. Point your agent at it

### Claude Code (`CLAUDE.md`)

```markdown
## Project memory

Before meaningful work, load context for the task:
`memoryctl context --project acme-api --query "<topic>"`.
Record durable decisions (with the reason), blockers and follow-up tasks with memoryctl, using `--created-by claude`,
and leave one checkpoint when a session produced durable progress. Follow `MEMORY_WORKFLOW.md` for what to record;
read it before writing memory, not at every session start.
```

### Codex and other agents that read `AGENTS.md`

```markdown
## Project memory

Before meaningful work, load context for the task:
`memoryctl context --project acme-api --query "<topic>"`.
Record durable decisions (with the reason), blockers and follow-up tasks with memoryctl, using `--created-by codex`,
and leave one checkpoint when a session produced durable progress. Follow `MEMORY_WORKFLOW.md` for what to record;
read it before writing memory, not at every session start.
```

Make sure the sandbox lets the agent reach the database: memoryctl needs a network connection to PostgreSQL, even on
`localhost`.

## 4. Optional: the Claude Code skill

[`integrations/claude-code/memoryctl/SKILL.md`](../integrations/claude-code/memoryctl/SKILL.md) holds the same rules
with the exact commands. Copy the `memoryctl` folder to `.claude/skills/` in your repository (or `~/.claude/skills/` for
all projects) and replace `<project-key>`. With the skill installed, the `CLAUDE.md` pointer can shrink to one line
("Use the memoryctl skill for project memory; project key `acme-api`.").

## MCP server

`memoryctl mcp` serves project memory as MCP tools, so an agent calls `context` or `record` directly instead of
building shell commands and parsing their output. Your MCP client starts it as a local process over stdin/stdout;
it listens on no port.

The server is started for one project, fixed with `--project`: every tool reads and writes that project, and an agent
cannot pass another one. It needs `MEMORY_DATABASE_URL` (or `--db`) like any other command, and does not create the
schema: run `memoryctl init` once first.

| Tool | Use it to |
|---|---|
| `context` | load the latest checkpoint, open blockers, recent decisions and active tasks before working |
| `search` | find an earlier decision, blocker or task by its words |
| `record` | create a decision, blocker, task, note or checkpoint, superseding an old decision if needed |
| `set_status` | resolve a blocker or task, or archive an item that no longer applies |
| `link` | relate two items, for example a task that `fixes` a blocker |
| `ref` | point an item at a file, symbol, commit, test, log, issue or URL |

### Claude Code

```bash
claude mcp add memoryctl -- memoryctl mcp --project acme-api
claude mcp get memoryctl          # Status: ✔ Connected
```

The server inherits the environment Claude Code was started in, so `MEMORY_DATABASE_URL` from your shell profile is
enough. Otherwise pass it with `-e MEMORY_DATABASE_URL=...` before `--`. By default `claude mcp add` stores the server in
your local config, for this project only; `--scope project` writes it to a `.mcp.json` file to commit for your team, so keep passwords out of
it.

### Codex

```bash
codex mcp add memoryctl --env MEMORY_DATABASE_URL=postgres://memory:memory@localhost:5433/memory \
  -- memoryctl mcp --project acme-api
```

or, in `~/.codex/config.toml`:

```toml
[mcp_servers.memoryctl]
command = "memoryctl"
args = ["mcp", "--project", "acme-api"]

[mcp_servers.memoryctl.env]
MEMORY_DATABASE_URL = "postgres://memory:memory@localhost:5433/memory"
```

Pass the URL explicitly: do not rely on Codex forwarding your shell environment to the server.

### Read-only

`memoryctl mcp --project acme-api --read-only` registers only `context` and `search`. Use it for an agent that should
use memory but not change it, such as a reviewer. Without it, clients that ask before each tool call still let you
approve every write.

### Shorter instructions

The tools carry the rules for what to record in their descriptions, so the pointer in `CLAUDE.md` or `AGENTS.md` can
be short:

```markdown
## Project memory

Use the memoryctl MCP tools for project memory. Call `context` with the topic before meaningful work, pass
`created_by: claude` (in `AGENTS.md`, your agent's name, such as `codex`) to `record` and `link`, and leave one
checkpoint when a session produced durable progress.
```

Keep `MEMORY_WORKFLOW.md` if you want project-specific rules, such as your areas or what counts as a decision.

### Try it

Start a new session in the repository and ask the agent to load project memory for a topic. It calls `context`. Then
ask it to record a decision; it calls `record`, and `memoryctl list --project acme-api` shows the new item.

## What good memory looks like

- **Decisions carry their reason.** "Token bucket per API key" is half a record; "because fixed windows let clients
  burst at window edges, and customers share NAT egress" is what stops the next agent from reverting it.
- **Changes supersede.** A new decision points at the old one (`--supersedes`), and the old one is marked
  `superseded`, so `context` shows only the current one.
- **Blockers get closed.** A resolved blocker that stays `blocked` misleads every later session.
- **One checkpoint per productive session**, written for the next reader: what is verified, what is blocked, what is
  next, with item ids.
- **No journals.** If `git log` or the diff already says it, it does not belong in memory.

See [example-session.md](example-session.md) for two sessions that follow these rules.

## Known failure modes

Agents follow these instructions imperfectly, especially in long sessions:

- they over-record (progress notes, test results, one item per small step);
- they skip recording, most often the closing checkpoint and resolving blockers;
- they create a new decision instead of superseding the old one.

Short instructions in the always-loaded file help more than long ones. Reviewing `memoryctl list --project <key>` now
and then, and resolving or archiving stale items, keeps `context` useful.
