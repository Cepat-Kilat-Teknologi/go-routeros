# Architecture

go-routeros is a Go client library for MikroTik RouterOS. It has two
independent packages, one per RouterOS interface:

| Package | Talks to | Transport | RouterOS |
|---|---|---|---|
| `rest` | REST API (`/rest/...`) | HTTP/HTTPS | v7 only |
| `api` | API Protocol | TCP/TLS, ports 8728/8729 | v6 and v7 |

The library code uses only the standard library. `testify` is used by the
tests only. Both packages use functional options, return typed errors and take
a `context.Context` on every call.

## Layout

```
go-routeros/
├── api/                  API Protocol client
│   ├── client.go         Client, Dial/DialContext, login, command methods, reader,
│   │                     reconnect, in-flight limit, /cancel watch
│   ├── listen.go         Listen and ListenReply (streaming commands)
│   ├── options.go        WithProplist, WithQuery
│   ├── reply.go          Reply
│   ├── errors.go         DeviceError (!trap), FatalError (!fatal), ErrCancelTimeout, ErrListenOverflow
│   ├── constant.go       Reply words, default ports
│   ├── doc.go            Package documentation
│   └── proto/            Wire format
│       ├── sentence.go   Sentence, Pair, ParseWord
│       ├── reader.go     Length-prefixed word decoding
│       └── writer.go     Length-prefixed word encoding
├── rest/                 REST API client
│   ├── client.go         Client, NewClient, command methods, Decode
│   ├── options.go        WithProplist, WithQuery, WithFilter
│   ├── request.go        HTTP request building and sending
│   ├── path.go           Command escaping and validation
│   ├── limit.go          Timeout and response size limits, ErrResponseTooLarge
│   ├── protocol.go       http/https selection, TLS fallback
│   ├── errors.go         APIError
│   └── constant.go       Constants
├── example/              Runnable programs (api/..., rest/...)
├── docs/                 User guides
└── assets/               Logo and social preview image
```

## `rest`

Each method maps to one HTTP request on `{scheme}://{host}/rest/{command}`:

| Method | HTTP | Options go to |
|---|---|---|
| `Print`, `Auth` | GET | URL query (`.proplist`, filters) |
| `Remove` | DELETE | none accepted |
| `Run` | POST | JSON body (`.proplist`, `.query`) |
| `Add` | PUT | none accepted; payload sent as is |
| `Set` | PATCH | none accepted; payload sent as is |

An option a method cannot apply is an error, as is a command containing `?`,
`#`, an invalid percent escape or a `..` segment (also encoded). Both are
returned before any request is sent. `escapeCommand` (`path.go`) escapes the
rest of the command and sends `*` literally, as do query values.

- The scheme comes from the host string: `https://` (in any case) means HTTPS,
  anything else means HTTP.
- A TLS handshake error is returned to the caller. Only with
  `WithHTTPFallback(true)` is the request sent again over plain HTTP
  (`sendRequest` in `request.go`).
- A non-2xx response becomes `*APIError` from RouterOS's JSON error body.
  `204 No Content` and an empty 2xx body return `nil, nil`.
- Requests time out after 90 seconds and response bodies are limited to 64 MiB
  (`limit.go`). Draining before close reads at most `maxDrain` bytes.
- Results are `interface{}` from `encoding/json`; `Decode` re-encodes them
  into a caller's struct.
- `NewClient` builds one `http.Client` that refuses redirects from https to
  http. It uses a transport shared by all clients with the same
  `InsecureSkipVerify` and connection limit (`WithMaxConnsPerHost`, 8 by
  default), cloned from `http.DefaultTransport` on first use. Its proxy
  setting applies to https requests only. A client given with
  `WithHTTPClient` is used as is.
- The client is safe for concurrent use.

## `api`

### Connecting

`DialContext` opens TCP or TLS, then logs in. It tries the post-6.43 login
(name and password in `/login`). If the router answers with a `ret`
challenge, it falls back to the pre-6.43 MD5 challenge-response.
`WithTimeout` bounds the dial and login only; after login, deadlines come from
each call's context.

### One connection, many commands

