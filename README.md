# Dagda

See what your AI coding agents use and what it would cost at API list prices,
across 56 sources, from the logs already on your machine.

![dagda running the summary, daily and agents reports](docs/media/demo.gif)

<sub>Dagda 0.8.0 running on made-up logs, with home paths shortened. The dollar
figures are API list value, not a bill.</sub>

## Why Dagda

In Irish mythology the Dagda is a chief figure among the Tuatha Dé Danann. One
of his treasures was a cauldron, the coire ansic or "undry" cauldron, said
never to run empty and to leave no company unsatisfied.

Token budgets on a subscription can feel the same way, until you add up real
usage and price it at list rates. Dagda does that adding up.

## Command name

The command is `dagda`. Shorter names were taken: `dd` is the Unix disk
utility, `dg` belongs to Dagster, DeployGate and others, `tt` to Tarantool and
`dgd` to the DGD MUD server. If you want something shorter, add a shell alias.

## Install

Linux, or macOS 13 or newer:

```sh
os=$(uname -s | tr A-Z a-z)
arch=$(uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
curl -fsSL "https://github.com/semyonfox/dagda/releases/latest/download/dagda_${os}_${arch}.tar.gz" | tar -xz
mkdir -p ~/.local/bin
mv "dagda_${os}_${arch}/dagda" "dagda_${os}_${arch}/dagda-statusline" ~/.local/bin/
```

If `dagda` isn't found afterwards, `~/.local/bin` isn't on your `PATH`. Add
this line to `~/.bashrc` or `~/.zshrc` and open a new terminal:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

With Go 1.27.5 or newer:

```sh
go install github.com/semyonfox/dagda/engine/cmd/dagda@latest
go install github.com/semyonfox/dagda/engine/cmd/dagda-statusline@latest
```

Go puts both in `$(go env GOPATH)/bin`, which also has to be on your `PATH`.

