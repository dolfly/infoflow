# InfoFlow Go SDK

An idiomatic Go client for InfoFlow APIs. The current local-only build supports
app-token authentication, text messages to users and groups, and the additive
T4 realtime runtime: a shared event dispatcher, framework-neutral Webhook
receive/registration, and reconnecting WebSocket sessions. Bot async generic
message summary tasks are available through `client.Bot.MessageSummary`. Bot IM
additionally provides file upload / temporary URL / chat-file download through
`client.Bot.IM.File`, streaming-card sessions through
`client.Bot.IM.Message.NewStreamingCardSession`, and bubble workflow cards plus
the typed interaction-submit event through
`client.Bot.IM.Message.RenderBubbleWorkflowCard` / `client.Bot.Events.OnInteractionSubmit`.

The module is not published and this repository intentionally has no remote.
For local development, add this checkout to a `go.work` workspace. The future
canonical import path is:

```go
import infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
```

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

## Safe-online smoke adapters

The non-public L1 adapter is inert unless
`INFOFLOW_RUN_SAFE_ONLINE_SMOKE=1`. The realtime adapter is independently inert
unless `INFOFLOW_RUN_SAFE_ONLINE_REALTIME_SMOKE=1`. The coordinated runner
injects credentials and owner-approved targets at execution time. Neither
adapter prints or persists secrets, endpoint URLs, targets, raw frames,
decrypted payloads, message content, response payloads, or message IDs. Normal
format, vet, test, and race commands do not perform live requests.

Realtime code and local conformance coverage are complete, but no live
realtime smoke has been run for this commit. Remote or release readiness
remains blocked until the coordinator verifies Webhook and then WebSocket
routes under the selected restoration policy.

The coordinator invokes the adapter as `go run ./scripts/realtime_smoke` with
`INFOFLOW_REALTIME_SMOKE_MODE=webhook` first and `websocket` second. The
common-robot waiver additionally requires the exact
`INFOFLOW_REALTIME_SMOKE_FINAL_MODE=websocket` gate. Under that gate prior
restore URL/token/AES inputs are not required, the restore route is reported
`not_applicable` with `owner_waiver: final_websocket_mode`, and the platform
may remain in WebSocket callback mode after SDK disconnect. Missing restore
inputs never activate the waiver; without it, both modes retain the explicit
restoration path and require complete prior Webhook configuration. Webhook mode
always requires the owner-approved temporary callback configuration and
listener. The adapter reports only route IDs, categorical outcomes, waiver,
and redaction metadata.

WebSocket smoke always disables delayed automatic registration and performs
the mode switch as one synchronous route phase. It actively interrupts its
current transport to prove passive reconnect through a fresh endpoint/dial,
and counts only business DATA—not lifecycle wildcard events—as event evidence.
SIGINT/SIGTERM cleanup waits for registration to finish and disconnects the
session; Webhook cleanup stops its listener. The non-waiver path then restores
the prior Webhook configuration with an independent bounded context.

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

## Contributing

Follow the repository's patch and quality checks before submitting changes.
For Go conventions, see the [Baidu Go coding guide](https://ku.baidu-int.com/d/AD4lVjdO8PfAC6).
