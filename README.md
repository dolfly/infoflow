SDK: icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk
语言: Go 1.25 或更高
当前版本: v0.2.0
最后核对: 2026-11-04
安装: go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@v0.2.0
环境变量: GOPROXY / GOPRIVATE

# InfoFlow Go SDK

InfoFlow OpenAPI 的 Go 客户端。SDK 负责 app token 的获取与刷新、请求鉴权、响应信封
解码和类型化错误，业务代码面向 `infoflow.NewClient` 一个门面，不必自己处理原始 HTTP
协议、鉴权头和 token 缓存。

## 环境要求

Go 1.25 或更高版本（`go.mod` 声明 `go 1.25`）；能访问 `icode.baidu.com` 和厂内 Go proxy。

## 安装与依赖

本模块以 semver tag 发布在 iCode 仓库中，没有打包产物也没有上传步骤，`go get` 直接
解析打了 tag 的源码。proxy 与私有模块规则只需配置一次：

```bash
go env -w GOPROXY=https://goproxy.baidu-int.com
go env -w GOPRIVATE=*.baidu.com

go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@v0.2.0
```

也可以在 `go.mod` 里写 `require icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk v0.2.0` 再执行
`go mod tidy`，让工具链解析。

`goproxy.baidu-int.com` 只代理和缓存第三方依赖；`icode.baidu.com` 上的模块按 iCode 的 Go meta
协议直连解析，`GOPRIVATE`（等价的还有 `GONOPROXY`）让它们绕过 proxy（版本锁定见 docs/RELEASE.md）。
更完整的厂内 Go 环境配置（`GONOPROXY` / `GONOSUMDB` / `GO111MODULE`）见《百度内 Go Module 使用指南》（https://ku.baidu-int.com/knowledge/HFVrC7hq1Q/9IaD11zSiz/a1zD7CMpKX/0dd43c1b6d1a49）；上面两条已覆盖拉取本模块所需。

GitHub 镜像 `github.com/dolfly/infoflow` 的 module path 由 `scripts/upstream_push` 在推送时
改写生成（流程见 [docs/RELEASE.md](docs/RELEASE.md)）；镜像内容不要手工修改，也不要合并回主干。

安装校验：在临时模块中 `go mod init scratch`，加上上面的依赖，再写入下面的 `main.go` 并执行
`go run .`：

```go
package main

import (
	"fmt"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
)

func main() {
	_, err := infoflow.NewClient(infoflow.Config{})
	fmt.Println(err)
}
```

真实输出是 `invalid InfoFlow configuration for AppKey: must not be blank`：空配置必然报错，
能打印出这行就说明模块已解析、编译并运行通过，而 `NewClient` 在发起任何网络请求之前就完成
校验，不会触达线上 API；仓库内等价示例见 `example_test.go:ExampleConfigError`。

## 版本选择

`<module>` 指 `icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk`。

| 渠道 | 版本形式 | 安装命令 | 说明 |
|-|-|-|-|
| 正式版 | `v0.2.0` | `go get <module>@v0.2.0` | 当前正式版；`@latest` 会解析到它 |
| Beta | `v0.2.1-beta.1`（形态示例） | `go get <module>@v0.2.1-beta.1` | 必须显式指定；存在正式版 tag 时 `@latest` 不会选中 |

tag 不可重写，修复须发新版本；主版本 `v2` 起 module path 必须带 `/v2` 后缀，渠道规则见 [docs/RELEASE.md](docs/RELEASE.md)。

## 快速开始

构造 Client、发一条消息、收一个事件：

```go
package main

import (
	"context"
	"log"

	infoflow "icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/events"
	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk/bot/websocket"
)

func main() {
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "your-app-key", AppSecret: "your-original-app-secret"})
	if err != nil { log.Fatal(err) }
	ctx := context.Background()

	// 收事件：handler 注册一次，Webhook 与 WebSocket 两种接收方式共用。
	// 只打印分类字段；消息正文不要写进日志。
	if err := client.Bot.Events.On("private.text", func(ctx context.Context, event events.Event) error {
		log.Println("event received", event.Type, event.MessageType)
		return nil
	}); err != nil {
		log.Fatal(err)
	}

	// 建立接收链路：NewSession 只组装会话，Connect 才真正连接并自动注册回调。
	session, err := client.Bot.WebSocket.NewSession(websocket.SessionOptions{})
	if err != nil { log.Fatal(err) }
	if err := session.Connect(ctx); err != nil { log.Fatal(err) }
	defer session.Disconnect(context.Background())

	// 发消息：token 由 SDK 自动获取并刷新。
	result, err := client.Bot.IM.Message.SendToUser(ctx, "zhangsan", "Hello!")
	if err != nil { log.Fatal(err) }
	log.Println(result.MessageKey)
}
```

