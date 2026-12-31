# 实时能力（Events / Webhook / WebSocket）

本文是 infoflow fork 相对官方 InfoFlow OpenAPI SDK 的 **fix-only 独有功能**专门文档，
覆盖事件接收（Webhook / WebSocket）、事件路由与内容分发、protobuf Frame 编解码、心跳 /
重连 / ACK 机制，以及若干与官方文档不一致的独有行为。官方没有这些能力的等价文档，本文
就是本仓库对这些行为的唯一说明。

阅读顺序建议：先按[快速开始](#quickstart)跑通一种接收模式，再按需读
[事件路由](#routing)、[Webhook 接收](#webhook)或
[WebSocket 接收](#websocket)，出问题时看[排障](#troubleshooting)。

## 快速开始 {#quickstart}

事件接收统一通过 `client.Bot.Events` 注册 handler，Webhook 与 WebSocket 两种模式共用同一
个 dispatcher。handler 签名为 `func(context.Context, events.Event) error`；`Event` 只暴露
分类字段，正文走 `Payload()` / `RawPayload()` 防御性拷贝，不能直接读结构体内部字段。

```go
handler := func(ctx context.Context, event events.Event) error {
    log.Println(event.Type, event.MessageType) // 只打印分类字段
    return nil
}
if err := client.Bot.Events.On("private.text", handler); err != nil {
    log.Fatal(err)
}
```

### 方式一：WebSocket（无公网回调地址）

```go
session, err := client.Bot.WebSocket.NewSession(websocket.SessionOptions{})
if err != nil {
    log.Fatal(err)
}
if err := session.Connect(ctx); err != nil {
    log.Fatal(err)
}
defer session.Disconnect(context.Background())

// 自动注册默认开启，但仍建议等注册结果确认平台已切到 WebSocket 模式。
if err := session.WaitRegistration(ctx); err != nil {
    log.Fatal(err)
}
```

### 方式二：Webhook（已有 HTTP 服务）

```go
receiver, err := client.Bot.Webhook.NewReceiver(webhook.Options{
    CheckToken:     "your-check-token",
    EncodingAESKey: "your-43-char-aes-key",
})
if err != nil {
    log.Fatal(err)
}

// 在 HTTP handler 里，把框架解析前的原始字节交给 receiver：
// resp := receiver.Handle(r.Context(), webhook.Request{
//     Method:  r.Method,
//     Query:   r.URL.Query(),
//     Headers: r.Header,
//     Body:    rawBody, // 必须是网络收到的完整原始字节
// })
// 再按 resp.Status / resp.Body 写回 HTTP 响应。
```

两种模式的构造（`NewSession` / `NewReceiver`）都只做本地校验，不发起网络请求；真正联网
发生在 `Connect`（WebSocket）与 `Handle`（Webhook）。

## 事件路由与内容分发 {#routing}

### 双身份澄清

infoflow 面向 bot / user 双身份，但 **事件接收是 bot 身份能力**：`client.Bot.Events`、
`client.Bot.Webhook`、`client.Bot.WebSocket` 都挂在 bot 一侧。`client.User`（用户身份）只
提供请求式能力（IM / 日历 / 会议），**不接收任何事件推送**。需要接收如流事件的场景请用
bot 身份，不要尝试在 user 身份上注册事件 handler。

### 路由矩阵

dispatcher 对协议开放的 payload 做归一化分类，按固定顺序匹配路由（归一化小写；群系统
事件去掉前导 `GROUP_`）。下表是规范路由顺序：

| 输入类别 | 匹配路由（按顺序） |
|-|-|
| 单聊消息，类型 `t` | `private.t` → `t` → `private.*` → `*` |
| 群消息，类型 `t` | `group.t` → `t` → `group.*` → `*` |
| 单聊 / 群消息，类型存在但为空 | 群 `group.*` / 单聊 `private.*` → `*` |
| 单聊消息，类型缺失 | 不分发 |
| 群系统事件 `E` | `group.event.e` → `group.event.*` → `*` |
| trigger 类型 `T` | `trigger.t` → `trigger.*` → `*` |
| auth / interaction / summary / 其它事件命名空间 `E` | `event.e` → `event.*` → `*` |
| 直发 / 生命周期路由 `R` | `R` → `*`（`R == "*"` 时只调一次 `*`） |

已支持的归一化消息类型：单聊 `text` / `image` / `file` / `richtext` / `markdown` /
`voice`；群 `text` / `image` / `file` / `richtext` / `markdown` / `mixed` / `voice`；群
生命周期 / 菜单 / 表情事件；auth 成功 / 拒绝；interaction submit；消息摘要；trigger 大小写
变体。

- `On` 按注册顺序持续监听；`Once` 首次调用前移除；`Off` 按原 handler 函数值移除。注册与
  分发并发安全，handler 在 registry 锁外执行，单个 handler 报错不阻断后续 handler。
- 校验挑战流量（Webhook 的 echostr）是验签流量，**不会被分发**。
- 生命周期路由由 WebSocket 会话直发：`connected`、`disconnected`、`error`、`response`、
  `heartbeat`。

### 类型化 handler

除通用 `On` 外，dispatcher 为高频事件提供类型化入口，返回幂等清理函数：

- `OnSummary(route, options, handler)`：把摘要事件归一化为 `SummaryEventResult`；默认
  不保留原始 payload（`IncludeRaw: true` 才保留）。
- `OnInteractionSubmit(handler)`：为 `event.interaction_submit` 安装 handler，接收
  `InteractionSubmitEvent`。
- `OnCardEvent(handler)`：为 `event.interactive_msg_card_event` 安装 handler，接收
  `dynamiccard.CardEvent`；卡片交互事件在 Webhook 与 WebSocket 两种模式下都能收到。

动态卡事件的发送 / 更新 / 回执见 [AI 动态卡](dynamic-card.md)。

## Webhook 接收 {#webhook}

`receiver.Handle` 接收框架无关的 `webhook.Request`（method / query / headers / 原始 body
字节），返回 `Response{Status, Body}`，由框架适配器写回。SDK 不依赖任何 HTTP 框架。

### 验签（challenge）

对表单 challenge 流量，期望签名是 `rn + timestamp + checkToken` 的**小写** MD5；表单值
优先于 query 值；时间戳秒 / 毫秒均可，落在配置容忍窗口内（默认 5 分钟）；比较用
timing-safe 方式。缺 token、时间戳无效 / 过期、签名不符返回 403。

### 加密回调

私聊表单回调读 `messageJson.Encrypt`，URL-safe Base64 解码后 AES-128/192/256-ECB 解密、
去 PKCS#7 padding，再解析 JSON，失败回退 XML；群 `text/plain` 回调走等价加密 JSON 路径。
密钥、密文、padding、payload 非法都返回稳定响应，不暴露内容。

### 去重与背压

- 去重键优先用协议消息 ID，否则用稳定回退键。命中重复返回 `200 success` 且不重复分发。
- 默认去重 TTL 5 分钟、容量 1000；卡片事件用 `card_id:EventId` 去重 10 分钟。
- handler 失败被隔离，已接受的回调仍返回 `200 success`。
- 自定义 `Executor` 返回 `false`（拒绝受理）时返回 `503 dispatch unavailable`，且不消耗
  去重键，让平台重试。

### 注册

`client.Bot.Webhook.Register(ctx, registration)` 校验非 HTTPS 回调 URL 后才发 I/O，复用
Client 的 token 与鉴权 transport，调 `POST /imRobot/updateReCallUrl`，body 为
`{"recallUrl","token","encodingAesKey","receiveMsgState":1}`，并带
`X-OP-ACCESS-CHANNEL: go_sdk`。注册会把平台回调切到 Webhook 模式；是否切回由应用 / 协调方
负责，SDK 不自动恢复。

### 响应码

| 状态 + body | 含义 |
|-|-|
| `200 success` | 验签通过、正常分发、命中去重；卡片事件受理后（业务 handler 之前）也返回 |
| `400 unsupported content type` | Content-Type 不是 `application/x-www-form-urlencoded` 或 `text/plain` |
| `400 invalid form body` / `invalid messageJson` / `invalid message` | 表单 / `messageJson` / XML 信封解析失败 |
| `400 missing Encrypt field` | `messageJson` / `message` 信封缺 `Encrypt` 字段 |
| `400 missing echostr, messageJson or message` | 表单三者均缺失 |
| `400 empty content` | `Encrypt` 为空，或群 `text/plain` body 为空 |
| `403 Invalid signature` | challenge 验签失败：缺 token、时间戳无效 / 过期或签名不符 |
| `413 payload too large` | 原始 body 超过默认 20 MiB |
| `500 internal error` | 传入空 ctx（框架适配层用法错误） |
| `500 encodingAESKey not configured` | 未配置 AES key |
| `500 decryption failed` | AES key / 密文非法、解密 / padding / UTF-8 失败 |
| `500 failed to parse message` | 解密后明文 JSON 与 XML 均解析失败 |
| `503 dispatch unavailable` | 自定义 executor 拒绝受理或去重准入不可用，平台可重试 |

## WebSocket 接收 {#websocket}

WebSocket 会话是带重连的长连接；`NewSession` 只组装并启动内部状态机、回调执行器与单一写
goroutine，`Connect` 才执行两阶段连接。

### 两阶段

1. **Phase 1 端点分配**：`POST https://{gateway}/open/ws/endpoint`，body 携带原始
   `app_key` / `app_secret`（该隔离路由要求原始 secret，是唯一例外）。成功要求 HTTP 200、
   显式 `code == 0`、`data.url` 非空。gateway 优先级为 `SessionOptions.Gateway` →
   `INFOFLOW_WS_GATEWAY` → `infoflow-open-gateway.baidu.com`。
2. **Phase 2 连接**：拨 `data.url`（ws / wss），可选只替换 host（`ConnectDomain` /
   `INFOFLOW_WS_CONNECT_DOMAIN`），带 `X-Source`（默认 `go_sdk`，显式值规范化为
   `{prefix}_go_sdk`），关闭压缩，提取 `connection_id`。

Phase-1 可选 `client_config` 是**唯一**的服务端策略输入，秒数转为 Go duration：
`reconnect_count`（`-1` 无限）、`reconnect_interval`、`reconnect_nonce`（最大抖动）、
`ping_interval`。端点分配的 URL 是一次性凭据，**不得持久化或打印**；分配器对 3xx 一律
拒绝且不重放敏感 POST。

### protobuf Frame

协议帧由 `proto/frame.proto` 定义，生成的 binding 已检入仓库（`bot/websocket/framepb`），
不允许手写 wire 字节：

```proto
message Header { string key = 1; string value = 2; }
message Frame {
  uint64 seq_id = 1;
  string log_id = 2;
  int32  service = 3;
  int32  method = 4;
  repeated Header headers = 5;
  bytes  payload = 6;
}
```

- `Method` 取值：`CONTROL=0`、`DATA=1`、`REQUEST=2`、`RESPONSE=3`。
- `EncodeFrame` 确定性序列化；`DecodeFrame` 解码时保留 protobuf 未知字段（protocol-open）。
- `EncodePayload` / `DecodePayload` 编解码开放 JSON，解码时大整数保留为 `json.Number`。
- 公开值经防御性拷贝（`CloneFrame` / `Event.Payload()`）。
- 应用侧用 `SendFrame`（protobuf frame，会拷贝）或 `SendData`（JSON 编码为 DATA frame，
  `nil` 编码为 `{}`）发送；两者都必须已连接。

### 心跳

- 打开后立即发一次业务 ping，并调度下一次。默认间隔 120 秒，可被 Phase-1
  `ping_interval` 覆盖。
- ping 是 `CONTROL` frame，header `type=ping`，payload `{}`。
- 对端 `CONTROL` pong 分发为生命周期路由 `heartbeat`，**不改动会话策略**。

### 重连

被动关闭、传输错误、接收溢出 / 失败、心跳失败、以及任何实际写入 I/O 失败都会进入**至多
一个**重连循环；每次尝试递增 generation 并分配一个全新的一次性端点，旧 generation 事件
不能影响新状态，迟到的旧 transport 会被关闭。

- 本地默认：间隔 120 秒 + 0 抖动 + 无限次；可被 Phase-1 `reconnect_count` /
  `reconnect_interval` / `reconnect_nonce` 覆盖，抖动 clamp 到 `[0, nonce]`，可注入以做
  确定性测试。
- 会话状态：`disconnected` → `connecting` → `connected`，失败进入 `reconnecting`；
  手动 `Disconnect` 取消心跳 / 注册 / 重连定时器与在途尝试、关闭当前 transport、作废
  generation 并阻止重连；之后显式 `Connect` 重新开始连接并恢复自动重连。

### ACK

收到 DATA 帧时先预留回调容量，受理成功才具备 ACK 资格；受理被拒（回调队列满）则**不
ACK**。受理成功后，`AutoAck`（默认 true）会在 handler 完成前**立即**排队 ACK，不等待
handler 返回。ACK 是 DATA frame，header `type=event_ack`，payload 为
`{"ackSeqId":<入站 seq_id>,"code":0,"message":"ok"}`，`log_id` 拷贝入站值，`seq_id` 使用
新的出站序号。断开或显式关闭 `AutoAck` 的会话不 ACK。

### 自动注册

`AutoRegister` 默认开启：首次连接成功后延迟（默认 1 秒）提交一次注册，随机 32 位小写十六
进制 token，body 为 `{"enWebSocket":1,"receiveMsgState":1,"token":"<32 位小写 hex>"}`。
整个 Session 最多提交一次（含重连与后续显式 `Connect`），失败可观测但不重试、不断连。
需要先恢复旧回调模式再注册时，关闭 `AutoRegister`，显式调用
`client.Bot.WebSocket.Register(ctx, token)` 同步完成注册再开始恢复。

`AutoAck` 与 `AutoRegister` 都是指针布尔：nil 表示默认 true，指向 false 保持 false。

## 安全与边界

- 凭据、app/access token、Authorization、端点 URL / query、回调 token / AES key、header、
  请求 / 响应 body、原始帧、解密 payload、消息内容、目标、底层 error 字符串都**不进入**
  诊断记录或错误回调。
- L1 调用不产生任何日志 / 遥测；实时诊断（`Config.Realtime` 的 Observer / Diagnostics /
  OnError）是 opt-in、结构化、闭合 schema、已脱敏的，无默认输出。
- `OnError` / Observer 可能并发调用，实现需并发安全、快速返回；SDK 会隔离回调 panic。
- 非幂等消息发送、动态卡发送 / 更新 / ACK 都不自动重试；WebSocket 重连是会话状态机的
  长连接重连，与 HTTP 请求重试无关。

## 排障 {#troubleshooting}

| 现象 | 优先检查 |
|-|-|
| 注册了 handler 收不到事件 | 事件名是否匹配路由矩阵；Webhook 是否把原始 body 交给 `Handle`；WebSocket 是否 `Connect` 且 `WaitRegistration` 成功 |
| WebSocket 握手失败 | `Gateway` / `ConnectDomain` 是否误带 scheme / 路径 / query；二者只接受 `domain` 或 `domain:port` |
| WebSocket 连上但无事件 | 自动注册是否成功；事件名是否匹配；代理 / 自定义 CA 是否经 `SessionOptions.HTTPClient` 注入 |
| 端点分配失败 | `EndpointError.Category`（`http` / `timeout` / `http_status` / `business` / `missing_url` / `malformed_*`）；核对 app key/secret 与 gateway |
| Webhook 返回 400 / 403 | 400 按响应 body 定位（见「响应码」表）；403 是 challenge 验签失败，核对 `CheckToken` 与时间戳窗口 |
| Webhook 返回 413 | 原始 body 超过默认 20 MiB，调 `MaxBodySize` 或检查回调内容 |
| Webhook 返回 503 | 自定义 executor 拒绝受理；平台会重试，业务侧按背压处理 |
| 会话卡在 `reconnecting` | 属正常重连；`Disconnect` 后手动 `Connect` 恢复；观察 `error` 生命周期路由的闭合 category |
| 消息发送超时后想重试 | 不要直接重试非幂等发送，先确认第一次是否已生效 |

相关配置默认值（gateway、两阶段、队列容量、心跳 / 重连间隔、webhook 验签 / 去重阈值）见
[配置参考](configuration.md)。API 级的逐方法说明见 [API 参考](API_REFERENCE.md)「Bot
Events / Bot Webhook / Bot WebSocket」。行为契约见仓库根目录 `CONTRACT.md`，运行时结构见
`ARCHITECTURE.md`，实时事件矩阵见 `spec/realtime.md`。
