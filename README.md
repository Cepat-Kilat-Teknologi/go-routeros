<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-white.svg">
    <img src="assets/logo.svg" alt="go-routeros" width="360">
  </picture>
</h1>

[![Go Reference](https://pkg.go.dev/badge/github.com/Cepat-Kilat-Teknologi/go-routeros.svg)](https://pkg.go.dev/github.com/Cepat-Kilat-Teknologi/go-routeros)
[![Test](https://github.com/Cepat-Kilat-Teknologi/go-routeros/actions/workflows/test.yml/badge.svg)](https://github.com/Cepat-Kilat-Teknologi/go-routeros/actions)
[![codecov](https://codecov.io/gh/Cepat-Kilat-Teknologi/go-routeros/graph/badge.svg)](https://codecov.io/gh/Cepat-Kilat-Teknologi/go-routeros)
[![Release](https://img.shields.io/github/v/release/Cepat-Kilat-Teknologi/go-routeros)](https://github.com/Cepat-Kilat-Teknologi/go-routeros/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/Cepat-Kilat-Teknologi/go-routeros)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

Go client for [MikroTik RouterOS](https://mikrotik.com/): the **REST API** (RouterOS v7) and the binary **API Protocol** (RouterOS v6 and v7), with TLS on both. The library code uses only the standard library.

## Features

- Both RouterOS interfaces in one module: `rest` for the v7 REST API, `api` for the API Protocol on v6 and v7.
- Every call takes a `context.Context`. In `api`, canceling a command that is waiting for its reply sends `/cancel` to the router and the connection stays usable. If the context ends while the command is still being written and the write does not finish, the client closes the connection, because a partly written command corrupts the stream.
- One `api.Client` can be shared by many goroutines. Each command carries its own `.tag`, so replies never get mixed up.
- `api.WithReconnect(true)` dials again after the router reboots or the link drops, without sending any command twice.
- `api.WithMaxInFlight` and `api.WithCancelTimeout` keep thousands of goroutines on one client safe on RouterOS 6, which can stop answering a flooded connection.
- `Listen` streams `/interface/listen`, `/log/listen` or `/interface/monitor-traffic` on a channel. A consumer that falls 10,000 replies behind has its stream canceled with `api.ErrListenOverflow`; `api.WithListenBuffer` changes the limit.
- `rest` requests time out after 90 seconds and responses are capped at 64 MiB; `rest.WithTimeout` and `rest.WithMaxResponseSize` change both.
- `rest` opens at most 8 connections to a router and queues further requests; `rest.WithMaxConnsPerHost` changes the limit.
- Tested against real routers and CHR (see [Tested on](#tested-on)).

## Install

```bash
go get github.com/Cepat-Kilat-Teknologi/go-routeros
```

Requires Go 1.26.12 or later.

## Router setup

The RouterOS user needs a group with these policies:

- `api` package: `api`.
- `rest` package: `api` and `rest-api`.

The group also needs `read` to print and `write` to change settings.

For TLS, assign a certificate to the service first. `api-ssl` without a certificate fails the handshake with current TLS clients, including Go's. See [docs/TLS_SETUP.md](docs/TLS_SETUP.md).

## Which package?

| Package | Protocol | Port | RouterOS |
|---|---|---|---|
| `api` | [API Protocol](https://manual.mikrotik.com/docs/developer-guides/api/) (TCP/TLS) | 8728 / 8729 | v6 and v7 |
| `rest` | [REST API](https://manual.mikrotik.com/docs/developer-guides/rest-api/) (HTTP/HTTPS) | 80 / 443 | v7 only |

Use `api` for RouterOS v6, for streaming, or for many commands over one connection. Use `rest` for simple CRUD on v7.

Coming from [go-routeros/routeros](https://github.com/go-routeros/routeros)? See the [migration guide](docs/MIGRATION.md#from-go-routerosrouteros).

## Quick start: `api`

```go
client, err := api.Dial("192.168.88.1", "admin", "password")
if err != nil {
    log.Fatal(err)
}
defer client.Close()
ctx := context.Background()

// Print with a property list and a query
reply, err := client.Print(ctx, "/interface",
    api.WithProplist("name", "type"),
    api.WithQuery("?type=ether"),
)
for _, re := range reply.Re {
    fmt.Println(re.Map["name"], re.Map["type"])
}

// Add returns the new item's ID
reply, err = client.Add(ctx, "/ip/address", map[string]string{
    "address": "10.0.0.1/24", "interface": "ether1",
})
id, _ := reply.Done.Get("ret")

// Stream changes until ctx is canceled
l, err := client.Listen(ctx, "/interface/listen", nil)
for sen := range l.Chan() {
    fmt.Println(sen.Map["name"], sen.Map["running"])
}
```

Errors from the router are `*api.DeviceError` (`!trap`) and `*api.FatalError` (`!fatal`). Use `api.WithTLS(true)` or `api.WithTLSConfig(...)` for API-SSL on port 8729.

Full guide: [docs/API_PROTOCOL.md](docs/API_PROTOCOL.md)

## Quick start: `rest`

```go
// The certificate is verified. For a router with its own CA,
// see docs/TLS_SETUP.md.
client := rest.NewClient("https://192.168.88.1", "admin", "password")
ctx := context.Background()

result, err := client.Print(ctx, "ip/address",
    rest.WithProplist("address", "interface"),
)

payload, _ := json.Marshal(map[string]string{
    "address": "10.0.0.1/24", "interface": "ether1",
})
result, err = client.Add(ctx, "ip/address", payload)
```

A host without `https://` uses plain HTTP. Errors from the router are `*rest.APIError`, and `rest.Decode` turns a result into your own struct.

Full guide: [docs/REST_API.md](docs/REST_API.md)

## Examples

Runnable programs in [`example/`](example/). Change the address and credentials, then `go run ./example/api/basic`.

- `api/basic`, `api/set` and `rest/basic` add an IP address and then remove it. They skip those steps unless `ROUTEROS_INTERFACE` names the interface to use.
- `api/error-handling` sends an `add` that the router should reject. It runs only when `ROUTEROS_INTERFACE` is set.
- The `rest` examples verify the router's certificate. For a test router with a self-signed certificate, `ROUTEROS_INSECURE_SKIP_VERIFY=true` turns verification off.

| `api` | `rest` |
|---|---|
| [basic](example/api/basic/main.go), [proplist](example/api/proplist/main.go), [query](example/api/query/main.go), [set](example/api/set/main.go) | [basic](example/rest/basic/main.go), [proplist](example/rest/proplist/main.go) |
| [error-handling](example/api/error-handling/main.go), [tls](example/api/tls/main.go) | [query](example/rest/query/main.go) (POST) |
| [listen](example/api/listen/main.go), [concurrent](example/api/concurrent/main.go), [reconnect](example/api/reconnect/main.go) | [filter](example/rest/filter/main.go) (GET) |

## Documentation

| Document | Contents |
|---|---|
| [docs/API_PROTOCOL.md](docs/API_PROTOCOL.md) | `api` package: options, queries, cancellation, concurrency, Listen, errors |
| [docs/REST_API.md](docs/REST_API.md) | `rest` package: options, CRUD, filters, errors, decoding |
| [docs/TLS_SETUP.md](docs/TLS_SETUP.md) | Creating certificates on RouterOS for API-SSL and HTTPS |
| [docs/MIGRATION.md](docs/MIGRATION.md) | Moving from `go-routeros/routeros` or `routerosv7-restfull-api` |
| [ARCHITECTURE.md](ARCHITECTURE.md) | How the packages work inside |
| [CHANGELOG.md](CHANGELOG.md) | Release history |

API reference: [pkg.go.dev](https://pkg.go.dev/github.com/Cepat-Kilat-Teknologi/go-routeros)

## Tested on

| RouterOS | Device | API (8728) | API-SSL (8729) | REST HTTP | REST HTTPS |
|---|---|:-:|:-:|:-:|:-:|
| 7.15 (stable) | CHR x86_64 | Yes | Yes | Yes | Yes |
| 6.49.19 (long-term) | x86 | Yes | Yes | N/A | N/A |
| 7.25.3 | CHR arm64 | Yes | Yes | Yes | Yes |
| 6.49.24 | CHR x86_64 | Yes | Yes | N/A | N/A |

N/A: RouterOS v6 has no REST API. The example programs ran on 6.49.24 (API protocol) and 7.25.3 (API protocol and REST). `WithReconnect` was tested on 7.25.3 and 6.49.24 (router rebooted under load) and on 6.49.19 (connections reset by a firewall rule). `WithMaxInFlight` and `WithCancelTimeout` were tested with 2000 goroutines on one client against all three.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md); `make check` runs vet, lint and the tests.

Report security problems privately as described in [SECURITY.md](SECURITY.md).

## License

[MIT](LICENSE)
