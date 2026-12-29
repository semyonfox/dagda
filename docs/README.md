# Documentation

Start with the [project README](../README.md) for installation and a short
description of the local CLI. The [CLI reference](../engine/README.md) covers
everyday reports, filters, cache behavior, pricing and provider setup.

Open [the sample report](landing/index.html) locally to explore a simulated week
by agent and model. Keep the files in `landing/` together.

The [provider inventory](provider-inventory.md) lists the 58 audited adapters,
their identifiers and their source limits. `dagda agents` shows the catalog on a
machine, while `dagda agents --installed` limits it to detected source paths.

The `provider-evidence-*.md` notes record the storage contracts and accounting
limits behind each reader. [Provider validation](provider-validation.md) records
the synthetic-fixture checks that support those claims.

[Development notes](development.md) map the Go packages for contributors.
