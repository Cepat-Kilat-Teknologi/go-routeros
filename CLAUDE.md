# go-routeros

Go client library for MikroTik RouterOS: the REST API (v7, package `rest`) and
the API Protocol (v6 and v7, package `api`).

## Build & Test

```bash
make check          # go vet, golangci-lint, race tests
make cover          # coverage report
```

## Conventions

- Standard library only; testify is used by tests.
- Test coverage stays at 90% or more in every package outside `example/`.
- A change users will notice gets an entry under `[Unreleased]` in `CHANGELOG.md`.
- Conventional Commits, and every change goes through a pull request.
- Never commit router addresses, credentials or config exports: the repository is public.

> For architecture, patterns, and conventions see `ARCHITECTURE.md` in this directory.