Windows zips, the other platforms and `checksums.txt` are on the
[releases page](https://github.com/semyonfox/dagda/releases). There is no
Homebrew or npm package yet.

If an install fails, an agent is missing or a number looks wrong, open an
[issue](https://github.com/semyonfox/dagda/issues).

## First commands

```sh
dagda                               # last 30 days: totals, daily cost, top models and agents
dagda daily --group-by agent,model  # every day, split by agent and model
dagda project dagda                 # one project, cost per model
dagda agents --installed            # which agents were found, and where
dagda turns --last 7                # priciest calls and cache misses this week
dagda card                          # a PNG of the last 30 days to post
dagda -a --json                     # all history as JSON for your own scripts
```

## Dagda or ccusage?

[ccusage](https://github.com/ccusage/ccusage) runs from `npx` and has a
five-hour blocks report. Dagda reads all 20 sources in the ccusage registry
and 36 more, including Cursor, Roo Code, Zed, Kiro, Warp and Devin. It can
match a wrapper's record to the original call when both are on disk, and
keeps subscriptions separate from API list value.

We ran `dagda daily --json` and the native ccusage 20.1.4 binary with
`daily --json --offline` on the same synthetic Claude Code and Codex logs.
These are median elapsed times on two cores of a Core i5-7440HQ on Linux.
Each command starts a new process. The first run uses an empty application
cache and the repeat keeps it. Linux already had the logs in memory.

| Logs | Calls | Pairs | Dagda first | ccusage first | Dagda repeat | ccusage repeat |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 1.9 MB | 369 | 151 | 6.56 ms | 5.86 ms | 5.73 ms | 6.01 ms |
| 50 MB | 9,536 | 67 | 24.46 ms | 30.59 ms | 10.85 ms | 30.31 ms |
| 500 MB | 94,119 | 31 | 172.52 ms | 230.73 ms | 44.83 ms | 230.57 ms |
| 1.9 GB | 103,082 | 17 | 287.25 ms | 388.26 ms | 48.16 ms | 389.46 ms |
| 2.07 GB | 1,040,000 | 9 | 1,593 ms | 2,228 ms | 500 ms | 2,214 ms |

ccusage started faster on the smallest input and used less memory on
the first two. On 500 MB, median peak resident memory was 47 MiB for
Dagda and 56 MiB for ccusage, then 44 MiB and 56 MiB on repeat. On the
million-call input it was 318 MiB and 539 MiB, then 310 MiB and 490 MiB.

Both tools returned the same daily token counts and API list value on all
five inputs. The 500 MB set came to 10,779,055,161 tokens and $4,305.13.
The 1.9 GB logs have much longer tool outputs. The two largest sets are
similar in bytes but differ tenfold in the number of calls.

## How it works

```
 agent logs and SQLite       adapters           Go engine              output
 ~/.claude, ~/.codex,   ->  one reader   ->  normalise tokens,   ->  terminal charts
 Cursor, Copilot, Zed...    per agent        dedupe, price,          and tables, or
                                             aggregate by day        --json
```

Each adapter reads the files an agent already writes and turns them into the
same four token buckets: fresh input, output, cache reads and cache writes. The
engine removes duplicates, applies effective-dated list prices and builds the
report.

Your usage never leaves the machine unless you send it: `dagda turns --otlp
URL` pushes calls to the collector you name. Otherwise the only network
request is a check for updated model prices at most every six hours, which
`DAGDA_OFFLINE=1` turns off.

## Screens

`dagda`, the 30-day summary:

![summary report](docs/media/summary.png)

`dagda daily --group-by agent,model --last 4`:

![daily report grouped by agent and model](docs/media/daily.png)

`dagda agents --installed`:

![agents found by reading their log folders](docs/media/agents.png)

## Supported agents

Dagda reads 56 sources. Crush and Grokbot are listed too, but their local files
don't hold usable token history, so nothing is read from them. The
[provider inventory](docs/provider-inventory.md) covers all 58 and their limits.

We've checked fifteen readers on fixtures only. They cover Command Code,
CodeBuddy, WorkBuddy, Reasonix, Junie, MiMo Code, Senpi, Gajae Code, Zoo Code,
Muse Code, Qoder, free-pi, Kimchi, Sable and Raven. If you use one, please report
whether its numbers look right.

Coverage includes Copilot CLI and supported VS Code stores, Cursor local
counters, SDK runs and CSV exports, Cline, Roo, Kilo, Qwen, Goose and Zed.
Some sources provide only session totals or credits. Qoder needs exposed
request counters. Dagda skips responses that record only credits.

Run `dagda agents` to see coverage and detected source paths.

## Using the reports

`dagda help` gives the command overview. `dagda help summary` or `dagda daily --help`
show the flags for one command. `dagda agents --installed` lists detected
sources, and `dagda agents cursor copilot` narrows the catalogue to named agents.
`sessions`, `models`, `projects` and `providers` are aliases for the singular
report commands and `agents`.

The default command is `summary`, covering the last 30 local calendar days. It
shows accounting totals, daily list-cost bars stacked by agent, and models and
agents ranked by API list cost. Each chart shows up to seven rows. `--limit N`
changes that number and `--limit 0` shows every row, without changing the
headline totals. Daily bars show the latest recorded days, and missing days are
not presented as verified zero usage. Each chart scales its bars independently.

Interactive reports show a startup spinner while checking prices, scanning logs
and calculating totals. It clears before the report appears and stays off for
redirected output.

`--plain` omits bars and the spinner. `--json` prints the complete report
without display limits. Bars also disappear when `COLUMNS` is set below 72.
`--no-color` and `NO_COLOR` disable colours. Reports print once and exit, with
no interactive terminal UI to manage.

`--all-time` or `-a` covers all available history, including undated records,
so `dagda -a` runs an all-time summary without naming the command. Explicit date
filters replace the summary's default window and cannot be combined with
`--all-time`. Detailed commands such as `daily` and `model` already include all
history unless filtered.

Repeated reports reuse a local cache of parsed usage for supported readers.
`--no-cache` forces a fresh scan and `--verbose` shows cache hits and misses.
See [cache coverage and invalidation](engine/README.md#scan-cache).

Dagda also keeps the token counts it has read, so usage survives when an agent
deletes its old logs. No prompts or answers are saved. `--no-history` skips it
for one run and `DAGDA_HISTORY=off` turns it off. See
[saved usage](engine/README.md#saved-usage).

## Accounting

Each reader normalises usage into fresh input, output, cache reads and cache
writes. Every command uses the same pricing and aggregation code. Rates are
embedded, effective-dated and include supported context tiers and cache rates.
Unknown models and ambiguous session attribution keep their token counts but
contribute no invented cost. Measured tokens without a reliable split remain
unclassified. Kiro and Codebuff credits are reported separately from tokens and
dollars. See the inventory for import configuration and source-specific limits.

The dollar total is API list value, not a provider invoice. Subscription and
local usage are classified separately. Optional plan costs in
`~/.dagda/plans.json` are prorated over the matched activity window.
They do not establish actual invoiced spend or allocate a plan's cost to a
particular model or project. The summary also shows the five-hour and weekly
subscription windows an agent reports about itself: Codex from its session
logs, Claude Code through the `dagda-statusline` hook described in the
[engine README](engine/README.md#plan-windows).

Accuracy has limits:

- Codex JSONL readers prefer structured per-response usage identities. A fork
  without those records is compared with its parent's rollout to tell copied
  history from its own calls. When the parent is not on the machine, replay
  detection falls back to timing, disclosed in the report.
- Hermes uses per-call log timestamps only when usage fully reconciles with an
  unambiguous database row. Otherwise it preserves the aggregate, labels its
  dates and cost as approximate, and uses base context rates. Auxiliary tasks,
  ambiguous routes and incomplete logs remain aggregates. Log timestamps use
  the local timezone.
- Usage older than available price history uses the earliest known rate, with
  the affected cost disclosed.
- Hermes aggregates explicitly linked to a scanned Codex runtime thread are
  excluded from combined totals and retained in JSON `excluded_overlaps`. Mixed
  sessions and older histories without shared identities cannot be fully
  reconciled. See [runtime overlap rules](docs/provider-evidence-overlap.md).
- Missing, unreadable or changed source logs can make reports incomplete.
- Cursor's local counters are best-effort and often empty. Automatic discovery
  reads measured counters and reports gaps, and missing cache details stay
  unpriced. An optional CSV replaces local history. See
  [Cursor setup](engine/README.md#cursor-usage).
- GitHub Copilot scans its already-written CLI session store and shutdown
  journal, plus VS Code's persisted chat-session records when they include
  complete per-model totals for a recognised GitHub Copilot participant. It
  never enables telemetry, and it does not retain or report prompt and response
  text. Valid request rows remain authoritative. Shutdown snapshots add only
  usage that reconciles against those rows in every token bucket, and ambiguous
  differences produce warnings. Older stores without measured counters remain
  unavailable. The Copilot CLI Agent Host's duplicate VS Code copy is excluded.
  An optional Copilot CLI OpenTelemetry file export fills conversations without
  native usage, and native records take precedence for overlapping
  conversations. See
  [export setup and limits](engine/README.md#optional-copilot-file-exports).
- Grok Build prefers its native `usage.json` ledger and uses legacy completion
  counters only when that ledger is absent. Missing timestamps and uncertain
  model attribution remain explicit and unpriced. Proven parent and child folds
  count once. Otherwise exact child history takes precedence over ambiguous
  parent aggregates, with a warning. Its subscription billing label is a
  normal-route default, not invoice attribution.
- Cursor SDK runs, including headless runs driven by T3 Code, come from the
  SDK's local stores under `~/.cursor/projects`. Each run is priced at its
  selected model as an aggregate. Cursor CLI and ACP transcripts record no
  token counts, so they are not read.
- Antigravity reads recognised invocation metadata from schema-gated local
  conversation databases, including T3 Code's per-instance profiles. Unsupported database versions or layouts, malformed
  records and oversized metadata blobs are skipped, with no transcript-based
  token estimates. Numeric-only models remain visible but unpriced unless a
  pricing alias maps them. Its metadata has no endpoint or credential-mode
  field, so its subscription billing label is likewise a normal-route default,
  not invoice attribution.
- Tests cover specific storage formats and accounting cases, not every provider
  version or billing arrangement.

See [the command reference](engine/README.md) for filters, plans and pricing.
The [documentation index](docs/README.md) links provider setup, accounting
evidence and contributor guidance.

## Price updates

Models and prices update automatically when you run a report or `price`. The
CLI checks the published dataset at most every six hours, with a
three-second timeout and a cached or bundled fallback. No manual sync is
needed. Set `DAGDA_OFFLINE=1` to skip network checks. Your pricing overrides still
take priority. Updates preserve recorded rate history, and newly observed
changes take effect on the sync date. Paid-to-zero changes are retained at
their previous rates for review.

Codex calls run at the priority ("fast") or ultrafast tier are priced from
OpenAI's own cards for those tiers. models.dev doesn't publish them, so the
sync takes them from LiteLLM's list. Anthropic's priority tier is negotiated
per account, so those calls stay at standard rates.

## Build from source

Requires Go 1.27.5 or newer.

```sh
make build
./dist/dagda --help
```

To report on all your local history, run `./dist/dagda -a`.

## Development

```sh
make test
make check
make build
make release TAG=v0.1.0  # archives and checksums for every platform in dist/release
make packages  # optional: needs Node.js, builds six native npm packages and a launcher
```

The Go module lives under `engine/`. The [code map](docs/development.md#code-map)
traces a report from the CLI through the scan cache. Generated npm packages land in
`engine/dist/npm`, and this checkout does not establish that they have been
published. Releases are built and published locally, see
[development notes](docs/development.md#releases).