Webhook 模式不建 session：用 `client.Bot.Webhook.NewReceiver` 创建 receiver，把框架解析前的原始请求体交给 `receiver.Handle`。

`Config` 的必填字段只有 `AppKey` 和 `AppSecret`；`BaseURL` 默认 `https://api.im.baidu.com/api/v1`，
连接超时 10 秒、请求超时 30 秒、token 提前 60 秒刷新，L1 消息发送不自动重试；注入
`HTTPClient` 时其 transport、proxy、TLS 由调用方负责。

## 常用能力

| 能力 | 方法全路径 | 示例文件 |
|-|-|-|
| 发文本（用户 / 群） | `client.Bot.IM.Message.SendToUser` / `.SendToGroup` | [API_REFERENCE.md](docs/API_REFERENCE.md)「SendToUser」 |
| 发结构化消息（图片、Markdown、富文本、图文） | `client.Bot.IM.Message.SendUserMessage` / `.SendGroupMessage` | [API_REFERENCE.md](docs/API_REFERENCE.md)「SendUserMessage」 |
| MD 群消息 @ 匹配注入（用户 / 机器人 / @全体） | `client.Bot.IM.Message.SendGroupMarkdownWithMentions` | [API_REFERENCE.md](docs/API_REFERENCE.md)「SendGroupMarkdownWithMentions」 |
| 读群消息、单条消息 | `client.Bot.IM.Message.ListGroupMessages` / `.GetMessage` | [API_REFERENCE.md](docs/API_REFERENCE.md)「ListGroupMessages」 |
| 消息管理（撤回、置顶、表情、语音转写） | `client.Bot.IM.Message.RevokeGroupMessage` / `.SetGroupMessagePin` / `.TranscribeVoiceMessage` | [API_REFERENCE.md](docs/API_REFERENCE.md)「RevokeUserMessage、RevokeGroupMessage、SetGroupMessagePin」 |
| 文件上传与下载 | `client.Bot.IM.File.Upload` / `.GetURL` / `.Download` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot IM：文件（File API）」 |
| 流式卡片、气泡工作卡片 | `client.Bot.IM.Message.NewStreamingCardSession` / `.RenderBubbleWorkflowCard` | [API_REFERENCE.md](docs/API_REFERENCE.md)「StreamingCardSession（推荐生命周期封装）」 |
| 机器人日历与会议 | `client.Bot.Calendar.CreateEvent` / `client.Bot.Meeting.CallMeeting` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot Calendar / Meeting」 |
| 发 AI 动态卡（单聊 / 群聊） | `client.Bot.IM.DynamicCard.Send` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot 动态卡」 |
| 更新 AI 动态卡（全量 / 组件级） | `client.Bot.IM.DynamicCard.Update` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot 动态卡」 |
| 流式动态卡会话（enable / append / finish） | `client.Bot.IM.DynamicCard.NewStream` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot 动态卡」 |
| Markdown 片段渲染（@ / 颜色 / 代码块 / 表格 / 引用 / 按钮组 / Agent 流） | `dynamiccard.Markdown` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Markdown 渲染助手」 |
| 接收 AI 动态卡交互事件 | `client.Bot.Webhook.NewReceiver` + `client.Bot.Events.OnCardEvent` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot 动态卡」 |
| 回执 AI 动态卡交互事件（sync / async） | `client.Bot.IM.DynamicCard.Ack` / `.AckEvent` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot 动态卡」 |
| 事件分发、实时接收 | `client.Bot.Events.On` / `client.Bot.Webhook.NewReceiver` / `client.Bot.WebSocket.NewSession` | [API_REFERENCE.md](docs/API_REFERENCE.md)「Bot Events：事件分发」 |

用户身份能力（`client.User.*`、`client.UserAuthorization`）与机器人消息总结
（`client.Bot.MessageSummary`）见 [API_REFERENCE.md](docs/API_REFERENCE.md)「User API」「Bot 消息总结」。

