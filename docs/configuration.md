# Go SDK 配置参考

本文只描述当前公开配置事实，不改变默认值、重试策略或运行时行为。内部环境专用地址不写入本文。

## 1. 配置优先级

统一顺序是 **显式配置 > 环境变量 > 默认值**。SDK 只读取本文列出的三个环境变量；应用凭据和用户 token 必须由调用方显式传入。

| 入口 | 显式配置 | 环境变量 | 默认值 |
|-|-|-|-|
| OpenAPI base | `Config.BaseURL` | 无 | `infoflow.DefaultBaseURL` |
| 动态卡 base | 内部 transport 配置，aggregate Client 不暴露字段 | `INFOFLOW_DYNAMIC_CARD_BASE_URL` | 平台线上默认值 |
| WebSocket Phase 1 gateway | `websocket.SessionOptions.Gateway` | `INFOFLOW_WS_GATEWAY` | `infoflow-open-gateway.baidu.com` |
| WebSocket Phase 2 connect domain | `websocket.SessionOptions.ConnectDomain` | `INFOFLOW_WS_CONNECT_DOMAIN` | 不替换 Phase 2 域名 |

时间字段使用 Go 零值表示采用默认值，负数会在本地校验时失败：

- `Config.ConnectTimeout == 0`：10 秒。
- `Config.RequestTimeout == 0`：30 秒。
- `Config.TokenRefreshSkew == 0`：60 秒。

## 2. 客户端配置

### 2.1 `infoflow.Config`

| 字段 | 类型 | 必填 | 默认值 | 说明 |
|-|-|-|-|-|
| `AppKey` | `string` | 是 | 无 | 应用 app key；空白会在 `NewClient` 本地返回 `ConfigError`。 |
| `AppSecret` | `string` | 是 | 无 | 应用 app secret；只用于获取 app token，禁止写入日志。 |
| `BaseURL` | `string` | 否 | `infoflow.DefaultBaseURL` | OpenAPI base；必须是绝对 HTTP(S) URL，不能带 user info、query 或 fragment。显式设置后，Bot 日历/会议应用 profile 也会使用该值。 |
| `AccessChannel` | `string` | 否 | `go_sdk` | 写入 `X-OP-ACCESS-CHANNEL`；显式值规范化为 `{prefix}_go_sdk`。 |
| `ConnectTimeout` | `time.Duration` | 否 | `10s` | SDK 自建 transport 的连接超时；负数非法。 |
| `RequestTimeout` | `time.Duration` | 否 | `30s` | 每个 SDK 请求的 deadline；注入 `HTTPClient` 时仍生效。 |
| `TokenRefreshSkew` | `time.Duration` | 否 | `60s` | app token 提前刷新窗口；负数非法。 |
| `HTTPClient` | `*http.Client` | 否 | `nil` | 非空时连接、代理、TLS 由调用方负责。 |
| `Realtime` | `infoflow.RealtimeConfig` | 否 | 零值 | 实时事件诊断与错误回调。 |
| `User` | `user.Config` | 否 | 零值 | 用户身份 token 与可选 profile base。 |

### 2.2 `user.Config`

| 字段 | 类型 | 必填 | 说明 |
|-|-|-|-|
| `Robot2CToken` | `string` | 视能力 | Robot2C 路由优先使用。 |
| `UGateToken` | `string` | 视能力 | Robot2C 路由的回退 token；UGate 路由唯一使用的 token。 |
| `Robot2CBaseURL` | `string` | 否 | 留空使用 `user.DefaultRobot2CBaseURL`。 |
| `CalendarBaseURL` | `string` | 否 | 日历能力 base；留空使用 `user.DefaultUserCalendarBaseURL`。字段名与默认路径并非按名称一一对应，应按用途配置。 |
| `MeetingBaseURL` | `string` | 否 | 会议/Hub base；留空使用 `user.DefaultUserMeetingBaseURL`。字段名与默认路径并非按名称一一对应，应按用途配置。 |

