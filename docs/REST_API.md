# REST API Package (v7)

```go
import "github.com/Cepat-Kilat-Teknologi/go-routeros/rest"
```

The `rest` package talks to the RouterOS v7 REST API over HTTP or HTTPS.

## Quick Start

```go
package main

import (
    "context"
    "encoding/json"
    "fmt"
    "log"

    "github.com/Cepat-Kilat-Teknologi/go-routeros/rest"
)

func main() {
    // Create a client (credentials are stored, reused for every request)
    // The router certificate is verified (see TLS_SETUP.md)
    client := rest.NewClient("https://192.168.88.1", "admin", "password")

    ctx := context.Background()

    // Verify connection
    info, err := client.Auth(ctx)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println("Connected:", info)

    // List all IP addresses
    result, err := client.Print(ctx, "ip/address")
    if err != nil {
        log.Fatal(err)
    }

    data, _ := json.MarshalIndent(result, "", "  ")
    fmt.Println(string(data))
}
```

## Router requirements

- The user's group needs the `api` and `rest-api` policies.
- RouterOS ends a REST request after 60 seconds and answers with a
  `Session closed` error. A longer client timeout does not change this limit, so
  give a command that runs continuously an end, such as a `count` or `duration`
  argument.

## Many requests at once

The client opens at most 8 connections to one router. Further requests wait for
a free connection, and the wait counts against their context and timeout.
Clients with the same limit and certificate setting share those connections.

The limit exists because of this measurement on a RouterOS 7.25.3 CHR under
QEMU, with rounds of 100 and 200 requests started at once over plain HTTP:

| Connections | Result |
|---|---|
| No limit | `EOF` errors, 62 in 2000 requests at 200 per round |
| 32 and 64 | `EOF` errors |
| 8 and 16 | No errors, also with two programs running at once |

In a packet capture the router dropped data on new connections during the
burst. QEMU's network stack did not send it again, and the router closed the
idle connection 30 seconds later. An operating system's TCP stack retransmits,
so on hardware we expect delays rather than errors. We have not tested that.

Change the limit with `WithMaxConnsPerHost`; `0` removes it. A long-running
command, such as a ping, holds a connection until it ends. The router's `www`
and `www-ssl` services accept 20 sessions each by default
(`/ip/service`, `max-sessions`), counting every program that talks to it.

## Host and protocol

The scheme in the host decides the protocol:

| Host | Request goes to |
|---|---|
| `"https://192.168.88.1"` | `https://192.168.88.1/rest/...` (port 443) |
| `"192.168.88.1"` or `"http://192.168.88.1"` | `http://192.168.88.1/rest/...` (port 80) |
| `"https://192.168.88.1:8443"` | a custom port |

`WithInsecureSkipVerify` only matters for `https://` hosts. It accepts any
certificate, so use it for testing only.

If the HTTPS handshake fails, for example because the router's `www-ssl`
service has no certificate, the call returns the handshake error. Set up a
certificate as described in [TLS_SETUP.md](TLS_SETUP.md).

`WithHTTPFallback(true)` makes the client retry such a request over plain
HTTP instead. The retry sends the credentials and the request unencrypted, so
use it only on a trusted network. Before v0.5.0 this retry was always on.

A client is safe for concurrent use. Connections to the router are reused, also
between clients. Built-in clients share a copy of `http.DefaultTransport`, made
on first use. The built-in client refuses a redirect from `https` to `http`. A
client passed to `WithHTTPClient` is used unchanged.

## Proxies

`https://` requests use the proxy from the environment (`HTTPS_PROXY`,
`NO_PROXY`). Plain HTTP requests are sent directly to the router: `HTTP_PROXY`
is ignored and a wrapper set on `http.DefaultTransport` is not used, because a
proxy would receive the password. To send plain HTTP through a proxy, pass your
own client to `WithHTTPClient`.

## Client Options

Configure the client when calling `rest.NewClient()`:

