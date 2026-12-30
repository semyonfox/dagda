# Dagda CLI reference

The Go engine is the primary application. For installation, project origins and
accuracy limits, see the [project README](../README.md).

## Commands

The command list is flat. `summary` is the default report, and the command is
`dagda`.

```
summary                 overview with terminal charts; default is the last 30 days
hourly | daily | weekly | monthly usage over time
session                 usage by session
model                   usage by model
project                 usage by project
turns                   most expensive calls and cache misses; --jsonl for every call
card                    a PNG of your usage to share
agents [NAME ...]       provider coverage and detected source paths
price MODEL [MODEL ...] effective-dated API list rates
export                  usage records for --import on another machine
statusline              Claude Code status line hook, also available as dagda-statusline
mcp                     MCP server on stdio for coding agents
version                 build version
```

Use `dagda help COMMAND` or `dagda COMMAND --help` for a command's flags, defaults
and examples. `sessions`, `models`, `projects` and `providers` are aliases for
`session`, `model`, `project` and `agents`; existing commands keep working.

`agents` accepts identifiers as well as flags. Flags may appear before or after
names: `dagda agents --installed` lists detected sources, and
`dagda agents cursor copilot --json` filters the catalog. Unknown names and flags
are errors.

`summary` and `card` default to the last 30 local calendar days, including today.
`--since`, `--until` or `--last` replaces that default. `--all-time`, abbreviated `-a`,
includes all available history, including undated records. It works on every
report command and cannot be combined with date bounds. Other report commands
already default to all available history. Usage logs stay local.

A bounded summary also shows the same filters over the window of equal
length just before it, as `previous_period` in JSON.

Report flags can be used without a command name: `dagda -a` is an all-time
summary, and `dagda --plain` is a summary without charts.

See the [complete 58-adapter inventory](../docs/provider-inventory.md) for local
readers, explicit imports, credits-only sources and unsupported source limits.
`agents --json` includes coverage status and whether explicit selection is required.

## Command name and data paths

Run `dagda` for reports. The separate `dagda-statusline` executable runs the
Claude Code status line hook.

Configuration lives in `~/.dagda`, caches in a `dagda` directory under the
user cache directory, and environment variables use the `DAGDA_` prefix.

`make build` from the repository root builds both executables in `dist/`.
To install both with Go, run `go install ./cmd/dagda ./cmd/dagda-statusline`
from `engine/`. The generated npm launcher package exposes both commands.

## Calls and cache misses

`dagda turns` ranks single calls by list cost, then lists cache misses: calls
in one session and model that sent most of the previous prompt again instead
of reading it from cache. Its EXTRA column is what the call cost above the same
tokens at the cache-read rate, and IDLE is the gap before it, usually the
reason the cache expired. A miss needs at least 20,000 cached tokens before it
and has to re-send at least half of the previous prompt while the prompt stays
at least 80% as large, which keeps compaction out. Subagent calls share their
parent's session id but not its prompt, so they are ranked but not checked.

`dagda turns --jsonl` writes every matched call as one JSON object per line
with its tokens, list cost and billing route, for `jq`, DuckDB or a log
pipeline. Unpriced calls carry `"unpriced": true`.

## Usage card

`dagda card` writes `dagda-card.png`, 2400x1260 pixels, for the last 30 days by
default. It draws a till receipt with your top three models by list price, the
rest as "everything else", then tokens, the share read from cache, sessions,
active days and the total at API list prices. Beside it are your total tokens,
your longest run of days, a square for each day and your top agents by tokens.

Each square has the colour of the agent that used the most tokens that day, and a
stronger colour means more tokens. Periods over 40 days get a column for each
week. Periods over 53 weeks show the last 53 there and count everything else in
full.

Report filters apply. `--light` swaps the dark background, `--no-cost` shows
tokens instead of prices and `-o FILE.png` names the file.

The card is safe to make on a stream. The picture, its file and the command's
messages leave out project names, paths, branches, session titles and accounts.
Agent and model names come from logs, so they can hold any text. The card only
draws names in Dagda's agent list or its published prices, and adds the rest up
as "everything else". A model named only in your own price file goes there too.
Flags you mistype are still repeated back to you.

