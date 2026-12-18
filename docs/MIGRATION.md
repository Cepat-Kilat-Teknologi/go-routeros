# Migration guide

- [From go-routeros/routeros](#from-go-routerosrouteros)
- [From routerosv7-restfull-api](#from-routerosv7-restfull-api)

## From go-routeros/routeros

The `api` package speaks the same RouterOS API protocol as
[go-routeros/routeros](https://github.com/go-routeros/routeros) v3, and its
`Reply` has the same shape (`Re` and `Done` holding `*proto.Sentence`), so
most code moves over by changing the calls rather than the reply handling.

```go
// Before
import "github.com/go-routeros/routeros/v3"

c, err := routeros.Dial("192.168.88.1:8728", "admin", "password")
c.Async() // needed before using c from several goroutines

reply, err := c.Run("/ip/address/print", "?interface=ether1", "=.proplist=address,interface")

// After
import "github.com/Cepat-Kilat-Teknologi/go-routeros/api"

c, err := api.Dial("192.168.88.1", "admin", "password")

reply, err := c.Print(ctx, "/ip/address",
    api.WithQuery("?interface=ether1"),
    api.WithProplist("address", "interface"),
)
for _, re := range reply.Re {
    fmt.Println(re.Map["address"], re.Map["interface"])
}
```

| go-routeros/routeros v3 | go-routeros `api` |
|---|---|
| `Dial`, `DialContext`, `DialTimeout` | `api.Dial`, `api.DialContext`, `api.WithTimeout` |
| `DialTLS(addr, user, pass, cfg)` | `api.Dial(addr, user, pass, api.WithTLSConfig(cfg))` |
| `Run("/x/print", "?k=v", "=.proplist=a,b")` | `Print(ctx, "/x", api.WithQuery("?k=v"), api.WithProplist("a", "b"))` |
| `Run("/x/add", "=k=v")` | `Add(ctx, "/x", map[string]string{"k": "v"})` |
| `Run("/x/set", "=.id=*1", "=k=v")` | `Set(ctx, "/x", map[string]string{".id": "*1", "k": "v"})` |
| `Run("/x/remove", "=.id=*1")` | `Remove(ctx, "/x", "*1")` |
| `Run("/system/reboot")`, `RunArgs(words)` | `Run(ctx, "/system/reboot", params)` |
| `Listen(...)`, `ListenArgsQueue(...)` | `Listen(ctx, command, params)` |
| `ListenReply.Cancel()` | `ListenReply.Cancel(ctx)`, or cancel the `ctx` given to `Listen` |
| `Async()` | Not needed: a `Client` is always safe for concurrent use |
| `*DeviceError` (holds the `!trap`/`!fatal` sentence) | `*api.DeviceError` for `!trap` (`Category`, `Message`), `*api.FatalError` for `!fatal` |

The differences that change behavior:

- **Concurrency.** Every command gets its own `.tag`, and the tag is
  registered before the command is written, so a fast reply always finds its
  caller. Commands and `Listen` streams from different goroutines share one
  connection without an async mode to turn on. For many goroutines, see
  [Many goroutines on one connection](API_PROTOCOL.md#many-goroutines-on-one-connection).
- **Cancellation.** Canceling a command's context sends `/cancel` for that
  tag only. Other commands on the same connection keep running.
- **Errors.** Use `errors.As` with `*api.DeviceError` for a failed command
  (the connection stays open) and `*api.FatalError` when the router closed
  the session.
- **Credentials.** The client does not log commands, so the login password
  never ends up in a debug log.
- **REST.** If your routers run RouterOS v7, the `rest` package covers the
  REST API with the same option style.

These points correspond to open issues in go-routeros/routeros:
[#33](https://github.com/go-routeros/routeros/issues/33),
[#34](https://github.com/go-routeros/routeros/issues/34) and
[#35](https://github.com/go-routeros/routeros/issues/35).

## From routerosv7-restfull-api

```go
// Before: package functions, credentials on every call
import routeros "github.com/sumitroajiprabowo/routerosv7-restfull-api"

result, err := routeros.Print(ctx, host, user, pass, "ip/address")
result, err := routeros.Add(ctx, host, user, pass, "ip/address", payload)
result, err := routeros.Remove(ctx, host, user, pass, "ip/address/*1")

// After: a client that keeps the credentials
import "github.com/Cepat-Kilat-Teknologi/go-routeros/rest"

client := rest.NewClient(host, user, pass)
result, err := client.Print(ctx, "ip/address")
result, err := client.Add(ctx, "ip/address", payload)
result, err := client.Remove(ctx, "ip/address/*1")
```

What else changed:

- Credentials stored once in the client (not passed on every call)
- `WithInsecureSkipVerify` for self-signed certificates
- `WithProplist` to fetch only the properties you need
- `WithQuery` and `WithFilter` for filtering
- Structured error types (`*rest.APIError`)
- New `api` package for v6 support
- TLS support for both API Protocol and REST API
- Context support for cancellation and timeouts
- `api.WithReconnect` to keep one client across router reboots and dropped links
- `api.WithMaxInFlight` and `api.WithCancelTimeout` to run thousands of goroutines on one client without flooding the router
