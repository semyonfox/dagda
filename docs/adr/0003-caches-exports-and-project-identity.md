# ADR-0003. Caches, exports and project identity

## Parsing and caching

One bad record or unreadable source should leave other usage available. Run scanners independently. File parsing can run in parallel, but emit results in input order so the first scanner or record continues to own duplicate attribution. Prefer a more complete rolling snapshot when a later copy has stronger evidence.

The cache uses a compact binary format with repeated strings interned and a trailer to reject incomplete entries. It can be rebuilt locally, so writes do not need an fsync. Its key includes the reader source and shared Turn representation. Symlinks may rule out caching the entire provider scan while still allowing cache entries for individual parsed files. Directory timestamps are not evidence of a change to an accounting store.

## Export and import

Export records as gzip-compressed gob to reduce transfer size and tolerate added or removed fields. The export carries measured usage and identity, and the receiving machine applies its own rate history and filters. Keep portable request identities and omit keys tied to just one machine. A key that names a store uses its place under the home directory in the case the disk records, because macOS and Windows can both host case-sensitive directories and folding would merge two stores. Retain the origin of an endpoint for billing attribution and discard the rest. Validate imported turns again. Different reader fingerprints trigger a compatibility warning because identity derivation may have changed.

Only runtime accounting evidence can establish that one reader mirrors another. Re-evaluate the exclusion against the filtered records in the report so a wrapper-only selection still works, while unrelated exclusions remain in effect.

## Project lineage

Use the original recorded path for audit and a verified repository family for aggregation. Prefer evidence from the live checkout where available and supplement it with durable host records for deleted worktrees or moved project roots. Historical records can contain path syntax from a different operating system. Follow the most specific known move and reject ambiguous paths instead of merging unrelated usage. The pure report builder receives lineage from its caller and does not quietly inspect host state.
