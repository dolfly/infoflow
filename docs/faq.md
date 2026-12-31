# 常见问题

## `NewClient` 返回 `invalid InfoFlow configuration for AppKey: must not be blank`

`AppKey`、`AppSecret` 不能为空白。这是本地校验，与网络无关。

## 需要自己取 token 吗

不需要。SDK 自动获取、缓存并提前 60 秒刷新 app token，并发安全。用户 token 由调用方传入并负责生命周期。

## 注册了 handler 却收不到事件

确认注册的事件名与平台下发的事件类型匹配（`private.text`、`group.text`、`*`），并确认平台回调配置已切到对应模式：

- Webhook：用 `client.Bot.Webhook.NewReceiver` 创建 receiver，并把原始请求交给 `Handle`。
- WebSocket：`NewSession` 后再调 `session.Connect(ctx)` 才连接并自动注册。

日志只打印 `event.Type`、`event.MessageType` 这类分类字段；正文、凭据与回调密钥都不要落日志。
事件路由矩阵与 Webhook / WebSocket 两种模式的完整用法见[实时能力](realtime.md)。

## WebSocket 连不上或收不到事件

`Gateway` 与 `ConnectDomain` 只接受 `domain` 或 `domain:port`，不要带 `https://`、路径或 query。连接成功后还要确认自动注册成功，并核对事件名。代理或自定义 CA 通过 `SessionOptions.HTTPClient` 注入。协议、心跳 / 重连 / ACK 与排障表见[实时能力](realtime.md)。

## Webhook 返回 400、401 或 413

- 400 `unsupported content type`：把框架解析前的原始 body 和 header 交给 receiver。
- 401/验签失败：核对 `CheckToken` 与 `EncodingAESKey`，AES key 必须是 43 字符。
- 413：原始 body 超过默认 20 MiB，需要调整 `MaxBodySize` 或检查回调内容。
- 回调地址必须是平台可访问的绝对 HTTPS URL；本地联调可使用公网隧道。

## 动态卡没有使用 `Config.BaseURL`

动态卡有独立 base。aggregate Client 通过 `INFOFLOW_DYNAMIC_CARD_BASE_URL` 覆盖，不读取 `Config.BaseURL`。

## 日历/会议请求域名不符合预期

`CalendarBaseURL` 与 `MeetingBaseURL` 的字段名和默认路径不是按名称一一对应，应按能力用途配置；留空时使用 `user.DefaultUserCalendarBaseURL` 和 `user.DefaultUserMeetingBaseURL`。

## 消息发送超时后可以立即重试吗

不要直接重试。SDK 不自动重试非幂等消息发送；应先确认第一次请求是否生效，再由业务层使用幂等键或人工确认。

## 长连接模式下能收到工作卡交互回调事件吗

能。工作卡交互回调事件在 WebSocket 与 Webhook 两种模式下都能收到；管理后台标注的「暂不支持工作卡消息」与工作卡交互回调事件无关。

## `go get` 失败或报模块找不到

- 确认 module path 与版本号拼写正确。
- 确认当前 Go 版本不低于 1.25。
- 如果所在环境使用 Go module proxy，确认该模块没有被 proxy 规则拦截；私有模块需要按环境配置 `GOPRIVATE` / `GONOPROXY`。
- 公开镜像与主干的 module path 不同；import 路径以实际安装的模块为准，不要混用。

## 能把镜像仓库的改动合并回主干吗

不能。GitHub 镜像是从主干重新生成的派生内容，每次发布都会覆盖；改动请提交到主干，再通过发布流程重新生成镜像。