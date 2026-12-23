# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.8.0] - 2026-12-23

This release changes behavior in both `rest` and `api`. Read the entries marked **Breaking** before you upgrade.

### Security

- The minimum Go version is now 1.26.12, which fixes standard library vulnerabilities reachable from this module.
- A release is published only after build, vet, race tests and govulncheck pass, and only the release job can write to the repository.
- The pre-commit hook scans staged changes with gitleaks, which replaces a `grep` pattern that covered only Go files and missed `:=`.
- `rest`: the client no longer follows a redirect from https to http, which resent the credentials and the request body unencrypted. A client passed to `WithHTTPClient` is not changed.

### Added

- `api.WithListenBuffer` and `api.ErrListenOverflow`: limit on the replies a `Listen` stream queues for a slow receiver.
- `rest.WithMaxConnsPerHost`: the number of connections open to one router.

### Changed

- CI requires 90% test coverage in every package outside `example/`, not only in the total.
- **Breaking:** `rest`: a command containing `?`, `#`, an invalid percent escape or a `..` segment (also encoded, such as `%2e%2e`) is rejected before any request is sent. Pass query strings with `WithFilter` or `WithQuery`.
- **Breaking:** `rest`: requests now time out after 90 seconds instead of never. `WithTimeout(0)` disables the timeout.
- **Breaking:** `rest`: at most 8 connections are open to one router, and further requests wait for a free one. Without a limit, bursts of 100 or more requests failed with `EOF` on a RouterOS 7.25.3 CHR under QEMU. `WithMaxConnsPerHost(0)` removes the limit.
- **Breaking:** `rest`: response bodies are limited to 64 MiB. A larger body is an error matching `ErrResponseTooLarge`. Change the limit with the new `WithMaxResponseSize` option.
- **Breaking:** `rest`: plain HTTP requests ignore `HTTP_PROXY` and no longer go through `http.DefaultTransport`, so a proxy cannot receive the password and a wrapper set there is not used. Use `WithHTTPClient` for a proxy.
- **Breaking:** `rest` methods return an error for an option they cannot apply instead of dropping it: `WithQuery` outside `Run`, `WithFilter` outside `Print`, and `WithProplist` on `Add`, `Set` and `Remove`.
- `rest`: clients for `https://` hosts now use the proxy from the environment (`HTTPS_PROXY`, `NO_PROXY`) and may negotiate HTTP/2.
- **Breaking:** `api`: a `Listen` stream queues at most 10000 unreceived replies by default; before, the queue had no limit. A stream that fills it is canceled, the queued replies are still delivered, and `Err` matches `ErrListenOverflow`. `WithListenBuffer(0)` removes the limit.
- **Breaking:** `api`: `ListenReply.Cancel` sends `/cancel` even if the context passed to it has ended, and can take up to 6 seconds (a 5 second bound plus the 1 second write grace). The 5 seconds include waiting for other commands to finish writing, so a long write by another command can make `Cancel` close the shared connection. Once you call `Cancel`, replies not yet in the `Chan` buffer are discarded.
- **Breaking:** `api`: a command whose context ends while it is being written gets 1 second to finish the write before the connection is closed, so a call can return up to 1 second after its deadline. A command whose context has already ended writes nothing.
- **Breaking:** `api`: if the reply has arrived by the time the context is seen to have ended, the call returns the reply.
- **Breaking:** `api`: login succeeds only on `!done`. Any other answer is an error.
- **Breaking:** `api`: an empty command or query word returns an error and nothing is sent. Such a word ended the sentence early, and the router read the words after it as a new command.
- **Breaking:** `api` and `api/proto`: a word longer than 16 MiB, or a length prefix from `0xF1` to `0xF7`, is now a read error.

### Fixed

- `api`: with `WithReconnect`, a connection dropped before the first command is noticed, so that command runs on a new connection instead of failing with `connection closed`.
- `rest`: connections are reused, also between clients, instead of a new one being opened for every HTTPS request.
- `rest`: `Run` with a `null` payload and `WithProplist` or `WithQuery` no longer panics, and large integers in the payload keep their value.
- `rest`: the host scheme is matched in any case, a host such as `httpsgw.local` is no longer treated as HTTPS, and a trailing slash no longer produces `//rest`.
- `rest`: `*` is sent literally in paths and query values, also when written as `%2A`, and a space in a query value is sent as `%20` instead of `+`.
- `rest`: valid percent escapes in a command are kept instead of rejected.
- `rest`: a successful response with an empty body returns a nil result instead of an `EOF` error.
- `api`: a read error closes the socket. Before, it stayed open until `Close`, and was never closed after a reconnect.
- `api`: `Cancel` on a stream that had ended with replies still queued left `Chan`, `Err` and `Done` blocked.
- `api`: `Cancel` with a context that had already ended could close the shared connection.
- `api`: `Client.Close` returns nil when the connection had already failed.
- `api`: commands waiting when the connection is lost return an error that wraps the cause, the same as later calls.
- `api`: the reason sent with `!fatal` is now in `FatalError.Message`.
- `api`: `Dial` accepts an IPv6 address without a port, such as `::1`.
- `api`: over TLS, closing a stalled connection no longer blocks for several more seconds.
- `api`: a `Listen` command could still count as pending for a moment after its `Chan` closed.
- `api/proto`: a corrupt length prefix can no longer make the reader allocate gigabytes or panic on 32-bit platforms.

