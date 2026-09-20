# InfoFlow Go SDK

An idiomatic Go client for InfoFlow APIs. It owns app-token acquisition and
refresh, request authentication, response-envelope decoding, and typed errors,
so application code talks to one `infoflow.NewClient` facade instead of the raw
HTTP protocol.

The current surface covers text messages to users and groups, file upload and
download, streaming-card sessions, bubble workflow cards, generic message
summary tasks, calendar and meeting APIs, and the additive T4 realtime runtime:
a shared event dispatcher, framework-neutral Webhook receive/registration, and
reconnecting WebSocket sessions.

## Requirements

- Go 1.25 or newer; the module declares `go 1.25` in `go.mod`.
- Reachability of `icode.baidu.com` for the module itself and of the internal
  Go proxy for third-party dependencies.

## Install and dependencies

The module is distributed as semver tags in the iCode repository. There is no
packaged artifact and no upload step: `go get` resolves the tagged source
directly. Configure the proxy and the private-module rule once:

```bash
# Configure the internal Go proxy and the private-module rule (once).
go env -w GOPROXY=https://goproxy.baidu-int.com
go env -w GOPRIVATE=*.baidu.com

# Install the current release.
go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@v0.1.0
```

Or declare the dependency in `go.mod` and let the toolchain resolve it:

```text
require icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk v0.1.0
```

```bash
go mod tidy
```

- `goproxy.baidu-int.com` proxies and caches third-party dependencies only.
  `icode.baidu.com` modules are resolved directly over iCode's Go meta
  protocol, which is what `GOPRIVATE` (and the equivalent `GONOPROXY`) keeps
  them off the proxy; the module itself needs no further configuration.
- Commit `go.mod` and `go.sum` so every build resolves one exact version and
  verifies its checksum.

## Version selection

`<module>` below is `icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk`.

| Channel | Version form | Install command | Notes |
|-|-|-|-|
| Release | `v0.1.0` | `go get <module>@v0.1.0` | Current release; `@latest` resolves to it |
| Beta | `v0.1.1-beta.1` | `go get <module>@v0.1.1-beta.1` | Must be pinned explicitly; while a release tag exists, `@latest` never selects a pre-release |

- Tags are immutable. A correction ships as a new version (`v0.1.1`, or a new
  `-beta.N`), never as a moved tag.
- The `v2` major version and later require a `/v2` suffix on the module path.
- Full channel rules: [docs/RELEASE.md](docs/RELEASE.md).

## Verify the installation

In a scratch module, construct the client and print the result:

```go
package main

import (
	"fmt"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
)

func main() {
	client, err := infoflow.NewClient(infoflow.Config{})
	fmt.Println(client == nil, err)
}
```

```bash
go mod init scratch
go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@v0.1.0
go run .
```

The module resolved and compiled if the program reports a configuration error
for the missing credential, for example
`invalid InfoFlow configuration for AppKey: must not be blank`. `NewClient`
validates configuration before any network call, so this check reaches no live
API.

## Quick start

```go
package main

import (
    "context"
    "log"

    infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
)

func main() {
    client, err := infoflow.NewClient(infoflow.Config{
        AppKey:    "your-app-key",
        AppSecret: "your-original-app-secret",
    })
    if err != nil {
        log.Fatal(err)
    }

    userResult, err := client.Bot.IM.Message.SendToUser(
        context.Background(),
        "zhangsan",
        "Hello!",
    )
    if err != nil {
        log.Fatal(err)
    }
    _ = userResult.MessageKey

    groupResult, err := client.Bot.IM.Message.SendToGroup(
        context.Background(),
        1671623,
        "Hello, Group!",
    )
    if err != nil {
        log.Fatal(err)
    }
    _ = groupResult.MessageID
}
```

The client accepts the original app secret. Authenticated HTTP paths hash it
only while building the token request, cache the resulting token, and send
`Authorization: Bearer-{token}` on authenticated API requests. WebSocket
Phase-1 endpoint allocation is the isolated protocol exception that sends the
raw app key/secret; its errors and diagnostics never expose them.