```go
client := rest.NewClient(host, username, password,
    rest.WithInsecureSkipVerify(true),        // testing only: accept any certificate
    rest.WithTimeout(30 * time.Second),       // HTTP client timeout
    rest.WithMaxResponseSize(8 << 20),        // response body limit in bytes
    rest.WithMaxConnsPerHost(16),             // connections open to one router
    rest.WithHTTPFallback(true),              // retry over HTTP if HTTPS fails (unsafe)
)
```

| Option | Description | Default |
|---|---|---|
| `WithInsecureSkipVerify(bool)` | Skip TLS certificate verification | `false` (secure) |
| `WithTimeout(time.Duration)` | HTTP client timeout. `0` disables it | 90 seconds |
| `WithMaxResponseSize(int64)` | Largest response body read, for success and error responses. A larger body is an error matching `rest.ErrResponseTooLarge`. `0` removes the limit | 64 MiB |
| `WithMaxConnsPerHost(int)` | Connections open to one router; further requests wait. `0` removes the limit | 8 |
| `WithHTTPClient(*http.Client)` | Send requests with your own client. It replaces the built-in one, so `WithInsecureSkipVerify`, `WithTimeout` and `WithMaxConnsPerHost` have no effect | Built-in client |
| `WithHTTPFallback(bool)` | Retry over plain HTTP when the HTTPS handshake fails. Sends credentials unencrypted | `false` |

## Retrieving Data (Print)

```go
// List all IP addresses
result, err := client.Print(ctx, "ip/address")

// List all interfaces
result, err := client.Print(ctx, "interface")

// Get a single record by ID
result, err := client.Print(ctx, "ip/address/*1")

// Get a single record by name
result, err := client.Print(ctx, "interface/ether1")
```

## Filtering with Proplist

Limit which properties are returned. Leaving out properties that are slow to
read makes the request faster:

```go
result, err := client.Print(ctx, "ip/address",
    rest.WithProplist("address", "interface", "disabled"),
)
```

For GET requests, `.proplist` is sent as a URL query parameter:
```
GET /rest/ip/address?.proplist=address,interface,disabled
```

## Filtering with URL Parameters

Filter records using simple key-value URL parameters (GET only):

```go
result, err := client.Print(ctx, "ip/address",
    rest.WithFilter(map[string]string{
        "network":  "10.155.101.0",
        "dynamic": "true",
    }),
)
```

Multiple filters act as AND conditions. Can be combined with `WithProplist`:

```go
result, err := client.Print(ctx, "ip/address",
    rest.WithFilter(map[string]string{"dynamic": "true"}),
    rest.WithProplist("address", "interface"),
)
```

## Complex Queries (POST)

For complex filtering with logical operators, use `WithQuery` via the `Run` method (POST):

```go
// Find interfaces that are ether OR vlan type
result, err := client.Run(ctx, "interface/print", nil,
    rest.WithProplist("name", "type"),
    rest.WithQuery("type=ether", "type=vlan", "#|"),
)
```

Query operators:
- `#|`: OR (pop two values, push result)
- `#!`: NOT (pop one value, push result)
- `#&`: AND (pop two values, push result)

## Creating Records (Add)

```go
payload, _ := json.Marshal(map[string]string{
    "address":   "10.0.0.1/24",
    "interface": "ether1",
    "comment":   "Management",
})

result, err := client.Add(ctx, "ip/address", payload)
if err != nil {
    log.Fatal(err)
}
fmt.Println("Created:", result)
```

## Updating Records (Set)

```go
payload, _ := json.Marshal(map[string]string{
    "comment": "Updated via API",
})

result, err := client.Set(ctx, "ip/address/*1", payload)
```

## Deleting Records (Remove)

```go
_, err := client.Remove(ctx, "ip/address/*1")
```

## Running Commands (Run)

Execute any RouterOS command via POST:

```go
// Ping
payload, _ := json.Marshal(map[string]string{
    "address": "8.8.8.8",
    "count":   "4",
})
result, err := client.Run(ctx, "ping", payload)

// Export the configuration to backup.rsc on the router
payload, _ = json.Marshal(map[string]string{
    "compact": "", // a flag without a value takes an empty string
    "file":    "backup",
})
result, err = client.Run(ctx, "export", payload)
```

