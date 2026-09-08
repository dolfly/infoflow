# Changelog

## Unreleased

- Add `client.Bot.MessageSummary` async generic message summary tasks:
  `CreateTask` (`POST /im/messageSummaryTasks`) and `GetTask`
  (`GET /im/messageSummaryTasks?taskId=...`) with the documented `Bearer-`
  auth headers and envelope-C (bizCode) parsing, typed error propagation, and
  local input validation. `UgateToken` is a required user identity for both
  POST and GET (real-service verified: the server does not validate `X-OP-*`
  headers and returns 50013/52002 when `Ugate-Token` is missing). The legacy
  `CorpID` / `AgentID` / `AuthUser` fields are optional and deprecated: they are
  only emitted as `X-OP-*` headers when explicitly provided and are not sent by
  default. No new dependencies.

- Refactored the no-installed-user SDK surface into real `bot/**`, `user/**`,
  and `userauthorization` packages. Removed prior root capability type paths
  and SDK-owned `personal` terminology without compatibility aliases. Service
  routes, payload keys, authentication, envelopes, and runtime behavior are
  unchanged.

- Bootstrap the independent Go module and repository documentation.
- Add an app-token-aware `Client` with concurrency-safe token caching.
- Add text sends to users and groups through `client.Bot.IM.Message`.
- Add robot IM message variants, reads, recall/pin/emoji/voice management,
  group interaction sends, and raw streaming-card wrappers through
  `client.Bot.IM.Message`; unsupported single-chat file sends are rejected.
- Add typed errors, defensive raw response accessors, and Go 1.25/1.26
  validation while preserving one-attempt L1 behavior.
- Add the shared `client.Bot.Events` dispatcher with ordered message, group-system,
  trigger, and event-namespace routing plus safe once/off/error handling.
- Add framework-neutral Webhook challenge/decryption/dedupe/dispatch and
  authenticated HTTPS callback registration through `client.Bot.Webhook`.
- Add generated protobuf Frame bindings and reconnecting, bounded-queue
  WebSocket sessions through `client.Bot.WebSocket`, including heartbeat, ACK,
  one-shot automatic callback-mode registration, and generation isolation.
- Add opt-in, closed-schema realtime diagnostics and safe error callbacks with
  credential, endpoint, callback-secret, frame, and payload redaction.
- Add synchronous WebSocket callback-mode registration for ordered operational
  restoration and reject every 3xx for endpoint/callback sensitive POSTs.
- Pin the only approved runtime dependencies: `github.com/coder/websocket`
  v1.8.15 and `google.golang.org/protobuf` v1.36.11.

The T4 implementation and local conformance matrix are complete. Real-service
WebSocket/Webhook smoke has not run, so this local-only build is not remote or
release ready.