## Branches

Claude Code records the git branch of every call and Codex the branch a
session started on. `--group-by branch` splits a report by it, as in
`dagda project dagda --group-by branch`, and per-call JSON carries `branch`.
A detached checkout records no branch. Other agents don't record one yet.

## OpenTelemetry

`dagda turns --otlp http://127.0.0.1:4318` sends every matched call as an
OpenTelemetry log record over OTLP/HTTP JSON, with `service.name=dagda`,
`event.name=dagda.call`, `gen_ai.request.model`, token counts,
`dagda.list_cost_usd` (absent on an unpriced call, which has
`dagda.unpriced`), agent, session, project and branch. A base URL gets
`/v1/logs` appended. Loki drops a call sent twice with the same content, but
other backends may not, and many refuse old timestamps, so send recent ranges
with `--since` or `--last`. Calls the collector says it rejected are counted
apart from the sent ones and make the command exit 1.

## MCP server

`dagda mcp` serves read-only tools to a coding agent over stdio:
`usage_report`, `expensive_calls`, `list_agents` and `model_price`. Each call
runs dagda once with `--json`, so an answer matches the command line, and long
lists are capped at 25 rows unless the call sets `limit`.

```sh
claude mcp add dagda -- dagda mcp
codex mcp add dagda -- dagda mcp
```

## Filters and output

```
--all-time / -a          all available history; incompatible with date bounds
--since / --until DATE   inclusive local-day bounds, YYYY-MM-DD
--last N                the current period and N-1 before it: weeks for weekly,
                        months for monthly, days otherwise
--timezone ZONE         IANA zone for day and hour keys, e.g. Europe/Dublin
--agent NAME            repeatable, or comma-separated
--model NAME            repeatable, or comma-separated
--project NAME          path, folder name or printed label; repeatable
--session ID            session id or id prefix; repeatable
--subagents MODE        include (default) | only | exclude
--group-by DIMS         nested detailed reports: hour, day, week, month, agent,
                        model, provider, project, branch, session; "none" for flat
--compact               abbreviated counts in detailed tables
--no-cost               leave dollar figures out of a table, for sharing
--verbose               scan, cache and deduplication diagnostics
--no-cache               read source logs without using or updating the scan cache
--no-history             skip saved usage and leave it unchanged
--import FILE           merge records from dagda export on another machine; repeatable
--json                  machine-readable output
--limit N               cap on displayed rows; 0 means no cap
--no-color              disable colour; also honours NO_COLOR
--plain                 omit summary bars
```

Summary charts show seven rows by default; `--limit N` changes that cap and
`--limit 0` lifts it. The daily chart selects the latest recorded days; models
and agents are ranked by list cost. Chart limits never reduce the totals or JSON
output. Summary JSON includes the daily series and all dimension aggregates.

Detailed tables narrow their text columns to fit the terminal; figures are never
shortened. Output to a pipe or file is left whole, and setting `COLUMNS` forces
a width.
`--group-by` adds nested data to JSON and detailed tables; summary charts stay flat.
Detailed timeline and session views default to a model breakdown. `project` stays
flat by default, ranked by list cost, so it remains a useful overview; add
`--group-by model` when the per-model detail is needed. Naming projects, as in
`dagda project dagda`, switches to the per-model view.

`project`, `model` and `session` take names directly: `dagda project dagda`,
`dagda model opus` and `dagda session 5e2c0a91` are the same as `--project`,
`--model` and `--session`. Sessions match by id prefix.

`--project` first accepts a recorded path, a folder name or the label the
project report prints, such as `apps/orbit`. `--model` first accepts the
recorded or resolved model id. If nothing matches exactly, both fall back to a
case-insensitive substring of the displayed name, then to a name a typo or two
away. A loose match prints what it picked to stderr and JSON records it in
`filter_matches`, so a widened filter is never silent.

