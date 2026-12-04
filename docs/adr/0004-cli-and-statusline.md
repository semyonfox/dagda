# ADR-0004. CLI presentation and status line

## Reports

Keep aggregate figures the same across terminal and JSON output. Commands decide which rows to show and retain per-dimension aggregates for JSON clients. The summary shows a short overview by default, while detailed commands show all rows unless capped. Support flags on either side of positional lookups. A flat project table stays ranked when model details would make it hard to scan. Use nested dimensions or breakdowns to reveal that attribution. When a filter widens a query, explain the match.

Render short project labels only after determining which path suffix is unique. Do not truncate away the part that makes such labels distinct. Derive widths from terminal cells rather than bytes. Escape styling must not affect layout. For daily stacked charts, calculate each segment boundary from its cumulative share so independently rounded segments cannot move the end of the bar. Terminal controls in recorded labels are data, and redirected reports do not get progress or terminal decoration.

A zero price means free only when a rate actually says so. Report missing financial information next to the figure it qualifies. Separate API list value, estimated subscription charges and recorded payments. Validate the whole payment ledger before filters and omit totals where the selection cannot be applied to a receipt.

## Status line

The status line runs on every render. A separate static binary keeps the agent readers and their dependencies out of its startup path. The npm launcher hands over directly with execve on POSIX when Node provides it, preserving pipes, terminal input and signals. Otherwise it spawns the native binary and propagates the result. Optional platform packages let npm download the one binary for the host. Maintainers can build release assets with the local Go toolchain without a CI runner, and uploading remains an explicit release action.

Claude reports each session's most recent rate-limit state. An idle session can send an older reading, so keep the highest usage among observations for the same window and let a later reset start a new one. Age out expired observations and avoid rewriting a fresh unchanged snapshot on every render. Window fields can be absent before an API response or after a reset. If storing a snapshot fails, the terminal line is still worth printing.
