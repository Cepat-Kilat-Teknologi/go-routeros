# API Protocol Package (v6 & v7)

```go
import "github.com/Cepat-Kilat-Teknologi/go-routeros/api"
```

The `api` package communicates with RouterOS devices using the binary TCP-based API Protocol. Works with **all RouterOS versions** (v6 and v7).

## Quick Start

```go
package main

import (
    "context"
    "fmt"
    "log"

    "github.com/Cepat-Kilat-Teknologi/go-routeros/api"
)

func main() {
    // Connect and authenticate (auto-detects auth method)
    client, err := api.Dial("192.168.88.1", "admin", "")
    if err != nil {
        log.Fatal(err)
    }
    defer client.Close()

    ctx := context.Background()

    // Verify connection
    reply, err := client.Auth(ctx)
    if err != nil {
        log.Fatal(err)
    }
    fmt.Println("Platform:", reply.Re[0].Map["platform"])

    // List all IP addresses
    reply, err = client.Print(ctx, "/ip/address",
        api.WithProplist("address", "interface"),
    )
    if err != nil {
        log.Fatal(err)
    }

    for _, re := range reply.Re {
        fmt.Printf("  %s on %s\n", re.Map["address"], re.Map["interface"])
    }
}
```

## Client Options

Configure when calling `api.Dial()`:

```go
// Plain TCP (default, port 8728)
client, err := api.Dial("192.168.88.1", "admin", "password")

// With TLS (port 8729)
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithTLS(true),
)

// With custom TLS config (e.g., skip certificate verification)
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithTLSConfig(&tls.Config{
        InsecureSkipVerify: true,
    }),
)

// Bound the dial and login
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithTimeout(10 * time.Second),
)

// Custom port
client, err := api.Dial("192.168.88.1:9000", "admin", "password")
```