### Documentation

- The `rest` examples verify the router's certificate unless `ROUTEROS_INSECURE_SKIP_VERIFY=true`.
- The examples that change the router take the interface from `ROUTEROS_INTERFACE` and skip the change without it.
- Documented the user group policies and the certificate that `api-ssl` needs.
- TLS guide: the ECDSA commands failed on RouterOS 7.25.3 with `bad parameter key-type`. The curve now goes in `key-size`.
- TLS guide: noted that macOS and iOS system trust rejects server certificates valid for more than 825 days.

## [0.7.0] - 2026-12-18

### Added

- `api.WithMaxInFlight`: limits how many commands wait on the router at once; other callers queue in the client. A command keeps its slot until the router is done with it. `Listen` streams are not counted. No limit by default.
- `api.WithCancelTimeout` and `api.ErrCancelTimeout`: if the router does not answer a `/cancel` in time, the connection is closed, waiting commands and `Listen` streams end with `ErrCancelTimeout`, and with `WithReconnect` the next call dials again. Off by default.
- `example/api/reconnect` uses both options.

## [0.6.0] - 2026-12-17

### Added

- `api.WithReconnect`: after the connection is lost, the next command or `Listen` dials and logs in again with the same settings. Commands that were running are not sent again, and failed attempts back off from one second to 30 seconds. Off by default.
- `api.WithOnReconnect`: a function called after each successful reconnect, for logging or starting `Listen` streams again.
- `example/api/reconnect`.

## [0.5.0] - 2026-12-14

### Security

- **Breaking:** the `rest` client no longer retries over plain HTTP when the HTTPS handshake fails; the call returns the handshake error. The retry sent the credentials unencrypted, and anyone on the path could trigger it by breaking the handshake. Pass `rest.WithHTTPFallback(true)` to get the old behavior.

### Added

- `rest.WithHTTPFallback`: retry a request over plain HTTP when the HTTPS handshake fails. Off by default.

### Changed

- `example/api/tls` verifies the router's certificate against a CA file (`-ca`) or the system roots, instead of falling back to `InsecureSkipVerify`.
- REST examples use `https://` hosts.
- Documentation: shorter README, a new ARCHITECTURE.md, and the links to the RouterOS manual moved to manual.mikrotik.com.
- SECURITY.md: report vulnerabilities through GitHub private vulnerability reporting.

## [0.4.0] - 2026-12-13

### Added

- `example/api/concurrent`: several goroutines and a Listen on one client.

### Changed

- `api.Client` is now safe for concurrent use. Every command is sent with its own `.tag` and one reader goroutine hands each reply to its command, so goroutines can share one connection and run commands while a `Listen` is active.
- Canceling the context of an `api` command now sends `/cancel` for it and leaves the connection usable. Before, the connection was left in an unknown state and had to be closed.
- Replies a `Listen` caller has not received yet are queued, so a slow receiver no longer blocks the connection.
- After the connection fails or is closed, waiting commands and later calls return an error wrapping the cause (`net.ErrClosed` after `Close`, or the `*api.FatalError`).

### Deprecated

- `api.ErrListenActive` is no longer returned.

## [0.3.0] - 2026-12-13

### Added

- `api.Client.Listen` for streaming commands (`/interface/listen`, `/log/listen`, `/interface/monitor-traffic`, ...). Replies arrive on `ListenReply.Chan()`; `Cancel` or canceling the context sends `/cancel` for the command's `.tag`, and the reader waits for both `!done` replies so the connection stays usable. Other commands on the same client return `api.ErrListenActive` while a Listen runs.
- `example/api/listen`: stream interface changes until Ctrl+C.
- `api.DialContext`: dial and log in with a context; canceling it aborts the connect or the login handshake. `api.Dial` now calls `DialContext(context.Background(), ...)`.

### Fixed

- `api.WithProplist` now takes effect. It was sent as `.proplist=...` instead of `=.proplist=...`, which RouterOS ignores, so replies always had every property. Code that reads a property it did not list, such as `.id`, must add it to the list.
- `api` commands now stop when their context is canceled, not only when its deadline passes. A canceled command returns an error wrapping `context.Canceled`; a context that is already done returns before anything is sent.
- README and CONTRIBUTING stated Go 1.21 as the minimum; `go.mod` has required Go 1.26.11 since #22.

