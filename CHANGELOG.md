# Changelog

## Unreleased

- Usage survives when an agent deletes its logs. Dagda saves token counts, never
  prompts or answers. `--no-history` or `DAGDA_HISTORY=off` turns it off.
- OpenCode compaction counts, and a forked OpenCode, Kilo or MiMo Code session
  counts its parent's calls once. OpenCode's older JSON store is read when no
  database holds the reply.
- Pi counts tool results, compaction and branch summaries, and sessions in
  folders set by its settings or T3 Code.
- Linked logs are read once, loops and pipes are skipped, and a very long line no
  longer hides later calls.
- Codex counts a repeated snapshot once and handles forks, reverts and damaged
  archives better.
- Copilot, Grok, Muse Code and Antigravity count retries and copied sessions
  once. Forking an old Claude Code session no longer counts a reply today.
- `dagda card` draws a till receipt with your top models, tokens, cache reads,
  sessions and list price total. Beside it are your total tokens, a square for
  each day and your top agents.
- `dagda card` leaves out paths, project names and log errors, and counts agents
  and models Dagda doesn't list as "everything else".
- Price changes apply from the day, or hour, the vendor gives. This corrects
  Gemini Flash, GPT-5.6, DeepSeek, Grok and MAI-Code-2, among others. v0.8.0 can
  misprice an undated call.
- Names with a date or `[1m]` ending are priced, and every long-context threshold
  is used. Cached input with no listed price costs the input rate.

## 0.8.0 (2026-12-29)

- Dagda reads 15 more sources, bringing the total to 56. The additions are
  Command Code, CodeBuddy, WorkBuddy, Reasonix, Junie, MiMo Code, Senpi,
  Gajae Code, Zoo Code, Muse Code, Qoder, free-pi, Kimchi, Sable and Raven.
  `dagda agents` marks all 15 as checked against fixtures only.
- Gemini CLI's `.jsonl` sessions, subagent chats and folders named by project
  hash are read. Newer Gemini versions used to show no usage at all.
- Compressed Codex rollouts (`.jsonl.zst`) are read, and a rollout that names
  its model only in its world state is priced.
- Claude Code calls pinned to US inference cost 1.1 times the list rate. An
  attempt a model declined partway is billed at that model's rate, and history
  copied into a `/btw` side question is no longer counted twice. Dagda also
  skips replies an Agent SDK fork marks as inherited, even when the copy
  has a new message ID or no request ID.
- Replies OpenClaw, OpenCode or Kilo got by running Claude Code or Codex, and
  sessions imported into Oh My Pi, Cline or MiMo Code, count once when the
  original history is on the machine.
- A forked Pi session no longer counts its parent's replies again.
- Two Pi installations pointing at the same store count its calls once.
  Pi and OpenClaw use the one-hour cache write rate when the log records it.
- Gemini CLI counts tool prompts when the recorded total includes them.
  Qwen uses the recorded total and provider to avoid adding reasoning twice.
- Claude Code and Codex recognise escaped JSON field names. Repeated Claude
  usage fields can no longer carry counts into the next reply. Codex also
  follows a linked sessions or archive directory.
- A live SQLite write invalidates the scan cache even if a custom database
  path has no extension or points through a symlink.
- Coding-plan rows listed at $0 are no longer used as API prices, a reseller
  can't replace a price the vendor published, and GLM models use Z.ai's
  international card.