```
goroutine A ─┐                       ┌─> pending["1"] ─> A's Reply
goroutine B ─┼─ send (wsem) ─> conn ─┤
Listen      ─┘                       └─> pending["3"] ─> ListenReply queue ─> Chan()
                       readLoop reads every sentence and routes it by .tag
```

- Every command gets a new `.tag` and is stored in `session.pending` **before**
  it is written, so a fast reply cannot be lost.
- Writes are serialized by `wsem`, a one-slot channel. A channel is used
  instead of a mutex so that waiting for it can be canceled.
- One goroutine, `readLoop`, starts on the first command. It reads each
  sentence and gives it to the `pending` entry with the same tag: `!re` is
  collected, `!trap` is kept, and `!done` completes the command. Sentences
  for unknown tags (the rest of a canceled command, replies to `/cancel`) are
  dropped. `!empty` (RouterOS 7.18+) is ignored.

### Cancellation

When a caller's context ends while it waits, `execute` returns at once and
`cancelCommand` sends `/cancel =tag=...` in the background. The entry stays in
`pending` so `readLoop` can consume the remaining replies. If the reply is
already there when the context ends, `execute` returns the reply.

A sentence that is only partly written corrupts the stream. `send` therefore
writes nothing if the context has already ended, and a write that is running
when the context ends gets one more second. If it still has not finished, the
connection is closed.

### Listen

`Listen` registers a `ListenReply` instead of a plain request. `readLoop`
appends `!re` sentences to its queue, and a `forward` goroutine moves them to
the channel returned by `Chan()`. A slow receiver therefore never blocks
`readLoop`. The queue is limited by `WithListenBuffer` (default 10000). A
`!re` that finds it full marks the stream `overflowed`, is discarded, and starts
a goroutine that writes `/cancel`; `Err` then matches `ErrListenOverflow`.
`Cancel` drops the replies nobody has received and, if the command
is still running, sends `/cancel`. The write does not stop when the caller's
context does; it has its own five second limit. The `interrupted` trap that
follows is not reported as an error.

### Failure

A `Client` holds its current connection in a `session`, which owns the
socket, `pending`, the tag counter and `readLoop`. `fail` and `shutdown`
record the first cause in `session.err`: `net.ErrClosed` after `Close`, a
write error, a read error, or `*FatalError` after `!fatal`. Every waiting
command and stream on that session ends with the error, wrapped unless it is
a `*FatalError`.

Without `WithReconnect`, later calls fail at once and callers dial a new
client. With it, `Client.currentSession` dials and logs in again on the next command
or `Listen`, while concurrent callers wait for the same attempt. Commands
that were running on the lost session are never resent. A failed attempt
starts a back-off of one second, doubling to 30 seconds, during which calls
return the last dial error without dialing. `Close` sets `Client.closed`,
which stops reconnecting.

A router can also go quiet without closing the socket; RouterOS 6 does this
when a connection is flooded with commands. Two options deal with it:

- `WithMaxInFlight` gives the `Client` a buffered channel, `inflight`. `execute`
  puts a token in it before touching the session and stores the channel in
  `request.slot`. `request.finish` takes the token back when the command
  is over for the router: on `!done`, in `shutdown`, or when the command was
  never sent. A caller that stops waiting does not free the slot. `Listen`
  takes no slot.
- `WithCancelTimeout` sets `session.cancelTimeout`. `session.sendCancel`
  registers each `/cancel` under its own tag, and `watchCancel` calls
  `fail(ErrCancelTimeout)` if no answer arrives in time. That turns a quiet
  router into a lost session, which `WithReconnect` then replaces.

### Wire format (`api/proto`)

A sentence is a list of words followed by an empty word. Each word is
prefixed by its length in 1 to 5 bytes. `Reader` and `Writer` handle this
encoding; `Sentence` keeps the reply word (`!re`, `!done`, ...), the `.tag`,
the attribute list and a map for lookups.

## Conventions

- Tests run against in-process mock servers; coverage must stay at 90% or more.
- `golangci-lint` v2 with `.golangci.yml`; `make check` runs vet, lint and
  tests.
- Conventional Commits in English, e.g. `feat(api): ...`, `docs: ...`.
- No servers, config files or environment variables of its own: this is a library.
  `rest` follows `HTTPS_PROXY` and `NO_PROXY` for `https://` hosts.