## Error Handling

Errors from RouterOS are returned as `*rest.APIError`:

```go
result, err := client.Print(ctx, "ip/address")
if err != nil {
    var apiErr *rest.APIError
    if errors.As(err, &apiErr) {
        fmt.Printf("Status: %d\n", apiErr.StatusCode)   // 404
        fmt.Printf("Message: %s\n", apiErr.Message)     // "Not Found"
        fmt.Printf("Detail: %s\n", apiErr.Detail)       // "no such command or directory"
    }
    log.Fatal(err)
}
```

RouterOS returns structured JSON errors:
```json
{"error": 404, "message": "Not Found", "detail": "no such command or directory"}
```

If the body of an error response is not JSON, `Message` holds the body as text.
If the body is empty, `Message` is the HTTP status text.

A response body over the size limit is an error matching
`rest.ErrResponseTooLarge`, for success and error responses:

```go
if errors.Is(err, rest.ErrResponseTooLarge) {
    // narrow the request with WithProplist or WithFilter,
    // or raise the limit with WithMaxResponseSize
}
```

## Methods Reference

| Method | Signature | HTTP | Description |
|---|---|---|---|
| `Auth` | `Auth(ctx) (interface{}, error)` | GET | Verify connection (calls `/rest/system/resource`) |
| `Print` | `Print(ctx, command, ...RequestOption) (interface{}, error)` | GET | Retrieve records |
| `Add` | `Add(ctx, command, payload, ...RequestOption) (interface{}, error)` | PUT | Create a new record |
| `Set` | `Set(ctx, command, payload, ...RequestOption) (interface{}, error)` | PATCH | Update an existing record |
| `Remove` | `Remove(ctx, command, ...RequestOption) (interface{}, error)` | DELETE | Delete a record |
| `Run` | `Run(ctx, command, payload, ...RequestOption) (interface{}, error)` | POST | Execute any command |

**Request Options:**

| Option | Applies to | Description |
|---|---|---|
| `WithProplist("a", "b")` | GET, POST | Limit returned properties |
| `WithQuery("k=v", "#\|")` | POST only | Complex stack-based filtering |
| `WithFilter(map[string]string{...})` | GET only | URL query parameter filtering |

An option that the method does not support is an error, and no request is sent:
`WithQuery` works only with `Run`, `WithFilter` only with `Print`, and
`WithProplist` with both. `Add`, `Set` and `Remove` accept no options.

A successful response with an empty body returns `nil, nil`.

## URL encoding

A command is the URL path below `/rest`.

| In the command | Sent to the router |
|---|---|
| `*` or `%2A` | a literal `*`, because the router does not decode `%2A` |
| A space, or another character a path cannot hold | percent-encoded (`a b` becomes `a%20b`) |
| A valid escape such as `%2F` | unchanged |

These are errors, returned before any request is sent: `?`, `#`, an invalid
escape such as `%zz`, and a `..` segment, also when encoded (`%2e%2e`,
`a%2F..`). Use `WithFilter` or `WithQuery` instead of a query string.

Write a literal `%`, `?` or `#` in a name as `%25`, `%3F` or `%23`, or address
the record by its `.id`.

In `WithFilter` and `WithProplist` values, `*` is sent literally and a space as
`%20`. Other reserved characters are percent-encoded.

## Decoding Responses

REST API methods return `interface{}`. Use `rest.Decode()` to convert responses into typed structs:

```go
type IPAddress struct {
    ID        string `json:".id"`
    Address   string `json:"address"`
    Interface string `json:"interface"`
}

result, err := client.Print(ctx, "ip/address")

// Decode into a slice of typed structs
var addresses []IPAddress
err = rest.Decode(result, &addresses)

for _, addr := range addresses {
    fmt.Printf("[%s] %s on %s\n", addr.ID, addr.Address, addr.Interface)
}
```

`Decode` marshals the result back to JSON and unmarshals it into your type.