Robot2C 路由有 `Robot2CToken` 时先使用它，否则回退到 `UGateToken`；UGate 路由只接受 `UGateToken`。

### 2.3 `infoflow.RealtimeConfig`

| 字段 | 类型 | 说明 |
|-|-|-|
| `Observer` | `events.Observer` | 接收结构化 runtime diagnostic。 |
| `Diagnostics` | `events.DiagnosticHandler` | diagnostic handler，可与 `Observer` 同时设置。 |
| `OnError` | `events.ErrorHandler` | 异步 runtime 错误回调。 |

### 2.4 `websocket.SessionOptions`

`NewSession` 只校验并组装会话，`Connect` 才执行两阶段连接。

| 字段 | 默认值 | 说明 |
|-|-|-|
| `Gateway` | `infoflow-open-gateway.baidu.com` | Phase 1 端点分配网关；只接受 `domain` 或 `domain:port`，不带 scheme。 |
| `ConnectDomain` | 空 | Phase 2 连接域名替换；只接受 `domain` 或 `domain:port`。 |
| `EndpointTimeout` | `30s` | Phase 1 超时。 |
| `ConnectTimeout` | `30s` | Phase 2 超时。 |
| `WriteTimeout` | `10s` | 写帧超时。 |
| `ReconnectInterval` | `120s` | 重连间隔。 |
| `HeartbeatInterval` | `120s` | 心跳间隔。 |
| `MaxReconnectAttempts` | `-1` | 负一表示不设上限；小于负一非法。 |
| `AutoAck` | `true` | 是否自动 ACK。 |
| `AutoRegister` | `true` | 是否自动切换平台回调模式。 |
| `AutoRegisterDelay` | `1s` | 首次连接后的注册延迟。 |
| `XSource` | `go_sdk` | 握手 `X-Source`；显式值规范化为 `{prefix}_go_sdk`。 |
| `HTTPClient` | Client 的 `HTTPClient` | 端点分配和拨号使用的 HTTP client。 |
| `Queues` | 每类 `64` | 控制、接收、发送、回调、写入队列容量；0 使用默认值，负数非法。 |

### 2.5 `webhook.Options`

| 字段 | 默认值 | 说明 |
|-|-|-|
| `CheckToken` | 空 | 回调校验 token；为空时不校验 token。 |
| `EncodingAESKey` | 空 | 43 字符回调 AES key；加密回调必须配置。 |
| `TimestampTolerance` | `5m` | 时间戳容忍窗口；负数非法。 |
| `MaxBodySize` | `20 MiB` | 原始请求体上限；超限返回 413。 |
| `DedupeTTL` | `5m` | 去重记录保留时间。 |
| `DedupeCapacity` | `1000` | 去重记录容量。 |
| `Executor` | 同步执行 | 返回 `false` 时 receiver 返回 503。 |

## 3. 凭据、超时与重试

- 机器人 app 身份和真实用户身份使用不同 token，不要混用。
- SDK 自动获取、缓存并提前 60 秒刷新 app token；用户 token 生命周期由调用方负责。
- SDK 不自动重试非幂等消息发送、动态卡发送/更新/ack。动态卡流式生命周期只处理契约允许的限流恢复。
- WebSocket 重连由 session 状态机负责，不是 HTTP 请求重试。
- 凭据、回调密钥、一次性 WebSocket URL 和消息正文不得写入日志、commit 或工单。

## 4. 代理与 TLS

SDK 没有 public proxy 字段。未注入 `HTTPClient` 时，SDK 克隆 `http.DefaultTransport`，由 Go 标准库解释 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`、`SSL_CERT_FILE` 和 `SSL_CERT_DIR`。注入 `HTTPClient` 后，连接池、代理、TLS 和 CA 均由调用方负责；SDK 仍施加 `RequestTimeout`。

```go
transport := http.DefaultTransport.(*http.Transport).Clone()
transport.Proxy = http.ProxyURL(proxyURL)
transport.TLSClientConfig = &tls.Config{RootCAs: rootCAs}