## Realtime events

`client.Bot.Events` is one transport-neutral dispatcher shared by receivers and
sessions created through `client.Bot.Webhook` and `client.Bot.WebSocket`. Register a
handler once and use it with either receive mode:

```go
import (
    "context"

    "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
)

err := client.Bot.Events.On("private.text", func(ctx context.Context, event events.Event) error {
    payload := event.Payload()       // defensive copy
    raw := event.RawPayload()        // defensive copy
    _, _ = payload, raw
    return nil
})
```

Normalized payload routes follow their domain hierarchy. Direct lifecycle
events invoke the exact route and then `*`; registering `*` therefore sees
both business and lifecycle events. Unknown protocol values remain available
to handlers, while opt-in diagnostic route/message fields use closed
`*.other` / `other` buckets.

Handlers run in registration order. `Once` removes a handler before its first
invocation, and `Off` accepts the original handler value. One handler failure
is reported through the configured safe error hook and does not prevent later
handlers from running. See [spec/realtime.md](spec/realtime.md) for the complete
route matrix.

### Webhook mode

Create a framework-neutral receiver and translate its stable response into
your HTTP framework's response type:

```go
import "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/webhook"

receiver, err := client.Bot.Webhook.NewReceiver(webhook.Options{
    CheckToken:     "your-check-token",
    EncodingAESKey: "your-aes-key",
})
if err != nil {
    return err
}

response := receiver.Handle(ctx, webhook.Request{
    Method:  request.Method,
    Query:   request.URL.Query(),
    Headers: request.Header.Clone(),
    Body:    rawRequestBody,
})
```

The body must be the exact bytes received before a framework parses it. The
receiver verifies challenge signatures, decrypts private/group callbacks,
deduplicates events, and dispatches accepted payloads. Its defaults are a
20 MiB body limit, five-minute challenge tolerance, and a five-minute/1000
entry dedupe window.

Registering Webhook delivery uses the Client's existing authenticated
transport and requires an absolute HTTPS URL:

```go
_, err = client.Bot.Webhook.Register(ctx, webhook.Registration{
    CallbackURL:    "https://example.test/infoflow/events",
    Token:          "your-check-token",
    EncodingAESKey: "your-aes-key",
})
```

Registration switches the platform callback configuration to Webhook mode; it
sends `receiveMsgState: 1` and deliberately omits `enWebSocket`.

For a one-time callback configuration update without creating a Webhook
receiver, use the robot facade. Only supplied fields are sent:

```go
_, err = client.Bot.Robot.UpdateCallbackURL(ctx, robot.CallbackUpdateRequest{
    CallbackURL:     "https://example.test/infoflow/events",
    Token:           "temporary-check-token",
    ReceiveMsgState: 1,
})
```

### WebSocket mode

`NewSession` validates configuration without network I/O. `Connect` performs
endpoint allocation and the WebSocket handshake:

```go
import infows "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"

session, err := client.Bot.WebSocket.NewSession(infows.SessionOptions{})
if err != nil {
    return err
}
if err := session.Connect(ctx); err != nil {
    return err
}
defer session.Disconnect(context.Background())

if err := session.SendData(ctx, map[string]any{"type": "example"}); err != nil {
    return err
}
```

A session exposes `disconnected`, `connecting`, `connected`, and
`reconnecting` through `State()`. It sends an immediate business ping, follows
the Phase-1 server heartbeat/reconnect policy, dispatches DATA events on the
shared dispatcher, and ACKs an event after callback submission is accepted;
ACK does not wait for handler completion. Queue rejection means no ACK.
Connection/transport failures also dispatch a secret-safe `error` lifecycle
event through `client.Bot.Events`.

`AutoAck` and `AutoRegister` default to true. They are pointers so an explicit
false remains distinguishable from an omitted value:

```go
disabled := false
session, err := client.Bot.WebSocket.NewSession(infows.SessionOptions{
    AutoAck:      &disabled,
    AutoRegister: &disabled,
})
```

