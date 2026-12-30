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

## Export and import

Neighbouring calls can share immutable session and billing fields in memory. Give a call its own copy when a fuller snapshot changes those fields. Export a flat `Turn` for each call so older readers still see the same fields. On large exports the encoder can reclaim the scan before gob buffers the full slice.

Export records as gzip-compressed gob to reduce transfer size and tolerate added or removed fields. The export carries measured usage and identity, and the receiving machine applies its own rate history and filters. Keep portable request identities and omit keys tied to just one machine. A key that names a store uses its place under the home directory in the case the disk records, because macOS and Windows can both host case-sensitive directories and folding would merge two stores. Retain the origin of an endpoint for billing attribution and discard the rest. Validate imported turns again. Different reader fingerprints trigger a compatibility warning because identity derivation may have changed.

Only runtime accounting evidence can establish that one reader mirrors another. Re-evaluate the exclusion against the filtered records in the report so a wrapper-only selection still works, while unrelated exclusions remain in effect.

## Project lineage

Use the original recorded path for audit and a verified repository family for aggregation. Prefer evidence from the live checkout where available and supplement it with durable host records for deleted worktrees or moved project roots. Historical records can contain path syntax from a different operating system. Follow the most specific known move and reject ambiguous paths instead of merging unrelated usage. The pure report builder receives lineage from its caller and does not quietly inspect host state.
