# Contributing

The product is a local Go CLI. Implementation and tests live under `engine/`.

Run `make test`, `make check` and `make build` before proposing changes. For
accounting changes, add a small synthetic fixture with independently calculated
token counts and costs. Never commit personal transcripts, machine identifiers
or credentials.

`engine/internal/layers_test.go` checks which packages may depend on which.
[Development notes](docs/development.md) map the code.
