# Development notes

Run commands from the repository root:

```sh
make test
make check
make build
```

`make build` also runs `make hooks`, which points `core.hooksPath` at
`.githooks/`. The pre-commit hook blocks staged files over 5,000 tokens
(bytes / 4) and says how to split them. Lockfiles, binaries, vendored and
generated files are skipped. Files in `.githooks/token-baseline` were already
over the limit and only warn. That list may only shrink. Run
`.githooks/token-size --all` to check the whole tree.

The Go module is under `engine/`. `make packages` builds the local native npm
packages when Node.js is available. It does not publish anything.

## Releases

Releases need Go, `tar`, `zip`, `sha256sum` and an authenticated `gh`, not CI.

```sh
make release TAG=v0.2.0   # archives and checksums.txt in dist/release
```

To publish, rename the `## Unreleased` heading in `CHANGELOG.md` to the version,
merge, then tag `main`. The `engine/` tag lets `go install ...@latest` resolve
the module, which lives in a subdirectory.

```sh
git tag v0.2.0 && git tag engine/v0.2.0
git push origin v0.2.0 engine/v0.2.0
make publish TAG=v0.2.0
```

Pushing a `v*` tag also runs the release workflow, which calls the same script.
Whichever runs first publishes, and the other leaves the existing release alone.

## Code map

For a warm report, follow `collect` and `scanLocal` in
[report.go](../engine/internal/cli/report.go) into
[`RunSaving`](../engine/internal/ingest/ingest.go). The [scan cache](../engine/README.md#scan-cache)
stores parsed usage records. A wrapper and its underlying agent can both record
the same work, so Dagda checks for duplicates and linked sessions after combining
the readers' results. `RunCached` takes the same path and waits for the cache to
be written. To check this step from the repository root, run its test with
`(cd engine && go test ./internal/ingest -run '^TestRunCachedRerunsDedupAndRuntimeOverlap$')`.

| Area | Code to read first |
| --- | --- |
| Command routing | `engine/internal/cli/cli.go` chooses a command and reports errors. |
| Help and flags | `engine/internal/cli/help.go` defines commands and focused help. `options.go` parses and validates report flags. |
| Command work | `report.go` scans and renders reports. `agents.go` lists catalog entries. `price.go` reads rate history. `turns.go`, `export.go`, `card.go` and `mcp.go` hold the commands of the same name. |
| Terminal output | `render.go` and `table.go` lay out tables, `overview.go` draws the summary charts, and `output.go` and `theme.go` decide colour. |
| Provider registration and discovery | `engine/internal/ingest/registry.go` owns identifiers, constructors, coverage and source selection. Provider files keep their source-specific parsing and accounting contracts. |
| Scan execution and reconciliation | `engine/internal/ingest/ingest.go` runs readers, removes duplicates and excludes proven runtime overlaps. |
| Scan caching | `engine/internal/ingest/cache.go` stores parsed usage and checks source metadata before reuse. `cache_log.go` holds the append-only file that Claude Code, Codex and Amp logs share. Prices and global reconciliation run again for each report. |
| Reporting | `engine/internal/report/` filters normalized turns and builds report rows. |
| Pricing | `engine/internal/pricing/` loads embedded effective-dated rates and local overrides. `engine/cmd/pricing-sync/` builds the embedded dataset. |
| Billing | `engine/internal/cost/` picks a rate and labels how a call was billed. `engine/internal/plans/` reads plan and payment files. |
| Plan windows | `engine/internal/statusline/` handles the Claude Code hook and `engine/internal/planstore/` keeps the windows it reports. |
| Project identity | `engine/internal/projectmeta/` reads moved and deleted worktrees from host apps such as T3 Code. `engine/internal/report/project.go` applies them. |

The source contracts and limits behind each reader are in the
[provider evidence notes](README.md).