client, err := infoflow.NewClient(infoflow.Config{
	AppKey:     os.Getenv("INFOFLOW_APP_KEY"),
	AppSecret:  os.Getenv("INFOFLOW_APP_SECRET"),
	HTTPClient: &http.Client{Transport: transport},
})
```

## 5. WebSocket 两阶段

1. Phase 1 使用 app key/secret 请求 `https://<Gateway>/open/ws/endpoint`，获得一次性 URL 和服务端策略。
2. Phase 2 连接一次性 URL；设置 `ConnectDomain` 时只替换连接域名，用于代理、专线或自建网关。

`Gateway` 决定去哪里申请端点，`ConnectDomain` 决定长连接实际连接哪个域名。两者都只接受域名或 `domain:port`，带 scheme、路径或 query 会本地报错。

## 6. 环境变量归属

SDK 运行时只读取：

| 变量 | 用途 |
|-|-|
| `INFOFLOW_DYNAMIC_CARD_BASE_URL` | 动态卡 base 覆盖。 |
| `INFOFLOW_WS_GATEWAY` | WebSocket Phase 1 gateway 覆盖。 |
| `INFOFLOW_WS_CONNECT_DOMAIN` | WebSocket Phase 2 连接域名覆盖。 |

以下变量不会被 SDK 自动读取：`INFOFLOW_BASE_URL`、`INFOFLOW_ACCESS_CHANNEL`、`INFOFLOW_ROBOT2C_BASE_URL`。示例程序可以读取 `INFOFLOW_APP_KEY`、`INFOFLOW_APP_SECRET`、`INFOFLOW_GROUP_ID`、`INFOFLOW_WEBHOOK_*` 等变量，但必须显式传给 SDK 配置。

## 7. 安全自检顺序

1. 用 `NewClient` 完成本地配置校验；该调用不会发起网络请求。
2. 先调用只读接口，例如 `client.Bot.IM.Message.ListGroupMessages`。
3. 只读调用成功后再执行发送、撤回、创建资源等写操作。
4. 写操作使用可丢弃的测试资源，并由业务层准备幂等键或人工确认。

## 8. 排障

| 现象 | 优先检查 |
|-|-|
| `AppKey` / `AppSecret: must not be blank` | 凭据是否已显式传入 Config。 |
| 连接超时或 DNS 失败 | 当前网络是否能访问配置的 OpenAPI base。 |
| 401 或 token 获取失败 | app key/secret、应用权限、出口网络和代理；不要打印 secret。 |
| 动态卡仍访问默认域名 | 动态卡不读取 `Config.BaseURL`，检查 `INFOFLOW_DYNAMIC_CARD_BASE_URL`。 |
| WebSocket 握手失败 | `Gateway` / `ConnectDomain` 是否误写了 scheme、路径或 query。 |
| WebSocket 已连接但收不到事件 | `Connect` 后自动注册是否成功，以及事件名是否匹配。 |
| WebSocket 代理失败 | 是否通过 `SessionOptions.HTTPClient` 注入代理 transport。 |
| TLS unknown authority | 未注入 client 时设置系统 CA 环境变量；注入后配置 `RootCAs`。 |
| Webhook 400 unsupported content type | 是否把框架解析前的原始 body 和 header 交给 receiver。 |
| Webhook 验签失败 | `CheckToken` / `EncodingAESKey` 是否与平台一致，AES key 是否为 43 字符。 |
| 日历/会议请求域名不符合预期 | 按能力用途配置 `CalendarBaseURL` / `MeetingBaseURL`，不要按字段名猜。 |
| 写操作超时后重复执行 | SDK 不自动重试；业务层先确认第一次请求结果。 |