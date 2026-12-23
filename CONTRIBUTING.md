# Contributing to go-routeros

How to set up, test and submit changes to go-routeros.

## Getting Started

1. Fork the repository
2. Clone your fork:
   ```bash
   git clone https://github.com/YOUR_USERNAME/go-routeros.git
   cd go-routeros
   ```
3. Create a branch:
   ```bash
   git checkout -b feature/your-feature
   ```

## Development

### Prerequisites

- Go 1.26.12 or later
- Make (optional, for convenience commands)
- [golangci-lint](https://golangci-lint.run/) v2
- [lefthook](https://github.com/evilmartians/lefthook) and [gitleaks](https://github.com/gitleaks/gitleaks) (optional, for git hooks)

Run `lefthook install` once to enable the hooks in `lefthook.yml`: `gofmt`,
`go vet` and a gitleaks secret scan before each commit, and `go test ./...`
before each push.

### Running Tests

```bash
# Run all tests
make test

# Run tests with coverage
make cover

# Run linter
make lint

# Run all checks
make check
```

### Code Standards

- Test coverage stays at 90% or more for every package.
- `golangci-lint` v2 reports no issues (config in `.golangci.yml`).
- Comments are in US English and follow godoc conventions. Every exported name has a doc comment that starts with the name.
- New code follows the patterns already in the package.

### Commit Messages

Follow [Conventional Commits](https://www.conventionalcommits.org/):

```
feat(api): add WithReconnect
fix(rest): keep large integers in POST payloads
docs: add a CA pool example for rest
test(api): cover a !fatal reply during login
chore(deps): bump testify to v1.12.1
refactor(api/proto): simplify length encoding
```

### Pull Request Process

1. Run `make check`; it must pass
2. Update documentation if needed, and add an entry under `[Unreleased]` in [CHANGELOG.md](CHANGELOG.md) for any change users will notice
3. Add tests for new functionality (coverage must stay at 90% or more)
4. Keep PRs focused: one feature or fix per PR
5. Fill out the PR template

## Project Structure

See [ARCHITECTURE.md](ARCHITECTURE.md) for how the packages work.

```
go-routeros/
├── rest/           # REST API client (v7, HTTP/HTTPS)
├── api/            # API Protocol client (v6 & v7, TCP/TLS)
│   └── proto/      # Wire protocol binary encoding
├── example/        # Usage examples (api + rest)
├── docs/           # Detailed documentation (REST_API, API_PROTOCOL, TLS_SETUP, MIGRATION)
├── assets/         # Logo and social preview image
└── .github/        # CI workflows, issue/PR templates, Dependabot
```

## Integration Testing

Unit tests run against mock servers. For integration testing against real RouterOS devices:

### Prerequisites

- RouterOS v7 device (for REST API + API Protocol testing)
- RouterOS v6 device (for API Protocol backward-compatibility testing)
- API service enabled on both devices (`/ip service enable api`)

### Running Examples

The examples hold the router address, user and password in the code, except
`api/tls` and `api/reconnect`: edit them before you run one. They also read two
environment variables:

| Variable | Used for |
|---|---|
| `ROUTEROS_INTERFACE` | Interface that `api/basic`, `api/set`, `api/error-handling` and `rest/basic` change. Without it they skip the change |
| `ROUTEROS_INSECURE_SKIP_VERIFY` | `true` makes the REST examples accept any certificate (testing only) |

`api/tls` takes `-addr` and `-ca` and logs in as `admin` with an empty
password. `api/reconnect` takes `-addr`, `-user`, `-pass` and `-workers`.

Some examples add, change and remove records. Run them against a test router.

```bash
# API Protocol examples (works on v6 & v7)
go run ./example/api/basic/
go run ./example/api/proplist/
go run ./example/api/query/
go run ./example/api/set/
go run ./example/api/error-handling/
go run ./example/api/listen/        # streams until Ctrl+C
go run ./example/api/concurrent/
go run ./example/api/reconnect/ -addr 192.168.88.1 -user admin -pass secret  # runs until Ctrl+C

# API Protocol with TLS (requires certificate setup, see docs/TLS_SETUP.md)
go run ./example/api/tls/ -addr 192.168.88.1 -ca local-ca.crt

# REST API examples (v7 only)
go run ./example/rest/basic/
go run ./example/rest/proplist/
go run ./example/rest/filter/
go run ./example/rest/query/
```

### TLS Testing

To test TLS connections, certificates must be configured on the router. See the [TLS/SSL Setup Guide](docs/TLS_SETUP.md) for step-by-step instructions.

Tested RouterOS versions are listed in the [README](README.md#tested-on).

A free [Cloud Hosted Router](https://manual.mikrotik.com/docs/getting-started/installation-and-upgrade/install/chr-installation/) image in QEMU or VirtualBox is enough for most testing.

## Questions?

Open a [Discussion](https://github.com/Cepat-Kilat-Teknologi/go-routeros/discussions) for questions or ideas.

## License

By contributing, you agree that your contributions will be licensed under the MIT License.