Project grouping normalizes path separators. An exact Codex session link from
an active T3 project takes precedence; otherwise live Git metadata groups nested
CWDs and linked worktrees under the main checkout. Unambiguous worktree
records from T3 Code, Paradev, Emdash, Vibe Kanban and Claude Squad also
recover deleted, archived or paused worktrees. A worktree two hosts place in
different repos stays separate. Unknown or ambiguous paths stay
separate rather than being guessed together. JSON project rows retain their
recorded CWDs in `project_paths`.

```sh
./dist/dagda -a
./dist/dagda summary --all-time --agent claude,codex
./dist/dagda summary --since 2026-08-01 --until 2026-08-31 --json
./dist/dagda daily --group-by agent,model
./dist/dagda project dagda
./dist/dagda session --project dagda --limit 10
```

## Combining machines

Each machine only sees its own logs, and adding two machines' totals counts any
session copied between them twice, such as a T3 thread moved to another
environment. Export the records on one machine and merge them into a report on
the other:

```sh
ssh laptop dagda export | dagda -a --import -
dagda export --output laptop.dagda   # then copy it over
dagda -a --import laptop.dagda --import desktop.dagda
```

Use `--output` on Windows PowerShell to keep compressed records intact.
PowerShell 7.4 and later [preserve native byte streams](https://learn.microsoft.com/en-us/powershell/module/microsoft.powershell.core/about/about_redirection#example-7-redirecting-binary-data-from-a-native-command)
when redirecting stdout to a file or piping it directly to another native command.

`export` writes the machine's deduplicated call records: identities,
timestamps, models, project paths and token counts, never transcripts or
prices. It covers all history. Use `--agent` to select sources and `--no-cache`
to read them directly. Write to a file with `--output FILE` or `-o FILE`,
or pipe stdout to another command.

The file uses gzipped gob so different Dagda versions can read it. JSON was about 9 times the
size and 4 times slower to read. 618k records come to 30MB and read in about
2 seconds.

`--import` runs imported records through the same identity dedupe as local
ones, so a copied call counts once and keeps the local session and project.
The importing machine applies its own prices, filters and project grouping.
Each record carries its project's origin URL with any credential stripped, so
a repository cloned at different paths on two machines is one project. A
project with no clone on the importing machine groups under its origin, such
as `github.com/owner/repo`.
JSON reports `imported_duplicates_dropped`, and `--verbose` shows it.

Identities that name a source file use its place under the home directory, so
a store copied from `/home/me` on Linux to `/Users/me` on macOS still matches.
The path is compared in the case the disk records, so two spellings of one
store match and two stores that differ only by case stay apart.
Identities that are only a file and a line number, such as LingTai ledger rows
without a call id or Cursor dashboard CSV rows, can't be trusted across
machines and are exported without one. Match those records one for one by
agent, session, model, time and token counts. Two identical entries in one
file still count twice. Unmatched records without an id count towards
`imported_unkeyed` and produce a warning. Point `DAGDA_CURSOR_CSV` at the
account's export on one machine only, since it already covers them all.

Both machines should run the same dagda version. Reports warn when an export
came from different reader code, because an identity that changed between
versions won't match.

## Saved usage

By default, reports and exports save the native usage records they read. Run
`dagda -a` to include older logs a date filter would skip. Once an agent
removes a log, Dagda can still price its saved calls and include them in
exports. It cannot recover calls deleted before the first scan. Imports,
explicit replacement exports and saved SDK streams do not populate this
history.

Reports say how many calls came from saved usage on stderr and in
`totals.retained_records` when the count is non-zero. `turns --jsonl` marks
those calls with `"retained":true`. Restoring or moving the logs does not
add another copy. Historical prices and filters still apply.

The files live in `$XDG_STATE_HOME/dagda/history`, falling back to
`~/.local/state/dagda/history`. They contain call and session ids, project
paths, models, timestamps, token counts and billing attributes. They do
not contain prompts or answers.

A folder chosen with an agent's own setting, such as `CLAUDE_CONFIG_DIR` or
`CODEX_HOME`, has its own history, unless it is the default folder. Reports
for one account's folder don't include calls saved from another's. If you
move an agent's logs and point the setting at the new folder, calls whose
logs were already gone stay in the history of the old one.

Use `--no-history` for one run or set `DAGDA_HISTORY=off` to disable both
reading and writing. `--no-cache` only bypasses the scan cache. To clear saved
usage, close Dagda and move the history directory aside, or remove just the
agent's `.dagda` file. Scanning again will save calls still on disk.
Keep a backup before clearing it if you need records whose logs have gone.

If a save is cut short, the next run warns once, uses the last complete
snapshot and saves a new one after the damaged part. If saved calls inside the
file are damaged, Dagda warns when it needs them and keeps saving new ones. A
file it can't read at all, or one from a newer version, produces a warning on
each run and is left alone. Restore a backup or move the file aside to start a
fresh history.

## Scan cache

Reports cache parsed usage under the operating system's user cache directory,
in `dagda/scans`. On Linux this is normally
`~/.cache/dagda/scans`, or `$XDG_CACHE_HOME/dagda/scans`.

Dagda keeps one usage cache per agent under `dagda/scans/logs` for Claude Code,
Codex, Amp, Gemini, Junie, Muse Code, OpenClaw transcripts, Pi, free-pi,
Kimchi, Oh My Pi, Gajae Code, Senpi, Qoder, Qwen, Sable and Raven.
When a log changes, Dagda appends the replacement records. Once more than
half the cache file is out of date Dagda rewrites it.

For uncompressed Claude Code and Codex logs of at least 8 MiB, Dagda
prepares a checksum if the log changed in the last hour or has grown since
the previous scan. After an append it reads all the old bytes to verify
their XXH3 checksum, then parses the new lines. An edit to the old bytes
or an unfinished line at the previous end triggers a full scan.

Dagda also rescans when a Claude reply spans the two parts or a Codex
rollout needs its parent or mixes accounting formats. For standalone
Codex rollouts it saves the active turn ID or the last token counters
and sequence number to pick up where it left off.

Senpi checks for new task logs even if the parent is unchanged. Gemini
checks the project index and OpenClaw checks its current session bindings.
Dagda reads OpenClaw's database on each run.

Antigravity, Cursor IDE and SDK, OpenCode, Hermes, Kilo Code, MiMo Code,
Zed, Goose, Forge, ZCode and Warp cache the whole scan. Other readers scan
their sources on every run. When a reader reports an error, Dagda retries
the affected log or scan next time so the warning stays visible.

The cache stores normalised accounting records and the state needed to
check and resume a scan. Prices,
report filters, project grouping, duplicate detection and runtime overlap checks
are recomputed on each run. `--no-cache` reads the sources directly without
reading or updating this cache. `--verbose` counts hits and misses per provider.
Reusing some files in a changed provider does not count as a hit.

A report with a start date leaves out Claude Code and Codex logs last written more
than two days before it. The summary also counts the period before its own, so
it reads back twice as far. A transcript is read with its subagents and side
questions if any of them is recent. Everything is read when filtering by model,
project or session, when importing, or when another agent's call points to a
session that wasn't found.

Cache reuse checks source file metadata and directory membership, including
SQLite WAL changes. Sources changed during a scan are not saved as a stable
result. Missing, corrupt or unwritable cache files fall back to a fresh scan.
Parsed results are keyed on the parser code itself, so rebuilding or
reinstalling the same parsers keeps the cache and any parser change drops it.
Records are stored in a compact binary layout with a checksum on each one, so a
write cut short by a crash costs a second read of that log and nothing else.
On Linux and macOS the per-log check also includes the file number and
change time, so replacing a log with one of the same size and date invalidates
its entry. Use `--no-cache` if an edit can preserve all the metadata.

Summaries keep a small `.windows` index beside the Codex usage cache.
It holds file and row checksums, byte positions, lengths and a flag for
whether a verified append can reuse the position. Dagda reads the actual
plan details from the log and checks the reset time on each summary.
`--no-cache` skips this index too.

Dagda shares repeated session details between calls. When building a new
log cache it writes records to a temporary file as each log finishes,
then renames the file once the scan succeeds.

The CLI delays the first garbage collection to a soft threshold of
320 MiB, then restores Go's usual pacing. Large exports can reclaim the
scan earlier, before buffering the compressed file's contents. Peak
memory can exceed the threshold. Setting `GOGC` or `GOMEMLIMIT` disables
both adjustments.

## Cursor usage

Cursor's IDE database is discovered automatically on Linux, macOS and Windows:

```sh
./dist/dagda daily --agent cursor --plain
```

Only recorded token counters are included. Cursor often leaves those counters
empty, so the reader reports missing usage and cannot recover a complete history.
Its local input counters have no cache breakdown and stay unclassified and
unpriced. `DAGDA_CURSOR_DB` can point to a database in a custom data directory.

For fuller history, `DAGDA_CURSOR_CSV` optionally selects a usage export containing
the request date, model, input, output, cache and total token columns:

```sh
DAGDA_CURSOR_CSV=/path/to/usage.csv ./dist/dagda daily --agent cursor --plain
```

The CSV replaces local database history entirely, preventing overlap. Replace
that file when downloading a newer export. Reports read the current
snapshot, so rerunning a report does not accumulate earlier imports. Identical
rows within one export remain separate requests. See the
[CSV format and accounting limits](../docs/provider-evidence-next-cli.md#cursor-dashboard-csv).

Local Cursor SDK stores under `~/.cursor/projects/` are read by default. This
is where T3 Code and other `@cursor/sdk` hosts record headless runs:

```sh
./dist/dagda daily --agent cursor-agent --plain
```

This reads SDK runs, not ordinary Cursor CLI or ACP transcripts, which record
no token counts. Each terminal run gives measured token buckets and is priced
at its selected model as an aggregate, at base rates. Routed `auto` runs stay
unpriced because the store does not record the model they ran on. SDK 1.4 and later write
gross input that includes cached tokens, and the reader splits it back into
disjoint buckets. Saved SDK results remain available through
`DAGDA_CURSOR_AGENT_DIR`.

The IDE database and SDK stores never hold the same run, so they combine in one
report. The dashboard CSV does bill SDK runs, so while `DAGDA_CURSOR_CSV` is set
the SDK source needs `--agent cursor-agent` and reports and exports both reject
selecting `cursor` and `cursor-agent` together. Neither importer fetches account
data automatically.

## Plan costs

Optionally configure `~/.dagda/plans.json`:

```json
{
  "subscriptions": [
    { "agent": "codex", "name": "My coding plan", "monthly_usd": 100 }
  ]
}
```

Configured plan costs are prorated over the matched activity window, including
its first and last local days. They are separate from API list value and are not
an invoice total. Model/project filters do not allocate a subscription's cost to
that subset of usage. Without a plans file, the CLI does not invent a plan cost.

### Recorded payments

Add receipts to the `payments` array in the same file.

```json
{
  "payments": [
    {
      "id": "example-receipt-1",
      "provider": "Example provider",
      "agent": "codex",
      "date": "2026-09-01",
      "currency": "EUR",
      "amount_minor": 2300
    }
  ]
}
```

Use integer cents for EUR and USD, or pence for GBP. Negative amounts record
refunds. Exact duplicate IDs count once. Conflicting IDs, invalid dates and
unsupported currencies return an error. Keep receipts in your local plans file.

`dagda -a` includes payments even before the first usage log. `--since` and
`--until` include both endpoints and use local calendar dates. `--agent`
matches the optional `agent` field. Model, project, session and subagent
filters omit recorded payments.

The terminal shows totals for each currency and provider. JSON includes
`recorded_payments`. Payments, monthly plan estimates and API list value
are separate figures. Each payment stays in its original currency.

## Plan windows

The summary shows each agent's own subscription rate-limit windows: the
five-hour and weekly percentages the agent itself reports, with their reset
times and how long ago they were seen. They are the agent's figures, not an
estimate from token counts, and an agent that has reported none shows nothing.
`--json` carries them as `plan_windows`.

- Codex writes its windows into its session logs. Dagda looks at the five
  most recently modified rollouts across all Codex homes and uses the
  newest reading by observation time.
- Claude Code only hands them to a status line command. Configure
  `~/.claude/settings.json`:

  ```json
  { "statusLine": { "type": "command", "command": "dagda-statusline" } }
  ```

  `dagda-statusline` records the windows under the user cache directory and
  prints them on one line, so it can be the status line itself. It ships next
  to `dagda` in the release archives. It is `dagda statusline` without the
  agent readers. Use the release binary on `PATH` to avoid starting a Node
  launcher on each render. To keep an existing status line
  script, give it the same input afterwards:

  ```sh
  input=$(cat)
  printf '%s' "$input" | dagda-statusline >/dev/null
  printf '%s' "$input" | ~/.claude/my-statusline.sh
  ```

Windows exist only for Claude Pro and Max subscribers and only after the first
response of a session. A window past its reset time is not shown, in the table
or in JSON; one whose reset the agent did not give is dropped once its own
length has passed since it was seen. Several Claude Code sessions may run the
hook with different figures: within one window the highest stands, and a later
reset time wins.

## Pricing

A successful refresh checks whether the downloaded file matches the layout
produced by `pricing-sync`. Dagda can then look up a rate by binary search.
The existing `pricing.json.checked` file holds two checksums for that layout.
Dagda reads the price file on every run. When the checksums differ or the
layout is unfamiliar, it builds the index in memory.

Rates in `internal/pricing/data/pricing.json` are embedded in the executable.
Unknown prices remain explicit, and usage predating the available price history
uses the earliest rate with a disclosure in the report.

Maintainer commands, from `engine/`:

```sh
go run ./cmd/pricing-sync -dry-run
go run ./cmd/pricing-sync
```

Pricing sync fetches current data over the network.
Override rates using `~/.dagda/pricing.json` in the same schema, or set
`DAGDA_PRICING_FILE` to an override file. A file that cannot be read or parsed
stops the report with an error.

The same file can map an agent's opaque model id to a released model for both
display and list-rate accounting. For example, Z.ai revealed Ox Alpha as
GLM-5.3-Flash, while OpenCode recorded it under `x-preview-f-free`:

```json
{
  "schema": 2,
  "aliases": {
    "x-preview-f-free": "glm-5.3-flash"
  }
}
```

Aliases are exact after normalization. The original id remains in raw ingested
turn data, while reports group it under the canonical model.

## Development and packaging

From the repository root, run `make test`, `make check`, and `make build`.
`make packages` additionally requires Node.js and cross-compiles six native
packages plus the npm launcher into `engine/dist/npm`. Publishing is separate;
use the local binary to test this checkout. Distributed packages include the MIT
licence notice.

The [provider inventory](../docs/provider-inventory.md) describes all 58 audited adapters.
The [contributor map](../docs/development.md) points to the CLI, ingest,
reporting and pricing packages.

## GitHub Copilot

GitHub Copilot needs no Dagda-specific setup. The reader checks
the default `~/.copilot/session-store.db` (or an already-configured
`COPILOT_HOME`) for its schema-gated observed `assistant_usage_events` table.
This is a local implementation detail, not a documented Copilot reporting API,
so unknown layouts are skipped. It reads the already-written
`session-state/*/events.jsonl` shutdown aggregate and VS Code's persisted
`chatSessions` records when they contain complete
`modelTotals` fields and identify a recognized GitHub Copilot chat participant
(legacy `github.copilot.*` or current non-CLI Copilot Agent Host ID). The
Copilot CLI Agent Host shares the native session journal, so its duplicate
VS Code copy is excluded. The scanner never enables OpenTelemetry or reads
debug logs.
VS Code session storage includes chat payloads, but the scanner neither retains
nor reports prompt/response text and never uses those fields for accounting.

Valid CLI request rows remain authoritative. Cumulative shutdown snapshots
become interval deltas. The reader subtracts request rows at or before the
shutdown only when every token bucket reconciles, then adds the uncovered
residual. Later requests remain separate. Conflicting buckets produce a warning
and keep only exact rows. If model identifiers differ, any reconciled residual
has unknown model attribution and stays unpriced. An invalid request row
invalidates its session/model group; a matching shutdown aggregate can replace
that group with a diagnostic.

Shutdown residuals and VS Code totals are aggregates and use base context
pricing. Resets and compaction boundaries disclose possible missing history.
A session with neither usable native source, or an older/changed schema without
complete counters, remains unavailable rather than estimated. Copilot's scalar
cache-write field can be incomplete for a compaction row; the reader retains
its total tokens and reports that split as uncertain.

### Optional Copilot file exports

Dagda also reads Copilot CLI's existing OpenTelemetry JSON-lines file
when `COPILOT_OTEL_FILE_EXPORTER_PATH` is set. Native scanning remains the
default. To opt into Copilot's local exporter, use the same environment for
Copilot and Dagda:

```sh
mkdir -p "$HOME/.copilot"
export COPILOT_OTEL_FILE_EXPORTER_PATH="$HOME/.copilot/otel.jsonl"
copilot
dagda summary --agent copilot
```

The scanner reads completed model-call spans with recorded token counts and a
conversation ID. It ignores metric rollups and message content. If a conversation
already has native usage, the native records win for that entire conversation;
the two sources have no shared per-request identity, so mixing partial records
could double-count calls. Exported spans fill conversations with no native
usage. Dagda never enables the exporter itself.

The file path and span fields follow the
[Copilot CLI OpenTelemetry reference](https://docs.github.com/en/copilot/reference/copilot-cli-reference/cli-command-reference#opentelemetry-monitoring).

## VS Code extensions and remote servers

Copilot Chat, Cline and Roo Code keep their data in a VS Code style `User`
directory. Dagda checks every place one lives:

- the desktop config dir for Code, Insiders, Code - OSS and VSCodium, which is
  `~/.config` (or `XDG_CONFIG_HOME`) on Linux, `~/Library/Application Support`
  on macOS and `%APPDATA%` on Windows
- Flatpak installs under `~/.var/app`
- the remote server an editor installs over SSH, WSL or a container:
  `~/.vscode-server`, `~/.vscode-server-insiders`, `~/.vscodium-server`,
  and `~/.vscode-remote` for Codespaces and dev containers. Extensions running
  remotely store their data there, so run dagda on the remote machine.

Cline and Roo also run in Cursor, Windsurf and Trae, so their stores are read
from those editors and their servers (`~/.cursor-server` and so on) too.
Copilot Chat is read only from VS Code builds, because the forks replace VS
Code's chat with their own.

## Grok Build

Grok Build versions that write an atomic per-turn `usage.json` ledger store it
under `~/.grok/sessions/` by default (or an already-configured `GROK_HOME`).
The reader finds that ledger automatically and reads model IDs, end timestamps,
token buckets and session metadata for project/subagent attribution. Per-model
rows are used only when their counters and call counts reconcile with the turn
total; otherwise measured usage stays unknown and unpriced. Multiple-call rows
use aggregate pricing. Missing end times stay undated and unpriced; malformed
nonempty times are rejected. Incomplete rows retain measured counters with a
warning and no assigned cost. `grok usage <session-id>` diagnoses the same ledger.

An explicit fork link and an exactly matching inherited turn preserve the
original request identity. A recorded child completion followed by a complete,
matching parent turn establishes a folded aggregate and counts it once. Without
that evidence, exact child ledgers take precedence over overlapping parent and
ancestor aggregates, with a warning.

Legacy `updates.jsonl` completion counters are read only when `usage.json` is
absent. Repeated prompt IDs replace earlier snapshots. These records stay
undated and unpriced because the source lacks per-turn time and reliable model
attribution. A malformed current ledger never triggers a legacy fallback.
Prompt/response text and debug logs are not used to estimate usage.

The ledger has no endpoint or credential-mode field. Its subscription billing
label is the normal-route default, not proof that a historical turn used
signed-in plan access rather than an API key or custom endpoint.

## Antigravity

The Antigravity reader automatically scans recognized `.db` files below
`~/.gemini/antigravity`, `~/.gemini/antigravity-cli`,
`~/.gemini/antigravity-ide`, `~/.gemini/antigravity-backup`,
`~/.config/antigravity` and T3 Code's per-instance profiles at
`~/.t3/userdata/providers/antigravity/*/antigravity-acp` (or under
`T3CODE_HOME`), including nested conversation directories. It accepts
only the observed conversation database version, the required `gen_metadata`
table, and, when present, a recognized `steps` table. It opens candidate files
only to inspect their schema, then queries only those metadata tables. For each
metadata blob at most 64 MiB, it extracts direct generation counters and their
same-record response model/ID; `steps` is timestamp-only join data. It never
queries transcript, tool/event or `tokens_cache.json` data. Oversized blobs,
unsupported versions and recognized-but-invalid table layouts produce a scan
warning instead of an estimate; unrelated databases are ignored. Numeric-only
models remain unpriced `antigravity-model-N` values unless a pricing alias maps
them. Antigravity project attribution is not currently available. Its metadata
has no endpoint or credential-mode field, so the subscription billing label is
a normal-route default rather than invoice attribution.

Setting `DAGDA_ANTIGRAVITY_DIR` selects saved stream-json captures instead of the
native databases. Cumulative snapshots count once per conversation; malformed,
conflicting or unfinished captures produce warnings. The two sources are never
combined automatically.

## Hook availability

Cursor's documented [hooks](https://cursor.com/docs/hooks#afteragentresponse)
and [CLI output](https://cursor.com/docs/cli/reference/output-format) do not
provide per-call token counters. The Cursor reader instead discovers local
IDE databases and uses measured counters where available; missing history stays
explicitly unavailable. SDK stores and optional CSV exports cover separate
workflows. See [Cursor usage](#cursor-usage) for their limits.

[Antigravity hooks](https://antigravity.google/docs/hooks#postinvocation) provide
invocation identifiers without token counters; the local database reader is
the accounting source. Grok's native ledger already persists usage locally.
Its optional [external telemetry](https://github.com/xai-org/grok-build/blob/main/crates/codegen/xai-grok-pager/docs/user-guide/24-monitoring-usage.md)
targets a collector or console, so it does not need another local capture hook.

## Source accuracy and reconciliation

Codex `token_usage_record` entries carry response and originating thread IDs.
The reader uses them instead of overlapping `token_count` snapshots in the same
turn, keeping older turns when a session was upgraded mid-history. Copied parent
records are not charged to the child. Their original rollout supplies the original
timestamp. Legacy forks without structured records still use the timing fallback;
reports disclose retained records processed that way. Input counts exclude both
cache reads and cache writes after normalization.

Hermes database rows remain distinct across profile, session, model, billing route,
billing mode and task. Session aggregates are not subject to the per-call token cap.
The reader checks `logs/agent.log` and numeric rotations beside each profile's
`state.db`. It replaces a main-loop aggregate only when all four billable token
buckets and the recorded call count, when available, reconcile with the logs and
the billing route is unambiguous. Partial or conflicting logs never add extra
usage. Auxiliary task rows remain separate aggregates.

Reasoning tokens are already included in output. When logs lack their per-call
split, that metadata remains in a separate aggregate record without adding to the
billable token total. Aggregate records use the database's last-seen timestamp and
base context rates; they are explicitly approximate, not individual API calls.
Local log timestamps cannot recover a timezone that was changed or not recorded.

JSON totals and buckets expose `aggregate_records` and `heuristic_records` when
present; totals also expose `aggregate_tokens`. The terminal shows the same caveats.

The source contracts were checked against Codex `4110342321bb19b0053190750a0a8b76427b13ad`
and Hermes `869228cab4a8276d3b4c78da9d9939670c47bd0f`. Synthetic regression tests
cover response replay, upgrades, cache normalization, task/route separation,
rotated and incomplete logs, and independently calculated daily costs.

Models and prices update automatically when you run a report or `price`.
The CLI checks the published dataset at most every six hours, with a
three-second timeout and a cached or bundled fallback. No manual sync is needed.
Set `DAGDA_OFFLINE=1` to skip network checks. Your pricing overrides still take priority.
Updates preserve recorded rate history; newly observed changes take effect on
the sync date. Paid-to-zero changes are retained at their previous rates for review.