## [0.2.0] - 2026-04-07

### Added

#### Features
- `rest.Decode()` decodes a response into a typed struct without a manual JSON round trip
- Login timeout for API Protocol: prevents hanging on unresponsive routers when `WithTimeout` is set

#### TLS/SSL Documentation
- TLS certificate setup guide (`docs/TLS_SETUP.md`): CA, server certificate, service assignment
- Go code examples for TLS connections (API Protocol and REST API)
- Guide covers IP restrictions, disabling plaintext services and exporting the CA
- ECDSA certificate alternative for RouterOS v7

#### Documentation
- Split README from 868 to 231 lines, detailed docs moved to `docs/` directory
- `docs/REST_API.md`: full REST API reference
- `docs/API_PROTOCOL.md`: full API Protocol reference
- `docs/TLS_SETUP.md`: RouterOS certificate setup guide
- `docs/MIGRATION.md`: migration guide from routerosv7-restfull-api
- Code comments in US English on all 14 source files
- Updated CONTRIBUTING.md with integration testing section
- Added TLS advice to SECURITY.md

#### Integration Testing
- Verified all examples against real RouterOS devices:
  - **RouterOS 7.15 (stable)**: CHR x86_64: API, API-SSL, REST HTTP, REST HTTPS
  - **RouterOS 6.49.19 (long-term)**: x86: API, API-SSL
- Confirmed identical output format between v6 and v7

#### CI/CD
- Codecov integration with dynamic coverage badge
- `golangci-lint` v2 job in CI pipeline
- 100% coverage enforcement (fails CI if below 100%)
- Go 1.24 added to test matrix
- Windows added to test matrix (ubuntu, macos, windows)
- `go mod verify` dependency audit step

### Fixed
- **REST client**: handle HTTP 204 No Content on DELETE, RouterOS returns empty body on successful delete, which caused `EOF` error in `decodeJSONBody`
- **REST client**: rename `shouldRetryTlsErrorRequest` → `shouldRetryTLSErrorRequest` for idiomatic Go naming
- **API client**: suppress `errcheck` warnings on `SetDeadline` and `ReadSentence` calls
- **proto/writer**: suppress `errcheck` warnings on buffered write operations
- **golangci-lint**: update config to v2 format

### Changed
- Bump `actions/checkout` from v4 to v6
- Bump `actions/setup-go` from v5 to v6
- Bump `codecov/codecov-action` from v5 to v6
- Bump `github.com/stretchr/testify` from v1.8.4 to v1.11.1

---

## [0.1.0] - 2026-04-07

### Added

#### REST API Package (`rest/`)
- `Client` with `NewClient()` and functional options (`WithInsecureSkipVerify`, `WithTimeout`, `WithHTTPClient`)
- CRUD methods: `Auth`, `Print`, `Add`, `Set`, `Remove`, `Run`
- Request options: `WithProplist`, `WithQuery`, `WithFilter`
- Structured error type `APIError` with `StatusCode`, `Message`, `Detail`
- Automatic HTTPS/HTTP protocol detection with TLS fallback
- Context support for cancellation and timeouts

#### API Protocol Package (`api/`)
- `Client` with `Dial()` and functional options (`WithTLS`, `WithTLSConfig`, `WithTimeout`)
- CRUD methods: `Auth`, `Print`, `Add`, `Set`, `Remove`, `Run`
- Request options: `WithProplist`, `WithQuery`
- Structured error types: `DeviceError` (trap) and `FatalError`
- Auto-detect authentication (pre/post-6.43 RouterOS)
- MD5 challenge-response login for legacy RouterOS
- Context deadline support for TCP operations
- `!empty` reply handling (RouterOS 7.18+)

#### Wire Protocol (`api/proto/`)
- Binary length-prefix encoding/decoding (1-5 byte variable length)
- `Sentence`, `Pair` structs for structured data
- `Reader` and `Writer` for wire format I/O
- `ParseWord` for API word parsing

#### Documentation
- README covering both packages
- Usage examples for REST and API Protocol
- Godoc example functions for pkg.go.dev
- Thread safety documentation

#### CI/CD
- GitHub Actions workflow (Go 1.21/1.22/1.23, Ubuntu/macOS/Windows)
- 100% test coverage across all packages
- golangci-lint integration

[Unreleased]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.8.0...HEAD
[0.8.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.7.0...v0.8.0
[0.7.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.6.0...v0.7.0
[0.6.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.5.0...v0.6.0
[0.5.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.4.0...v0.5.0
[0.4.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Cepat-Kilat-Teknologi/go-routeros/releases/tag/v0.2.0
