# Additional provider evidence

## Amp

Amp keeps one JSON file per thread beneath `~/.local/share/amp/threads`
(`$XDG_DATA_HOME/amp` when set). `AMP_DATA_DIR` replaces that with one or more
comma-separated roots, matching [ccusage's Amp adapter](https://github.com/ryoppippi/ccusage/tree/main/rust/adapters/amp),
which is MIT licensed and was the reference for the file layout and field names.

Assistant messages carry Anthropic-shaped usage. `inputTokens` is net of cache:
the ccusage fixture records `totalInputTokens` 12,368 for input 10, cache
writes 986 and cache reads 11,372. Those messages are the measured per-call
source.

A thread can also hold `usageLedger.events`. An event whose `toMessageId`
matches an assistant message only adds its credits, because the message
already counts the tokens. ccusage instead prefers the ledger and copies cache
counts back from the message, which gives the same tokens for matched events.
An unmatched event is a separate call, often another model, and counts on its
own. The ledger records no cache split, so whether its `input` is gross could
not be confirmed from first-party sources. A message or event that records
only `totalTokens` stays unclassified and unpriced rather than being moved into
output. Credits stay in their own unit.

The message id within a thread forms the identity, so archive copies of a
thread across several roots are counted once. Whether Amp's thread forks copy
earlier messages was not verified.

## Kiro CLI

Kiro stores CLI sessions beneath `~/.kiro/sessions/cli`. A session's companion
JSON metadata contains `session_id`, `cwd`, routed model state, and
`conversation_metadata.user_turn_metadatas`. Each completed user-turn metadata
entry can carry `metering_usage` values whose unit is `credit`.

The reader imports only finite, positive values explicitly labelled `credit`.
It emits no token counts and performs no conversion to dollars because Kiro
does not persist a token breakdown or a stable per-credit dollar value there.
Empty arrays are in-progress/unmetered turns and are ignored. The session and
turn index form the stable identity, so rewritten cumulative metadata snapshots
replace the same turn instead of being added again.

Kiro IDE v1/v2 also has credit summaries, but those stores use different event
formats. They remain unsupported until each current schema can be verified
against primary evidence; the CLI reader does not guess across those formats.

## Readers checked against fixtures only

These fifteen readers follow the source of each project or another open reader.
`dagda agents` marks them as checked against fixtures only.

- Command Code writes `~/.commandcode/projects/<folder>/*.jsonl`. Input is a
  gross prompt total that includes cache activity. `/fork` copies entries with
  their id and timestamp unchanged, so the pair is the identity. A reply left
  behind by `/rewind` still counts.
- CodeBuddy and WorkBuddy log one reply once per part, and every part repeats
  the usage, so the message id is the identity. Usage is either the raw OpenAI
  block or the Anthropic one. Input includes cache when the recorded total
  equals input plus output.
- Reasonix keeps one statistics file per day, which its own usage page treats
  as authoritative. Rows it marks as estimated or as turn summaries are skipped.
- Junie writes usage in `LlmResponseMetadataEvent` lines, one row per model.
- MiMo Code is an OpenCode fork. Its `external_import` table lists the messages
  it copied from Claude Code, Codex or OpenCode. Those are linked to their source
  session and left out when that session is scanned too.
- Senpi and Gajae Code keep the Pi and Oh My Pi session formats. Zoo Code keeps
  Roo Code's.

### Muse Code

Dagda reads version 1 envelopes with payload version 1 or 3 in
`~/.local/share/muse/sessions/YYYY/MM/DD/<id>/session.jsonl`. An absolute
`XDG_DATA_HOME` replaces `~/.local/share`. It counts `model_completed` and
`automated_review_completed`. The [CodexBar fixtures](https://github.com/steipete/CodexBar/blob/4fe80b9/TestsLinux/MuseLocalUsageReaderTests.swift)
show the two model shapes. [AgentsView](https://github.com/kenn-io/agentsview/blob/8a5d1a8/internal/parser/muse.go)
also finds `subagent/<child-id>/session.jsonl` under a session. Dagda reads the
child logs at any depth and skips the parent's summary. Copied envelopes share a
`source_run_record_id`. Without it, an event ID or sequence identifies a call
within its stream.

[Tokscale](https://github.com/junhoyeo/tokscale/blob/7edbf6f/crates/tokscale-core/src/sessions/muse.rs)
and [CodexBar](https://github.com/steipete/CodexBar/blob/4fe80b9/Sources/CodexBarCore/Providers/Muse/MuseLocalUsageReader.swift)
agree that input includes cache reads and output includes reasoning. They
handle cache writes differently. The [T3 Code fixtures](https://github.com/pingdotgg/t3code/blob/c893353618/packages/provider-muse/src/server/usage.test.ts)
include writes in input without a recorded total. Dagda uses that convention
unless adding writes separately balances the recorded total. It skips
conflicting counts. This reader covers Muse Code only.

### Qoder and Qoder CN

Dagda checks `~/.qoder/projects` and `~/.qoder-cn/projects`, including each
session's `subagents/agent-*.jsonl` files. The [Tokscale reader](https://github.com/junhoyeo/tokscale/blob/7edbf6f/crates/tokscale-core/src/sessions/qoder.rs)
also documents `QODER_CONFIG_DIR` and `QODERCN_CONFIG_DIR`. Each variable
selects the directory above `projects` for its edition.

The [AgentsView fixture](https://github.com/kenn-io/agentsview/blob/8a5d1a8/internal/parser/qoder_test.go)
has 100 fresh input tokens, 50 cache reads, 7 writes and 30 output tokens.
That makes a prompt of 157 and a total of 187. Dagda keeps the fuller
snapshot when fragments repeat a message ID. One-hour writes are part of
the writes already counted. It uses the recorded output without adding
a separate thinking count. The fixtures do not settle whether thinking is
already included.

The [Tokscale examples](https://github.com/junhoyeo/tokscale/blob/7edbf6f/crates/tokscale-core/tests/qoder.rs)
include sessions with no token counts or only zeroes and credits. Dagda
requires an assistant message with a message ID, session ID, timestamp and
measured input and output fields. It skips empty counters and never estimates
tokens from credits or text. Automatic model slots stay unpriced. This
reader excludes Desktop stores and separate model completion logs.

### free-pi and Kimchi

[free-pi](https://github.com/dennisonbertram/free-pi-cli/blob/6ffc77d1ad46fdc0852713022fee581333ad3eeb/src/paths.ts) stores its sessions in
`~/.free-pi/agent/sessions`. Its [launcher](https://github.com/dennisonbertram/free-pi-cli/blob/6ffc77d1ad46fdc0852713022fee581333ad3eeb/src/pi-launch.ts)
uses Pi's session manager. [Kimchi](https://github.com/getkimchi/kimchi/blob/6d927e96fa11229835cc4516e70b774867227577/benchmark/manual/session-summary.py)
uses `~/.config/kimchi/harness/sessions`. Its
[side chats](https://github.com/getkimchi/kimchi/blob/6d927e96fa11229835cc4516e70b774867227577/src/extensions/side-chat/store.ts)
write a second transcript under `side-chats/<main session>/<side session>.jsonl`
inside the project folder. They only log the new conversation.

Dagda reads assistant messages with recorded usage. A fork that copies a
message ID and timestamp counts once in that installation. Separate
installations can reuse both. If a directory override or symlink points
several readers at one ledger, Dagda warns and reads it once. Oh My Pi
takes precedence because it can also read `model_usage` entries. OmO
uses the Senpi reader.

In the [Pi usage type](https://github.com/earendil-works/pi/blob/v1.6.0/packages/ai/src/types.ts),
`reasoning` is part of output and `cacheWrite1h` is part of `cacheWrite`.
[OpenClaw](https://github.com/openclaw/openclaw/blob/931140c1bd27197df3ad94c594370afd4c7cdbdc/packages/llm-core/src/usage-cost.ts)
uses the same cache split. For 50,000 writes including 20,000 at one hour,
Dagda prices 30,000 short writes and 20,000 long ones. The total stays at
50,000.

### Sable

Sable appends one row per model response to
[`~/.sable/usage.jsonl`](https://github.com/atrx07/Sable-AI/blob/739d0b8ce4c61c2c99797d6f5c93de0b251e2891/docs/sessions.md#usage-log-usagejsonl).
An [absolute `SABLE_HOME`](https://github.com/atrx07/Sable-AI/blob/739d0b8ce4c61c2c99797d6f5c93de0b251e2891/sable/config.py) replaces `~/.sable`.
Dagda reads only version 1 rows with a timestamp, event and session ID
and counts each event once, including responses in plan mode.
It ignores zero usage and inconsistent totals. The workspace hash in this
file cannot recover a project path.

The [normalised counts](https://github.com/atrx07/Sable-AI/blob/739d0b8ce4c61c2c99797d6f5c93de0b251e2891/sable/providers/base.py#L104) keep the provider's
definition of input. With 100 input, 40 output, 60 reads and 25 writes,
Anthropic reports 225 tokens. The log does not split cache writes by
lifetime, so list value assumes short writes. OpenAI's input includes
reads and its output includes reasoning. With 100 input including
60 reads and 40 output including 10 reasoning, the total is 140.
Dagda adds [Vertex thoughts](https://github.com/atrx07/Sable-AI/blob/739d0b8ce4c61c2c99797d6f5c93de0b251e2891/sable/providers/google_vertex.py#L518) to output
only when the recorded total includes them separately.

### Raven

Raven [appends each provider call](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/token_wise/usage_tracker.py#L232-L259) to
[`~/.raven/telemetry/usage-YYYY-MM-DD.jsonl`](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/token_wise/usage_tracker.py#L347-L362).
[`RAVEN_HOME`](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/home.py#L49-L57) can replace the default root.
Dagda reads version 2 rows with a timestamp and both token counts. It skips
tool events, cost-only entries and backup files. The [usage contract](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/contracts/token_strategy.py#L15-L35)
reports fresh input separately from both cache buckets.
[Reasoning is part of output](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/providers/usage.py#L32-L45). The recorded
dollar amount is separate from the list value Dagda calculates.

Like [Raven's own report](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/rpc/methods/console.py#L1422-L1439), Dagda groups
calls under the root session where present. [Native child calls](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/agent/subagent/backends/raven_loop.py#L704-L718)
carry a finish reason. An [ACP handoff](https://github.com/EverMind-AI/Raven/blob/fd852bc8e4d85d4790b8f84d1fdde3f86adfa6b3/raven/acp_client/acp_agent.py#L3478-L3500)
can repeat another agent's native usage, so Dagda skips
`root:subagent:…` rows without that reason. Where the other agent has no log,
its usage will be missing. There is no response ID. Day file, session,
timestamp and line number distinguish calls, including two at the same time.
Rewriting a file can change those identities.