The first successful connection schedules at most one automatic callback-mode
registration attempt for the lifetime of that Session. Registration failure
is observable but is not retried and does not disconnect the session.
Concurrent `Connect` calls coalesce onto one attempt. Passive loss and every
writer I/O failure enter one reconnect loop that allocates a fresh endpoint;
manual `Disconnect` cancels in-flight connect/reconnect work. A later explicit
`Connect` starts a new connection lifecycle.

`client.Bot.WebSocket.Register(ctx, token)` is the synchronous form of the same
mode switch. The token must be a securely generated 32-character lowercase
hex value. Use it with `AutoRegister: &disabled` when registration and later
callback restoration must have an explicit order, as in operational smoke or
migration tooling. Endpoint allocation and both callback registration modes
reject all HTTP redirects; sensitive POST bodies are never replayed to a
redirect target, and an injected HTTP client is not mutated.

## Configuration

`Config` defaults to:

- base URL `https://api.im.baidu.com/api/v1`
- connect timeout 10 seconds
- request timeout 30 seconds
- token refresh skew 60 seconds
- no automatic retries for L1 message sends

For Go-native optional durations, a zero duration means “not configured” and
selects the default; a negative duration is invalid. `BaseURL` overrides the
complete versioned base URL, which is useful with a local test server.

When `HTTPClient` is nil, the SDK creates a client whose dialer uses
`ConnectTimeout`. When an `HTTPClient` is injected, its transport, proxy, TLS,
and connection timeout remain the caller's responsibility. The SDK still
applies `RequestTimeout` as a per-request context deadline and never mutates
the injected client.

## Observability and proxy behavior

L1 remains silent by design. Realtime diagnostics are opt-in through
`Config.Realtime` and do not change L1 wire behavior:

```go
import "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"

client, err := infoflow.NewClient(infoflow.Config{
    AppKey:    "your-app-key",
    AppSecret: "your-original-app-secret",
    Realtime: infoflow.RealtimeConfig{
        Diagnostics: func(record events.Diagnostic) {
            // Forward the closed, redacted record to your logger/metrics system.
        },
        OnError: func(runtimeErr events.RuntimeError) {
            // Handle a safe category; no underlying payload-bearing error is exposed.
        },
    },
})
```

Observer calls can originate concurrently from endpoint, session writer,
callback, and Webhook paths. Implementations must therefore be concurrency
safe and return quickly. Observer and error-hook panics are isolated. Records
never contain credentials, tokens, Authorization values, endpoint URLs or
query strings, callback secrets, raw frames, decrypted payloads, message
content, headers, or underlying error strings.

Typed L1 errors remain the safe diagnostic surface. Their `Error()` strings
omit raw response bodies and sensitive request values. Raw response access is
explicit and copying. The SDK clones Go's default transport when it creates an
HTTP client, preserving language-default environment proxy selection; an
injected `HTTPClient` keeps the caller's proxy policy unchanged.

## Typed errors

Errors work with the standard `errors.As` API:

```go
var businessErr *infoflow.BusinessError
if errors.As(err, &businessErr) {
    fmt.Printf("platform code: %s\n", businessErr.Code)
}

var httpErr *infoflow.HTTPError
if errors.As(err, &httpErr) {
    fmt.Printf("HTTP status: %d\n", httpErr.StatusCode)
}
```

The exported L1 categories are `ConfigError`, `AuthError`, `HTTPError`,
`BusinessError`, and `MalformedResponseError`. Realtime lifecycle failures use
closed, secret-safe categories such as `websocket.SessionError` and
`websocket.EndpointError`.

## Real-service smoke

Real-service smoke is owned and executed by the control plane
(`open-api-spec`) through its unified smoke entry (`tools/run-smoke.sh`),
`smoke.env` credentials, and owner-approved targets. The SDK repository
contains no live-service smoke implementation; normal format, vet, test, and
race commands never perform live requests.