- Daily reports skip unrelated Claude Code and Codex text, add up calls in
  parallel and decode rates on demand. Calls now share session details in
  memory. The first scan writes the cache as it goes. See the
  [timings](README.md#dagda-or-ccusage) for first runs, repeats and peak memory.
- OpenCode and Kilo Code read database messages in batches. Hermes reuses
  the log path across calls. `turns --jsonl` writes calls in order without
  holding the entire output in memory.
- A report with a start date, including the default 30-day summary, skips Claude
  Code and Codex logs last written before it needs them. Scanned and duplicate
  counts in `--verbose` and `--json` cover the logs that were read, and a project
  name is only lengthened to tell it from others in those logs.
- The usage cache for Claude Code and Codex is one small file per agent. It
  used to be a file per log plus a second copy of everything. The old files are
  removed on the first run.
- When a large Claude Code or Codex log grows, Dagda can check the previous
  contents and parse only the added lines. A full scan is still available
  with `--no-cache`.
- Summaries remember where Codex last recorded its plan limits, so they
  can read the current figures without scanning long transcripts twice.
- On Linux and macOS, replacing a log with one of the same size and
  modification date invalidates its cached calls.
- Logs that are links to a missing file, such as an unmounted drive, get a
  warning. Their usage used to disappear without one.
- An empty machine gets a list of the usual log folders instead of a bare
  error.
- A forked Codex session without per-response records is compared with its
  parent's rollout. A single copied call is no longer billed twice, and quick
  calls the fork made itself are no longer dropped as copies. Timing is only
  used when the parent is not on the machine.
- Two stores on macOS or Windows whose paths differ only by case are counted
  separately. They used to share an identity, so matching sessions were
  dropped as duplicates.
- Codex forks, and macOS or Windows stores with capitals in their path, get
  new identities. Export again from every machine before using `--import`, or
  those calls count twice.
- Tables stay aligned around combining accents, flags and joined emoji, and
  shortening a name no longer cuts an emoji apart.
- Pi usage in a directory with a hyphen in its path is reported under that
  directory. It used to show as a separate project at a path that does not
  exist.
- `--import` joins clones of one repository when either tracks many branches.
  A git config over 4 KB used to hide the origin URL.
- The MCP `model_price` tool returns the prices it has and says which models
  have none. One unknown model used to fail the whole call.
- A `~/.dagda/pricing.json` that cannot be read or parsed stops the report
  with an error. It used to be ignored, so reports silently went back to the
  bundled prices.
- A price override for an id that is also a bundled alias, such as
  `gpt-6-1-sol`, takes effect.
- Codex plan windows come from the newest reading in any Codex home, not only
  `~/.codex`.
- `dagda turns --otlp` says how many calls the collector rejected and exits 1.
  They used to count as sent.

## 0.7.1 (2026-12-14)

- Warm reports and `dagda price` run roughly 4-9x faster by caching the
  decoded pricing table in a compact binary format and cutting per-turn
  allocations across pricing lookup, report aggregation, and Claude/Codex
  log scanning.
- `dagda hourly` and `--group-by hour` split usage by local hour.
- `--last N` covers the current period and the N-1 before it, so
  `dagda weekly --last 1` is this week and `dagda --last 7` the last seven
  days.
- `--timezone Europe/Dublin` sets the zone days and hours are keyed in.
- `--no-cost` drops dollar figures from a table report, for screenshots.
- The summary compares its list value with the window of the same length just
  before it.
- The unpriced-model warning says where to alias or price the model.
- `dagda turns` lists the most expensive calls and the cache misses that
  re-sent a long prompt at full price, with the extra cost and the idle gap
  before each one.
- `dagda turns --jsonl` writes every call as a JSON line.
- `dagda mcp` lets a coding agent query usage through read-only MCP tools.
- `--group-by branch` splits usage by the git branch Claude Code and Codex
  record.
- `dagda turns --otlp URL` sends every call to an OpenTelemetry collector as
  a log record.
- Session reports show the T3 Code thread title of Claude and Codex
  sessions, as `title` in JSON.
- `dagda export` records each project's origin URL, without credentials, so
  an import joins usage from a clone at a different path on the other machine.
  The scan cache format changed, so the first report after updating rebuilds it.
- `dagda card` draws a PNG of your usage to share, in dark or `--light`, with
  `--no-cost` to leave dollars off.

## 0.7.0 (2026-12-06)

- A forked Codex session no longer bills its parent's history when one
  replayed event has no timestamp. The missing time used to end the replay
  early, so the rest of the parent's turns were counted again.
- Antigravity token counts are read with protowire instead of a hand-written
  varint decoder that could count some tokens twice.
- A negative rate in `~/.dagda/pricing.json` is ignored, like the downloaded
  price data already ignores one, so a typo can't pull a total below zero.
- Vercel AI Gateway rows grouped by day stay on their labelled day. West of
  UTC they used to land on the day before.
- Add dated receipts and refunds to `~/.dagda/plans.json`. Reports show
  recorded payments by currency and provider alongside plan estimates and API
  list value.
- A malformed `~/.dagda/plans.json` now stops reports with an error instead
  of being ignored, since it can hold receipts. Before, a typo silently
  dropped the plan costs too.

## 0.6.0 (2026-12-03)

- The Claude Code status line hook runs in about half the time as
  `dagda-statusline`, a small binary that ships next to `dagda` in the
  release archives and the npm package. Set `"command": "dagda-statusline"`
  in `~/.claude/settings.json`. `dagda statusline` still works. Through npm
  the Node launcher costs about 17 ms a render, so a release binary on `PATH`
  is the fast route.
- Count Claude Code and Codex usage that Orca and Paradev keep under
  per-account config dirs. Worktree records from Paradev, Emdash, Vibe Kanban
  and Claude Squad now group usage under its repo after the worktree is gone,
  as T3 Code's already did.
- A reader that crashes on one log file now prints a warning naming the file
  instead of quietly dropping its usage, and that scan is not cached.
- Reading Claude Code transcripts takes about a fifth less time and memory,
  and every command starts a little faster.
- Model pricing refreshed.

## 0.5.0 (2026-11-28)

- Combine machines without counting copied sessions twice. `dagda export`
  writes a machine's call records and `--import FILE`, or `--import -` from a
  pipe, merges them into a report through the same dedupe as local logs, so
  `ssh laptop dagda export | dagda -a --import -` gives one lifetime total.
  JSON reports `imported_duplicates_dropped`. On Windows PowerShell use
  `export --output FILE`, because its pipes corrupt binary output. Use the
  same dagda version on every machine.
- Find Cline, Roo and Copilot Chat over Remote SSH, WSL, Codespaces and dev
  containers, where their data sits under `~/.vscode-server` and similar on
  the remote machine. Cline and Roo are also read from Cursor, Windsurf and
  Trae, and all three from Flatpak VS Code.
- A warm report uses about a quarter less CPU and memory, and the scan cache
  takes about 40% less disk. The cache format changed, so the first report
  after updating rebuilds it.
- Copilot, Hermes and Codebuff sessions keep their identity when the store
  moves to another home dir, and Windows and macOS paths compare without
  case. Their cached records are read again once.

## 0.4.0 (2026-11-28)

- Count Cursor Agent SDK runs, such as those T3 Code starts for Grok.
  `@cursor/sdk` 1.4 and later count cached input inside input, and 1.5 names
  its store folders with a sha256 hash. Both were rejected before. Each run is priced at its selected model, and `cursor-agent` now
  appears in default reports. Runs routed through `auto` stay unpriced
  because the routed model isn't recorded. While `DAGDA_CURSOR_CSV` points
  at a dashboard export, which bills the same runs, it still needs
  `--agent cursor-agent`.
- Read the Antigravity conversations of T3 Code's per-instance profiles.
- Follow the Claude and Codex homes T3 Code instances run under, from their
  `homePath` setting or their own `CLAUDE_CONFIG_DIR` or `CODEX_HOME`. An
  override in your own environment still means exactly that directory.
- Count Claude advisor steps as their own calls at the advisor's model, as
  compaction steps already were.
- Price Codex calls run at the priority ("fast") or ultrafast tier from
  OpenAI's own cards for those tiers, taken from LiteLLM's list because
  models.dev doesn't publish them. Anthropic's priority tier is negotiated
  per account, so those calls stay at standard rates.
- Keep the batch tier when a later Claude snapshot of the same call leaves it
  out, scale long-context 1-hour cache writes with the long-context input
  rate, and bill a blank long-context cache-read price at the base rate
  instead of as free.
- Scan about 64% less CPU on a cold run. Codex rollouts are filtered by each
  line's record type instead of searching whole lines, which skips
  multi-megabyte tool output, and the command-location patterns only run on
  input that contains their literal text.

## 0.3.0 (2026-11-14)

- Read Codex rollouts in `~/.codex/archived_sessions` as well as
  `~/.codex/sessions`. T3 Code and the Codex app move a rollout there when its
  thread finishes, so its usage used to drop out of every report.
- `--project` accepts the label the project table prints, and `--project` and
  `--model` fall back to a substring, then a near spelling. Loose matches say
  what they picked and appear in JSON as `filter_matches`.
- `project`, `model` and `session` take a name directly, as in
  `dagda project dagda`, and `--session` matches an id prefix. A named project
  report shows its models by default.
- The model report shows when each model was first and last used.
- Narrow model columns drop the route prefix and `claude-` before truncating,
  so the version stays visible.
- Price Claude Mythos 5.1 and 5.2 and Mythos 5.2 fast mode, which models.dev
  does not list, from a small hand-checked file of vendor list rates. An
  upstream first-party rate replaces a hand-checked one, scheduled rates
  included, when it appears.
- Stop billing cached tokens as free when the chosen reseller leaves out its
  cache-read price but another reseller quoting the same list price publishes
  one. A newly published cache-read price corrects the existing rate instead
  of starting a new dated one, so earlier usage is repriced too.
- Price dated Claude snapshot ids such as `claude-sonnet-4-20250514` at their
  undated model's rate when only resellers list the snapshot.
- Show `unpriced` instead of `$0.00` for a row with no rate at all.
  `dagda price` marks an announced future rate as `scheduled`, not `current`.
- Date rate changes when the vendor made them. Anthropic's launches and the
  Claude Sonnet 5.5 cache-read cut on 7 October 2026 now carry the dates in
  Anthropic's release notes instead of the day the sync first saw them.
- Drop a price that changes and changes back within three days as reseller
  noise, and keep one rate per day when a model is re-quoted the same day.
- Check for new prices every six hours instead of daily, with a conditional
  request so an unchanged price file is not downloaded again. The published
  prices refresh every six hours too.

## 0.2.0 (2026-11-09)

First Dagda release. Prebuilt `dagda` binaries for Linux, macOS and Windows
on amd64 and arm64, checked against `checksums.txt`. Go users can run
`go install github.com/semyonfox/dagda/engine/cmd/dagda@latest`.

- Publish releases from a local `make publish`, with a tag-triggered workflow
  running the same script. `dagda version` reports the module version for
  `go install` builds.
- Colour the summary charts by agent: daily bars show list cost stacked per
  agent with a legend, and model and agent bars take their agent's colour.
  Agents use the nearest terminal colour to their own branding where it is
  recognisable, grey for Codex and orange for Claude among them, as distinct
  shades on a 256-colour terminal and the nearest basic colours otherwise,
  and free colours for the rest, never sharing one within a report. Without colour the
  bars stay plain. The daily chart reads cost with tokens
  alongside instead of tokens alone. JSON buckets gain `cost_by_agent`.
- Show each agent's own subscription windows in the summary: the five-hour and
  weekly percentages with reset times, Codex from its session logs and Claude
  Code through the new `dagda statusline` hook. `--json` carries them as
  `plan_windows`.
- Fit detailed tables to the terminal: text columns narrow, widest first, until
  the rows fit, and figures are never shortened. Output to a pipe or file is
  left whole; `COLUMNS` overrides the detected width. Summary charts now drop
  their bars from the detected width too, not only from `COLUMNS`.
- Give `--limit` one meaning: a cap on displayed rows, where 0 lifts the cap.
  Summary charts still default to seven rows when `--limit` is omitted.
- Remove the `--from`, `--to` and `--by` spellings in favour of `--since`,
  `--until` and `--group-by`. `--breakdown` combined with `--group-by` is now
  an error instead of silently winning. Help text columns line up.
- Group CLI help by task and add focused `dagda help COMMAND` / `COMMAND --help`.
  Add `agents --installed` and named catalog filters, plus compatible
  `sessions`, `models`, `projects` and `providers` aliases. Reject invalid
  flags and unknown agent identifiers before looking up prices or usage.
- Separate command routing, option parsing and report execution; consolidate
  provider registration and coverage in one registry. Add a documentation index
  and contributor guide while preserving report JSON and accounting behavior.

- Cache parsed usage locally to avoid repeatedly decoding unchanged histories;
  add `--no-cache` and cache diagnostics in `--verbose` reports.

- Add `--all-time` and `-a` to report commands, including `dagda -a`
  for an all-time summary. Reject combinations with explicit date bounds.

- Expand the provider catalog to 42 entries with 40 readers/importers. Mark
  Crush and Grokbot as source-limited instead of estimating their usage.
- Discover Cursor IDE and SDK SQLite stores locally, disclose missing counters,
  and keep optional exports separate from native history.
- Exclude explicitly linked Hermes/OpenClaw runtime mirrors from combined
  totals while retaining their records and respecting report filters.
- Preserve measured unclassified tokens and provider credits without inventing
  dollar values or historical model attribution.
- Read Antigravity metadata up to 64 MiB while extracting only accounting fields,
  and support optional stream-json captures as a replacement source.

- Add native local readers for GitHub Copilot's session store and session
  journals and VS Code storage, Grok Build's persisted usage ledger, and
  recognized Antigravity conversation metadata.
- Read optional Copilot CLI OpenTelemetry file exports for conversations
  without native usage, excluding overlapping records and metric rollups.
- Prefer Codex per-response usage records and preserve legacy turns in upgraded sessions.
- Reconcile complete Hermes call logs against database rows for daily attribution.
- Preserve distinct Hermes task/route rows and large session aggregates; disclose
  aggregate pricing and legacy replay assumptions in terminal and JSON reports.
- Add the default `summary` command with terminal charts and complete JSON output.
- Count sessions separately across agents when their session IDs coincide.
- Reject reversed date ranges, negative limits and unexpected report arguments.
- Fit long overview chart labels to the label column by terminal width and
  share one empty-result message across reports.