AI 动态卡（AI dynamic message，scheme `"1"`）通过 `client.Bot.IM.DynamicCard.Send`
发送单聊 / 群聊动态消息，通过 `.Update` 全量或按组件更新已有卡片，通过
`.NewStream` 建立 create → enable → append → finish 的流式会话（完整快照、
同卡串行、`sequence` 只用响应值覆盖），并可经现有 Webhook 链路与
`client.Bot.Events.OnCardEvent` 接收用户交互事件，再用 `.Ack` / `.AckEvent` 按
`sync` / `async` 语义回执（4 秒 / 10 分钟窗口、可选 toast 与组件级 `card_update`）；
`SendRequest.At` / `.Reply` 与 `StreamOptions.At` / `.Reply` 支持群聊结构化 @ 与引用回复
（v37 语义：@ 默认写顶层 `message.body` 的 `{"type":"AT","atall":...,"atusers":[...]}`，
与 `contents` 平级，正文需含 `@uuapId` 才会显示和通知，`AutoMentionText` 可自动补齐；
`AtAgentIDs` 已废弃且不再产生 wire，`Transport` 默认 `body`、`header` 为 legacy opt-in；
引用回复写 `message.header.extra.reply`，只在首次 send 生效），
`StreamOptions.Raw` 复用发送的 raw 逃生口；卡片模型提供 `action_bar` 操作栏
（`ActionBarComponent` / `ActionBarItem`）与顶层 `contents.footer` 区域，赞踩事件以
`footer_operation` 回传 `element_id` / `action.value` / 原始 `client_context`；
`dynamiccard.Markdown` 提供 @、颜色、代码块、
表格、引用、按钮组和 `agent-flow-stream` 的纯字符串渲染助手；同时提供内容与组件模型、
`DecodeResponse` 响应判定、
`DynamicCardError` 错误模型、`ValidateContent` 本地预检和 19 位 `ID` 类型。详见
[API_REFERENCE.md](docs/API_REFERENCE.md)「Bot 动态卡」。

本语言暂不支持：单聊 `file` 消息发送（本地拒绝）；动态卡 `action_bar` 的渲染与赞踩状态
由客户端固定，SDK 只做声明与事件解析（老客户端的兼容话术不在 SDK 处理范围）。
实时侧不提供 HTTP 框架适配器、通用任意
路由 client、内置 logger，也不自动恢复回调模式。

## 常见问题

- **`NewClient` 返回 `invalid InfoFlow configuration for AppKey: must not be blank`**：
  `AppKey`、`AppSecret` 不能为空白，这是本地校验，与网络无关。
- **需要自己取 token 吗**：不需要。SDK 自动获取、缓存并提前 60 秒刷新 app token，并发安全。
- **注册了 handler 却收不到事件**：确认注册的事件名与平台下发的事件类型匹配
  （`private.text`、`group.text`、`*`），并确认平台回调配置已切到对应模式——Webhook 用
  `client.Bot.Webhook.Register`；WebSocket 要 `NewSession` 后再调 `session.Connect(ctx)` 才连接并自动注册。
  日志只打印 `event.Type`、`event.MessageType` 这类分类字段，正文（`event.Payload()` /
  `event.RawPayload()`）、凭据与回调密钥都不要落日志。
- **长连接模式下能收到工作卡交互回调事件吗**：能。工作卡交互回调事件在 WebSocket 与 Webhook
  两种模式下都能收到；管理后台标注的「暂不支持工作卡消息」与工作卡交互回调事件无关。
- **`go get` 报 404 或 `module lookup disabled by GOPROXY`**：`icode.baidu.com` 上的模块必须
  绕过 proxy，检查 `GOPRIVATE=*.baidu.com`（或 `GONOPROXY`）是否生效。

## 文档地图

| 主题 | 文档 |
|-|-|
| 公开 API 面、请求与结果类型、完整示例 | [docs/API_REFERENCE.md](docs/API_REFERENCE.md) |
| 发布渠道与版本固定、本地校验与 smoke 边界 | [docs/RELEASE.md](docs/RELEASE.md) / [docs/TESTING.md](docs/TESTING.md) |
| 公开行为契约与运行时结构 | [CONTRACT.md](CONTRACT.md) / [ARCHITECTURE.md](ARCHITECTURE.md) |
| 变更历史与实时事件矩阵 | [CHANGELOG.md](CHANGELOG.md) / [spec/realtime.md](spec/realtime.md) |