| Option | Description | Default |
|---|---|---|
| `WithTLS(bool)` | Enable TLS connection (port 8729) | `false` |
| `WithTLSConfig(*tls.Config)` | Custom TLS configuration (implies TLS) | `nil` |
| `WithTimeout(time.Duration)` | Timeout for the dial and login only; use a context for each command | No timeout |
| `WithReconnect(bool)` | Dial and log in again on the next command after the connection is lost (see [Reconnecting](#reconnecting)) | `false` |
| `WithOnReconnect(func())` | Called in its own goroutine after each successful reconnect | `nil` |
| `WithMaxInFlight(int)` | Most commands waiting on the router at once; other callers queue in the client (see [Many goroutines on one connection](#many-goroutines-on-one-connection)) | No limit |
| `WithListenBuffer(int)` | Replies each `Listen` stream queues for a slow receiver; zero or less means no limit (see [Listen](#listen-queue-limit)) | `10000` |
| `WithCancelTimeout(time.Duration)` | Close the connection with `ErrCancelTimeout` if the router does not answer a `/cancel` in time | Wait forever |

**Default ports:**
- Plain TCP: `8728`
- TLS: `8729`
- Custom port: specify in address (`"host:port"`)

### Dialing with a context

`api.DialContext` takes a context that bounds the TCP/TLS connect and the
login handshake. `api.Dial` is `DialContext(context.Background(), ...)`.

```go
ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
defer cancel()

client, err := api.DialContext(ctx, "192.168.88.1", "admin", "password")
```

### Cancellation

Every method takes a `context.Context`. When the context is canceled or its
deadline passes while a command waits for the router, the method returns an
error that wraps `context.Canceled` or `context.DeadlineExceeded`, and the
client sends `/cancel` for that command in the background. The connection
stays usable; the rest of the canceled command's replies are dropped.

Canceling does not undo a command. An `add`, `set` or `remove` that the router
has already started usually still completes, so check the router's state
before retrying one.

A command whose context has already ended is not sent. If the context ends
while the command is being written, the write gets one more second, because a
partly written sentence would corrupt the stream. If it still has not
finished, the connection is closed and every later call returns an error
wrapping the cause. If the reply has arrived by the time the context is seen
to have ended, the call returns the reply.

### Concurrent use

A `Client` is safe for concurrent use. Each command is sent with its own
`.tag`, and one reader goroutine hands every reply to the command it belongs
to, so goroutines can share one connection:

```go
var wg sync.WaitGroup
for _, name := range []string{"ether1", "ether2", "ether3"} {
    wg.Add(1)
    go func(name string) {
        defer wg.Done()
        reply, err := client.Print(ctx, "/interface",
            api.WithQuery("?name="+name))
        // ...
    }(name)
}
wg.Wait()
```

Commands are written one at a time, but the router can work on several at
once and answer in any order. `Listen` streams run alongside other commands.

If the connection fails (a read error, `!fatal`, or `Close`), every waiting
command and stream ends with that error, and later calls fail at once. Dial a
new client to continue, or create the client with `WithReconnect`.

### Many goroutines on one connection

The client itself has no limit on how many commands share a connection, but
routers do. In our tests, RouterOS 6 sometimes stopped answering a
connection once a few hundred commands were queued on it at the same time
(600 and 800 sometimes stalled; with 200, and with 100 under heavy writes,
it happened now and then). It stopped sending replies but left the
connection open and reported no error. RouterOS 7 handled 2000 at once and closed the
connection at 3000 and above. The same happened with a bare connection that
does not use this client, so it is router behavior.

With a limit of 50, RouterOS 6 kept answering in every test, reads and
writes alike, and throughput was the same as with higher limits: the router
sets the pace, not the number of queued commands. Those tests ran 2000
goroutines on one client against RouterOS 6.49.19 (real hardware), and
6.49.24 and 7.25.3 (CHR), through link resets, reboots, Listen streams
opened and canceled thousands of times, and 2000 goroutines writing at once.

Two options keep a busy client clear of this:

```go
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithMaxInFlight(50),               // at most 50 commands on the router at once
    api.WithCancelTimeout(10*time.Second), // close a connection the router stopped answering
    api.WithReconnect(true),               // and dial again on the next call
)
```

- **`WithMaxInFlight(n)`** lets at most `n` commands wait on the router;
  further callers wait in the client until a slot is free or their context
  ends. A command keeps its slot until the router is done with it: if the
  caller's context ends first, the slot comes back when the router answers
  the `/cancel`. `Listen` streams do not take slots, so keep their number
  modest on RouterOS 6: hundreds of streams opened and canceled every second
  slow every other command down.
- **`WithCancelTimeout(d)`** treats a `/cancel` that gets no answer within `d`
  as a router that stopped answering. The connection is closed, waiting
  commands return an error wrapping `api.ErrCancelTimeout`, and `Listen`
  streams end with it. With `WithReconnect`, the next call dials again.
  Without this option, a quiet router leaves every later call waiting for its
  own context to end, and a canceled `Listen` never finishes.

Thousands of goroutines can share one client this way; the limit only
decides how many of them talk to the router at a time.

### Reconnecting

A long-running program, such as an ISP billing service, can keep one client
for its whole life with `WithReconnect`:

```go
client, err := api.Dial("192.168.88.1", "admin", "password",
    api.WithReconnect(true),
    api.WithOnReconnect(func() { log.Println("reconnected to the router") }),
)
```

When the router reboots or the network drops, the commands that were running
return the connection error. The next command dials and logs in again with the
same address, credentials and options, then runs as usual. Goroutines that
call at the same time share one attempt.

- **Nothing is sent twice.** A command that was running when the connection
  was lost is not repeated, because the router may already have carried it
  out. Check the router's state before retrying an `add`, `set` or `remove`.
- **Listen streams end.** Start them again, for example from the
  `WithOnReconnect` function.
- **Back-off.** If the reconnect fails, calls return that error at once for one
  second, then 2, 4 and so on up to 30 seconds, before the next attempt. A
  successful reconnect resets the wait.
- **`Close` is final.** A closed client does not reconnect.
- **A router that goes quiet** without closing the connection is not seen as
  lost. Add `WithCancelTimeout` so such a connection is closed and the next
  call reconnects.

## Retrieving Data (Print)

```go
// List all IP addresses
reply, err := client.Print(ctx, "/ip/address")

// List all interfaces
reply, err := client.Print(ctx, "/interface")

// List firewall rules
reply, err := client.Print(ctx, "/ip/firewall/filter")
```

API Protocol commands start with `/` (`/ip/address`). REST paths do not (`ip/address`).

## Filtering with Proplist

Limit returned properties for better performance:

```go
reply, err := client.Print(ctx, "/ip/address",
    api.WithProplist("address", "interface", "disabled"),
)

for _, re := range reply.Re {
    fmt.Printf("Address: %s, Interface: %s, Disabled: %s\n",
        re.Map["address"], re.Map["interface"], re.Map["disabled"])
}
```

## Filtering with Query

Queries are evaluated on a stack: each `?` word pushes a result, and `?#` operators combine the results on top.

```go
// Simple equals filter
reply, err := client.Print(ctx, "/interface",
    api.WithQuery("?type=ether"),
)

// OR logic: type=ether OR type=vlan
reply, err := client.Print(ctx, "/interface",
    api.WithProplist("name", "type"),
    api.WithQuery("?type=ether", "?type=vlan", "?#|"),
)

// NOT logic: NOT disabled
reply, err := client.Print(ctx, "/interface",
    api.WithQuery("?disabled=true", "?#!"),
)

// Greater than: routes with non-empty comment
reply, err := client.Print(ctx, "/ip/route",
    api.WithQuery("?>comment="),
)

// Combined: (type=ether OR type=vlan) AND NOT disabled
reply, err := client.Print(ctx, "/interface",
    api.WithQuery(
        "?type=ether",
        "?type=vlan",
        "?#|",
        "?disabled=true",
        "?#!",
        "?#&",
    ),
)
```

**Query operators:**

| Syntax | Description |
|---|---|
| `?name` | Push true if the item has the property |
| `?-name` | Push true if the item does not have the property |
| `?name=x` | Push true if property equals `x` |
| `?=name=x` | Same as `?name=x` |
| `?>key=value` | Push true if property > value |
| `?<key=value` | Push true if property < value |
| `?#\|` | Pop two, push OR result |
| `?#!` | Pop one, push NOT result |
| `?#&` | Pop two, push AND result |

## Creating Records (Add)

```go
reply, err := client.Add(ctx, "/ip/address", map[string]string{
    "address":   "10.0.0.1/24",
    "interface": "ether1",
    "comment":   "Management network",
})
if err != nil {
    log.Fatal(err)
}

// Get the ID of the created record
id, _ := reply.Done.Get("ret")
fmt.Println("Created record ID:", id)
```

## Updating Records (Set)

```go
_, err := client.Set(ctx, "/ip/address", map[string]string{
    ".id":     "*1",
    "comment": "Updated via API",
    "disabled": "yes",
})
```

## Deleting Records (Remove)

```go
_, err := client.Remove(ctx, "/ip/address", "*1")
```

## Running Commands (Run)

Execute any RouterOS command:

```go
// Reboot the device
_, err := client.Run(ctx, "/system/reboot", nil)

// Run a script
_, err = client.Run(ctx, "/system/script/run", map[string]string{
    ".id": "*1",
})

// Get system resource info
reply, err := client.Run(ctx, "/system/resource/print", nil)
if err != nil {
    log.Fatal(err)
}
for _, re := range reply.Re {
    fmt.Printf("Uptime: %s, CPU: %s%%\n",
        re.Map["uptime"], re.Map["cpu-load"])
}
```

## Streaming Commands (Listen)

Some commands keep sending replies until they are stopped: `listen` on any
menu (`/interface/listen`, `/ip/dhcp-server/lease/listen`, `/log/listen`) and
monitors such as `/interface/monitor-traffic`. `Listen` starts one and returns
right away; each `!re` reply arrives on a channel.

```go
l, err := client.Listen(ctx, "/interface/monitor-traffic",
    map[string]string{"interface": "ether1"},
    api.WithProplist("rx-bits-per-second", "tx-bits-per-second"),
)
if err != nil {
    log.Fatal(err)
}

for sen := range l.Chan() {
    fmt.Println(sen.Map["rx-bits-per-second"], sen.Map["tx-bits-per-second"])
}
if err := l.Err(); err != nil {
    log.Fatal(err)
}
```

The command is sent with a `.tag`. To stop it, call `l.Cancel(ctx)` or cancel
the context given to `Listen`; either sends `/cancel =tag=...`. The channel is
closed once the router has ended the command. The `interrupted` trap that RouterOS
sends for a canceled command is not reported as an error.

| Method | Description |
|---|---|
| `Chan()` | `!re` sentences; closed when the command ends |
| `Cancel(ctx)` | Send `/cancel` for this command and discard replies not yet in `Chan`'s buffer. Sends nothing if already ended or canceled |
| `Err()` | After `Chan` is closed: `nil`, `*DeviceError`, `*FatalError` or the connection error |
| `Done()` | After `Chan` is closed: the final `!done` sentence, or `nil` |

Notes:

- Other commands and other Listen streams can run on the same `Client` while a
  Listen runs.
- Replies you have not received yet are queued in memory, so a slow receiver
  does not hold up other commands. Keep receiving from `Chan` until it is
  closed; after a cancel, queued sentences are dropped.
- <a id="listen-queue-limit"></a>The queue holds 10000 replies
  (`WithListenBuffer`), on top of the 16 in `Chan`. When it is full and another
  reply arrives, the client cancels the stream and discards that reply and
  later ones. `Chan` still delivers what was queued, then closes, and
  `errors.Is(l.Err(), api.ErrListenOverflow)` is true. Read the current state
  again before you call `Listen`, because changes were missed.
- A removed item arrives as a sentence with only `.id` and `.dead`. With
  `WithProplist`, list both or the removal arrives as an empty sentence.
- `Listen` returns once the command is written, not once the router has started
  it. Changes made right after it returns can be missed.
- `Cancel` sends `/cancel` even if `ctx` has already ended. It can take up to
  six seconds: a five second bound, then one second of grace for a write that
  has started. If the write fails or does not finish, the connection is closed.
  The five seconds include waiting for other commands to finish writing, so a
  long write by another command can make `Cancel` close the shared connection.
- If the router never answers the `/cancel`, the stream waits for it, unless
  the client has `WithCancelTimeout`: then the connection is closed after that
  time and `Err` wraps `api.ErrCancelTimeout`.
- A router that is shut down normally ends the command with `!done`, so `Err()`
  is `nil`. If `Chan` closes and you did not cancel, redial and listen again.
- See [`example/api/listen`](../example/api/listen/main.go) for a full program.

## Error Handling

The API Protocol has two error types:

**`*api.DeviceError`**: returned when RouterOS sends a `!trap` response:

```go
reply, err := client.Print(ctx, "/ip/address")
if err != nil {
    var de *api.DeviceError
    if errors.As(err, &de) {
        fmt.Printf("Category: %d\n", de.Category)  // 0-7
        fmt.Printf("Message: %s\n", de.Message)
    }
    log.Fatal(err)
}
```

Trap categories:

| Category | Meaning |
|---|---|
| 0 | Missing item or command |
| 1 | Argument value failure |
| 2 | Command interrupted |
| 3 | Scripting failure |
| 4 | General failure |
| 5 | API-related failure |
| 6 | TTY-related failure |
| 7 | Value from `:return` |

**`api.ErrListenOverflow`**: a `Listen` stream filled its queue and the client
canceled it (see [Listen](#listen-queue-limit)). The connection stays open.

**`api.ErrCancelTimeout`**: the router did not answer a `/cancel` within the
time set by `WithCancelTimeout`, so the client closed the connection. Check it
with `errors.Is(err, api.ErrCancelTimeout)`.

**`*api.FatalError`**: returned when RouterOS sends a `!fatal` response. The connection is closed by the router:

```go
var fe *api.FatalError
if errors.As(err, &fe) {
    fmt.Printf("Fatal: %s\n", fe.Message)
    // Connection is now closed, must reconnect
}
```

## Working with Replies

The `api` package returns structured `*api.Reply` objects:

```go
reply, err := client.Print(ctx, "/ip/address")
if err != nil {
    log.Fatal(err)
}

// reply.Re:   the data sentences ([]*proto.Sentence), one per item
// reply.Done: the final !done sentence (*proto.Sentence)

// Iterate over results
for _, re := range reply.Re {
    // Access properties by key
    address := re.Map["address"]
    iface := re.Map["interface"]
    id := re.Map[".id"]

    fmt.Printf("[%s] %s on %s\n", id, address, iface)
}

// Check if a property exists
if val, ok := reply.Re[0].Get("comment"); ok {
    fmt.Println("Comment:", val)
}

// Get return value from !done sentence (e.g., after Add)
if ret, ok := reply.Done.Get("ret"); ok {
    fmt.Println("Created ID:", ret)
}

// Check number of results
fmt.Printf("Found %d records\n", len(reply.Re))
```

## Methods Reference

| Method | Signature | Command Sent | Description |
|---|---|---|---|
| `Auth` | `Auth(ctx) (*Reply, error)` | `/system/resource/print` | Verify connection |
| `Print` | `Print(ctx, command, ...RequestOption) (*Reply, error)` | `{command}/print` | Retrieve records |
| `Add` | `Add(ctx, command, params, ...RequestOption) (*Reply, error)` | `{command}/add` | Create a new record |
| `Set` | `Set(ctx, command, params, ...RequestOption) (*Reply, error)` | `{command}/set` | Update a record |
| `Remove` | `Remove(ctx, command, id, ...RequestOption) (*Reply, error)` | `{command}/remove` | Delete a record |
| `Run` | `Run(ctx, command, params, ...RequestOption) (*Reply, error)` | `{command}` | Execute any command |
| `Listen` | `Listen(ctx, command, params, ...RequestOption) (*ListenReply, error)` | `{command}` + `.tag` | Stream replies until done or canceled |

**Request Options:**

| Option | Description |
|---|---|
| `WithProplist("a", "b")` | Limit returned properties |
| `WithQuery("?type=ether", "?#!")` | Stack-based query filtering |

## Authentication

`Dial` logs in with the name and password you pass. It handles both login
methods RouterOS uses:

- RouterOS 6.43 and later: the name and password are sent in the `/login`
  command. Over plain TCP the password is readable on the network, so use TLS
  (port 8729) where you can.
- Before 6.43: the router answers with a challenge and the client replies with
  an MD5 hash of the password and the challenge. The client detects this case
  itself.
