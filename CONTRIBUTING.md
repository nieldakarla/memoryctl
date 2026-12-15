# Contributing to memoryctl

Thanks for your interest. memoryctl is a small project with one maintainer, so small, focused changes get reviewed
fastest.

## Before you start

- **Small fixes** (typos, docs, an obvious bug with a test): open a pull request directly.
- **Anything else:** comment on the issue first, or open one, and say how you plan to solve it. This matters most for
  issues labeled `help wanted`, where the design is usually still open.
- **`good first issue when unblocked`** marks a good first issue that depends on unfinished work. Please wait: it
  becomes a `good first issue` automatically once everything it is blocked by is closed.
- **One issue per pull request.** If you spot something else along the way, open a separate issue or PR rather than
  widening the current one.

## Changes that need discussion first

Please agree on the approach in an issue before writing code for:

- **`schema/schema.sql`.** `memoryctl init` re-applies this file on every run against existing databases, so every
  statement must be idempotent. Statements that rewrite or delete existing rows (backfills, data migrations) also
  change users' recorded memory and need an explicit decision on how and when they run.
- **New commands, flags or changed CLI output.** Agents parse the JSON output, so changes to it are breaking changes.
- **New dependencies.**

## Development setup

You need Go (the version in `go.mod`) and Docker for the PostgreSQL integration tests.

```sh
go test ./...                     # unit and CLI tests
docker compose up -d --wait       # PostgreSQL with pgvector on localhost:5433
MEMORYCTL_TEST_DATABASE_URL=postgres://memory:memory@localhost:5433/memory go test ./...
```

Before opening a pull request, make sure CI will pass:

```sh
gofmt -l .                        # must print nothing
go vet ./...
MEMORYCTL_TEST_DATABASE_URL=... go test -race -count=1 ./...
```

## Pull requests

- Add or update tests for the behavior you change. Store changes need PostgreSQL integration tests.
- If you change how a command behaves, update the docs that describe it: `README.md`, `docs/`, and the agent
  instructions under `integrations/`.
- Use [Conventional Commits](https://www.conventionalcommits.org/) for the PR title (`feat:`, `fix:`, `docs:`, `ci:`,
  ...), and reference the issue (`Closes #123`).
- Keep the description short: what changed, why, and how you tested it.

## AI-assisted contributions

You're welcome to use coding agents. You are still the author: please read and understand every line you submit,
run the tests yourself, and be ready to answer review questions about the change. Pull requests that are much larger
than the issue asks for, or that the author can't explain, will be closed.

## License

By contributing, you agree that your contributions are licensed under the project's [MIT License](LICENSE).