Realtime code and local conformance coverage are complete, but no live
realtime smoke has been run for this commit. Remote or release readiness
remains blocked until the coordinator verifies Webhook and then WebSocket
routes under the selected restoration policy.

## Current boundary

The L1 message surface remains the owner-approved `narrower_surface` relative
to the Node reference's full T2 send helpers. It accepts one string user
identifier and text payloads while retaining local validation, generated group
client message IDs, typed results, and defensive raw retention. Recipient
collection normalization, rich text, Markdown, images, replies, AT/CMD variants,
remain deferred.

Calendar and meeting APIs are implemented and no longer deferred.
`client.Bot.Calendar` (qyOpenApi) provides `CreateEvent`, `UpdateEvent`,
`DeleteEvent`, `GetEvent`, and `GetFreeBusy` over the
`/workflow/api/calendar/qyOpenApi/v1` routes; `client.Bot.Meeting` provides
`CallMeeting`, `BatchInvite`, `JoinGroup`, `FetchASR`, `FetchAIGC`,
`FetchAigcByEventId`, and `FetchLinkInfo`. A user-identity calendar/meeting
facade is available via `client.User.Calendar` / `client.User.Meeting`.
See `API_REFERENCE.md` for the full contract and the real-smoke sequence.

Group message reads normalize `app_msg` / `work_card` content into a typed
`im.WorkCardContent` exposing `cardId` and render transcript lines
(`MessageItem.WorkCardTextLine`, `[工作卡片 cardId=<cardId>]` with a Beijing-time
`[<time>] [msgId:<msgId>]` prefix and a `bot#<agentId>` label for robot
senders). Other message content shapes remain exposed as raw `json.RawMessage`.

File capabilities are no longer deferred. `client.Bot.IM.File` supports in-memory
multipart BOS `Upload` (fixed `https://infoflow-open-gateway.baidu.com` gateway),
temporary presigned `GetURL` (`GET /im/bos/getUrl`), chat-file download URLs
(`GetDownloadURLPrivate` / `GetDownloadURLGroup` on
`/open-file-service/file/get/download/url/*byFid`), and authenticated byte
`Download` using the `x-openapi-gateway-identity` app-token header. The
`StreamingCardSession` wrapper
(`client.Bot.IM.Message.NewStreamingCardSession`) adds create → append →
complete/fail lifecycle semantics over the raw streaming-card routes, and
`client.Bot.IM.Message.RenderBubbleWorkflowCard` renders bubble workflow cards
(`POST /robot/card/bubble-workflow-card/render`, B-bubble envelope) with the
typed `client.Bot.Events.OnInteractionSubmit` interaction-submit event.

T4 is additive and transport-neutral. It intentionally does not include an
HTTP framework adapter, generic arbitrary-route client, built-in logger, or
automatic callback-mode restoration. Applications own framework integration;
the coordinated smoke/release workflow owns restoration or an explicit
owner-approved final-mode waiver.

## Validate

Run all commands with `GOTOOLCHAIN=local` against both supported toolchains:

```bash
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
```

## Documentation map

| Topic | Document |
|-|-|
| Public API surface, request and result types | [docs/API_REFERENCE.md](docs/API_REFERENCE.md) |
| Release channel: tag releases, beta tags, consumer pinning | [docs/RELEASE.md](docs/RELEASE.md) |
| Local validation, toolchains, and test commands | [docs/TESTING.md](docs/TESTING.md) |
| Public behavior contract: wire mapping, authentication, errors, dependencies | [CONTRACT.md](CONTRACT.md) |
| Runtime structure, package ownership, and data flow | [ARCHITECTURE.md](ARCHITECTURE.md) |
| User-visible change history | [CHANGELOG.md](CHANGELOG.md) |
| Realtime route matrix | [spec/realtime.md](spec/realtime.md) |

## Contributing

Follow the repository's patch and quality checks before submitting changes.
For Go conventions, see the [Baidu Go coding guide](https://ku.baidu-int.com/d/AD4lVjdO8PfAC6).
