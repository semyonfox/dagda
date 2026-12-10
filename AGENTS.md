# Dagda

Local Go CLI. Source and tests live in `engine/`. CI runs `make test`, `make check` and `make build`.

- Tests use small synthetic fixtures in temp directories, never real agent logs.
- Work out expected token and cost totals by hand, not from the code under test.
- API list-rate value is not a bill. Keep it apart from invoices and subscription costs.
- Never commit secrets, personal logs, machine identifiers or session URLs.
- No commits, pushes, releases or publishing without asking.

`engine/internal/layers_test.go` checks package boundaries, keeps terminal output in `internal/cli` and makes tests move the home directory with `testhome.Set`.

attribution: on
