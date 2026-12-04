---
name: delete-comment
description: Use when auditing Dagda comments, removing stale or redundant comments, or adding a comment that needs a baseline update.
---

# Audit source comments

1. Read the nearby code and its tests. Delete comments that paraphrase the implementation or describe an obsolete behaviour.
2. If a comment excuses an implementation defect, verify the defect, delete the comment and file an issue for the fix. Group trivial instances of the same problem.
3. Keep a local decision in one or two lines when it explains a contract or a surprising choice. Move longer reasoning and decisions shared across files to the relevant ADR under `docs/adr/`. Leave a single `ADR-NNNN` pointer where the link helps.
4. Leave generated, vendored, fixture and migration files alone. Preserve directives, licence headers, shebangs and ADR pointers.
5. Run `make comment-baseline` and inspect the diff. The baseline records non-exempt comment lines per source file. A file absent from the baseline starts at zero. Counts must drop when comments are removed. A justified increase belongs in the same PR as the comment so reviewers can see it.
6. Run `make check`. Report the audit counts, lines removed and remaining baseline. Keep changes to behaviour in their own PRs.
