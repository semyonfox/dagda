# ADR-0003. Caches, exports and project identity

## Parsing and caching

One bad record or unreadable source should leave other usage available. Run scanners independently. File parsing can run in parallel, but emit results in input order so the first scanner or record continues to own duplicate attribution. Prefer a more complete rolling snapshot when a later copy has stronger evidence.

The cache uses a compact binary format with repeated strings interned and a length and checksum to reject incomplete entries. Readers that can refresh one log at a time share one append-only cache file per agent. The [scan cache](../../engine/README.md#scan-cache) lists them. A cached log must still match its dependencies, including a Codex parent, a Gemini project registration or an OpenClaw session binding. A failed parse leaves other files reusable and the warning visible on the next scan. A log that parses with a warning is cached along with that warning.

Long Claude Code and Codex transcripts can grow by one reply between reports. Prepare a 128-bit XXH3 checksum for plain logs of at least 8 MiB that changed in the last hour or have grown since the last scan. Recency only determines when to start tracking a file. A larger file may also have been rewritten. Verify the entire old prefix and require a newline at its end before reusing any calls.

For Claude, the two parts must have disjoint call keys. A command without a counted call can still supply a directory to another line, so it rules out reuse across an append. Merge copies across transcripts as usual.

For Codex, save the active turn ID when per-response records cover the counts. For older rollouts, keep the last counter snapshot and sequence number so repeated counters stay suppressed and call keys remain stable. Only resume a standalone rollout when the previous calls and this state account for the whole prefix. Fall back to the full reader for forks, pending commands, a new session header or a change of format that could replace earlier counts.

For subscription windows the summary tracks the newest reading in each of the five most recently modified Codex rollouts. Keep only the position and checksums needed to locate and verify the row. Read plan details from the log and check expiry at display time. Only reuse the position across a verified append if the observation time came from the record itself. The fallback can use the modification time, which changes on append.

The scan cache holds usage and can be rebuilt locally, so writes do not need an fsync. Its key includes the reader source and shared Turn representation. Symlinks may rule out caching the entire provider scan while still allowing cache entries for individual parsed files. A log's modification time is enough to leave it out of a report that starts later, because agents only append to logs, but copied calls mean related logs must be kept or left out together. Directory timestamps are not evidence of a change to an accounting store.

Prices are separate. A report decodes the rates it needs from the current JSON. The bundled file and downloads that reproduce the sorted output of `pricing-sync` support binary search. The refresh marker carries a 128-bit XXH3 checksum so even a same-size edit with an unchanged date switches to full indexing. Older markers are empty and still throttle checks.

## Saved usage

An agent can delete the only local copy of a measured call. Keep the
[accounting history](../../engine/README.md#saved-usage) outside the scan
cache. It has its own format version. Version one fixes the packed turn
layout, including the optional evidence of copies and aggregate coverage.
Changes to that layout need a compatible reader for prior versions. A new
reader fingerprint invalidates cache entries and leaves history intact.

An unchanged log can stand in for its saved records. Changed and missing
logs must be reconciled together because a move or a rewrite can change the
file, sequence or available identifiers. Prefer stable request identities,
then match equivalent positional records one for one. Keep the stronger
snapshot of a partial reply. A matching timestamp and token count alone
cannot override two distinct request ids.

Some agents write one session as a total in one place and as separate calls in
another. If the calls are later deleted, the next scan reads the total and the
saved calls would be added to it. When one covers the other, keep one view.

A saved block also records the log it came from and how that log looked, the
reader that produced it and the time of its newest call. A release can rename
calls or stop counting one. When the reader has changed and the log has not, its
new account replaces the saved one. If the log has changed as well, only the
sessions it still holds are replaced. Calls from a deleted log stay, and match a
moved copy by their time and counts. Without this, one changed key format would
double every saved call.

Any change to the ingest package makes it a new reader. The cost is a call the
agent deleted from a session it kept, between the last run of one build and the
first run of the next. It looks the same as a call the new reader rejects, so
it is dropped. Keeping both would bring back rejected calls from every database
that is still in use.

Once a log has gone, leave its block where it is. Rewriting those calls whenever
another log grew made reports slower with every deleted log. A report with a
start date skips blocks that end before it, unless a log read in that run has
calls as old as theirs or a saved copy could have its real date in one of them.
A copy whose own log has gone gets its real date once, so later reports can skip
again.

Append changed blocks and a checksummed index. Appending does not wait for the
disk, because the new calls are normally still in the agent's logs. Waiting
made a first scan up to 40% slower. A power cut soon after a save can lose that
block, and Dagda only notices once the logs it came from have gone. A new file
is synced before it takes its name. It may hold the only copy, and a torn first
save has no earlier snapshot to fall back on. When two runs save at once, the
second leaves its new calls for the next run. After an interrupted write, use
the last complete snapshot with a warning and append a new one. A damaged block
stays in the file and warns when its calls are needed, while new calls keep
saving after it. Never overwrite damaged or unfamiliar data. Only store
measured fields. Reuse the normal pricing and report filters each time.

Keep a separate history for each folder an agent setting selects. People keep
several accounts in separate folders, and one shared history would add each
account's calls to the other's reports.

## Export and import

Neighbouring calls can share immutable session and billing fields in memory. Give a call its own copy when a fuller snapshot changes those fields. Export a flat `Turn` for each call so older readers still see the same fields. On large exports the encoder can reclaim the scan before gob buffers the full slice.

Export records as gzip-compressed gob to reduce transfer size and tolerate added or removed fields. The export carries measured usage and identity, and the receiving machine applies its own rate history and filters. Keep portable request identities and omit keys tied to just one machine. A key that names a store uses its place under the home directory in the case the disk records, because macOS and Windows can both host case-sensitive directories and folding would merge two stores. Retain the origin of an endpoint for billing attribution and discard the rest. Validate imported turns again. Different reader fingerprints trigger a compatibility warning because identity derivation may have changed.

Only runtime accounting evidence can establish that one reader mirrors another. Re-evaluate the exclusion against the filtered records in the report so a wrapper-only selection still works, while unrelated exclusions remain in effect.

## Project lineage

Use the original recorded path for audit and a verified repository family for aggregation. Prefer evidence from the live checkout where available and supplement it with durable host records for deleted worktrees or moved project roots. Historical records can contain path syntax from a different operating system. Follow the most specific known move and reject ambiguous paths instead of merging unrelated usage. The pure report builder receives lineage from its caller and does not quietly inspect host state.
