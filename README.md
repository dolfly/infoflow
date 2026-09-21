# InfoFlow Go SDK

InfoFlow OpenAPI 的 Go 客户端。SDK 负责 App token 的获取与刷新、请求鉴权、
响应信封解码和类型化错误，业务代码只需要面向 `infoflow.NewClient` 这一个门面，
不必直接处理原始 HTTP 协议。

当前覆盖的能力包括：向用户和群组发送文本消息、文件上传与下载、流式卡片会话、
气泡工作卡片、通用消息摘要任务、日历与会议 API，以及增量接入的 T4 实时运行时
——共享事件分发器、与框架无关的 Webhook 接收与注册、可重连的 WebSocket 会话。

## 环境要求

- Go 1.25 或更高版本；`go.mod` 中声明的版本是 `go 1.25`。
- 能够访问 `icode.baidu.com`（模块自身）和厂内 Go proxy（第三方依赖）。

## 安装与依赖

本模块以 semver tag 的形式发布在 iCode 仓库中：没有打包产物，也没有上传步骤，
`go get` 直接解析打了 tag 的源码。proxy 与私有模块规则只需配置一次：

```bash
# Configure the internal Go proxy and the private-module rule (once).
go env -w GOPROXY=https://goproxy.baidu-int.com
go env -w GOPRIVATE=*.baidu.com

# Install the current release.
go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@v0.1.0
```

也可以在 `go.mod` 中声明依赖，让工具链去解析：

```text
require icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk v0.1.0
```

```bash
go mod tidy
```

- `goproxy.baidu-int.com` 只代理和缓存第三方依赖。`icode.baidu.com` 上的模块通过
  iCode 的 Go meta 协议直连解析，`GOPRIVATE`（等价的还有 `GONOPROXY`）的作用正是
  让这些模块绕过 proxy；模块本身不需要额外配置。
- 需要提交 `go.mod` 和 `go.sum`，这样每次构建都解析到同一个确切版本，并校验它的
  checksum。

## 版本选择

下文中的 `<module>` 指 `icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk`。

| 渠道 | 版本形式 | 安装命令 | 说明 |
|-|-|-|-|
| 正式版 | `v0.1.0` | `go get <module>@v0.1.0` | 当前正式版；`@latest` 会解析到它 |
| Beta | `v0.1.1-beta.1` | `go get <module>@v0.1.1-beta.1` | 必须显式指定；只要存在正式版 tag，`@latest` 就不会选中预发布版本 |

- tag 不可重写。修复以新版本的形式发布（`v0.1.1`，或新的 `-beta.N`），不会去移动
  已经打好的 tag。
- 主版本 `v2` 及之后，模块路径必须带 `/v2` 后缀。
- 完整的渠道规则见 [docs/RELEASE.md](docs/RELEASE.md)。

## 安装校验

在一个临时模块中构造 client 并打印结果：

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

程序报出缺少凭证的配置错误（例如
`invalid InfoFlow configuration for AppKey: must not be blank`）就说明模块已经解析
并编译通过。`NewClient` 在发起任何网络请求之前就会校验配置，因此这一步不会触达线上
API。

## 快速开始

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

Client 接受原始 app secret。已鉴权的 HTTP 路径只在构造 token 请求时对它做哈希，
随后缓存得到的 token，并在已鉴权请求中发送 `Authorization: Bearer-{token}`。
WebSocket Phase-1 的 endpoint 分配是唯一一处协议例外，它会直接发送原始 app
key/secret；它产生的错误和诊断信息不会暴露这些凭证。

## 实时事件

`client.Bot.Events` 是一个与传输方式无关的分发器，由 `client.Bot.Webhook` 和
`client.Bot.WebSocket` 创建的 receiver 与会话共享。handler 注册一次，两种接收模式
都能使用：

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

归一化后的 payload route 遵循各自的域层级。直接生命周期事件会先调用精确匹配的
route，再调用 `*`；因此注册 `*` 能同时看到业务事件和生命周期事件。协议中未知的取值
仍然会交给 handler，而可选的诊断 route/message 字段使用封闭的 `*.other` / `other`
分桶。

handler 按注册顺序执行。`Once` 会在 handler 第一次被调用之前将其移除，`Off` 接受
最初注册的 handler 值。某个 handler 出错会通过配置好的安全错误钩子上报，不会阻止
后续 handler 执行。完整的 route 矩阵见 [spec/realtime.md](spec/realtime.md)。

### Webhook 模式

创建与框架无关的 receiver，再把它稳定的返回值翻译成你所用的 HTTP 框架的响应类型：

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

body 必须是框架解析之前的原始字节。receiver 会校验 challenge 签名、解密私聊与群聊
回调、对事件去重，并分发被接受的 payload。它的默认值是 20 MiB body 上限、五分钟
challenge 容忍窗口，以及五分钟/1000 条的去重窗口。

注册 Webhook 投递使用 Client 已有的鉴权传输层，要求绝对 HTTPS URL：

```go
_, err = client.Bot.Webhook.Register(ctx, webhook.Registration{
    CallbackURL:    "https://example.test/infoflow/events",
    Token:          "your-check-token",
    EncodingAESKey: "your-aes-key",
})
```

注册会把平台的回调配置切换为 Webhook 模式：它发送 `receiveMsgState: 1`，并有意省略
`enWebSocket`。

如果只需要一次性更新回调配置、不创建 Webhook receiver，可以使用 robot 门面。只有
显式传入的字段会被发送：

```go
_, err = client.Bot.Robot.UpdateCallbackURL(ctx, robot.CallbackUpdateRequest{
    CallbackURL:     "https://example.test/infoflow/events",
    Token:           "temporary-check-token",
    ReceiveMsgState: 1,
})
```

### WebSocket 模式

`NewSession` 只校验配置，不做网络 I/O。`Connect` 负责 endpoint 分配和 WebSocket
握手：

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

会话通过 `State()` 暴露 `disconnected`、`connecting`、`connected` 和 `reconnecting`
四种状态。它会立刻发送一次业务 ping，遵循 Phase-1 服务端的心跳/重连策略，在共享
分发器上分发 DATA 事件，并在回调提交被接受之后对事件做 ACK；ACK 不等待 handler
执行完成。队列拒绝意味着不发送 ACK。连接/传输失败也会通过 `client.Bot.Events`
分发一个不泄露凭证的 `error` 生命周期事件。

`AutoAck` 和 `AutoRegister` 默认为 true。它们是指针类型，因此显式传入 false 与不传
该字段可以区分：

```go
disabled := false
session, err := client.Bot.WebSocket.NewSession(infows.SessionOptions{
    AutoAck:      &disabled,
    AutoRegister: &disabled,
})
```

首次连接成功后，该 Session 的生命周期内最多安排一次自动回调模式注册。注册失败可被
观测到，但不会重试，也不会断开会话。并发的 `Connect` 调用会合并为一次尝试。被动
断连以及任何 writer I/O 失败都会进入同一个重连循环，并重新分配 endpoint；手动
`Disconnect` 会取消进行中的 connect/reconnect 工作。之后再次显式调用 `Connect` 会
开启新的连接生命周期。

`client.Bot.WebSocket.Register(ctx, token)` 是同一个模式切换的同步形式。token 必须是
安全生成的 32 位小写十六进制字符串。当注册与之后的回调恢复需要有明确先后顺序时
（例如运维 smoke 或迁移工具），把它和 `AutoRegister: &disabled` 搭配使用。endpoint
分配和两种回调注册都会拒绝所有 HTTP 重定向；敏感的 POST body 不会被重放到重定向
目标，注入的 HTTP client 也不会被修改。

## 配置

`Config` 的默认值：

- base URL 为 `https://api.im.baidu.com/api/v1`
- connect timeout 为 10 秒
- request timeout 为 30 秒
- token 刷新提前量为 60 秒
- L1 消息发送不做自动重试

对于 Go 原生的可选时长字段，零值表示“未配置”，会选用默认值；负值非法。`BaseURL`
会覆盖完整的带版本 base URL，在对接本地测试服务时很有用。

`HTTPClient` 为 nil 时，SDK 会创建一个以 `ConnectTimeout` 作为 dialer 超时的 client。
注入 `HTTPClient` 时，它的 transport、proxy、TLS 和连接超时都由调用方负责。SDK 仍会
把 `RequestTimeout` 作为每个请求的 context deadline 生效，并且不会修改注入的 client。

## 可观测性与代理行为

L1 按设计保持静默。实时诊断通过 `Config.Realtime` 选择性开启，并且不改变 L1 的 wire
行为：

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

observer 回调可能同时来自 endpoint、session writer、callback 和 Webhook 路径。因此
实现必须并发安全并快速返回。observer 和错误钩子的 panic 会被隔离。记录中永远不会
包含凭证、token、Authorization 值、endpoint URL 或 query string、回调密钥、原始帧、
解密后的 payload、消息内容、headers，或底层错误字符串。

类型化的 L1 错误仍然是安全的诊断面。它们的 `Error()` 字符串会省略原始响应体和敏感
请求值。原始响应的访问是显式且带拷贝的。SDK 在创建 HTTP client 时会克隆 Go 默认
transport，从而保留语言默认的环境变量 proxy 选择；注入的 `HTTPClient` 则保持调用方
自己的 proxy 策略不变。

## 类型化错误

错误可以配合标准库的 `errors.As` 使用：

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

对外暴露的 L1 错误类别有 `ConfigError`、`AuthError`、`HTTPError`、`BusinessError`
和 `MalformedResponseError`。实时生命周期失败使用封闭且不泄露凭证的类别，例如
`websocket.SessionError` 和 `websocket.EndpointError`。

## 真实服务 Smoke

真实服务 Smoke 由控制面（`open-api-spec`）拥有并执行，入口是统一的 smoke 脚本
（`tools/run-smoke.sh`）、`smoke.env` 凭证和 owner 批准的目标。SDK 仓库中不含真实
服务 smoke 实现；常规的 format、vet、test 和 race 命令都不会发起真实请求。

实时部分的代码和本地一致性覆盖已经完成，但截至本 commit 还没有跑过线上实时 smoke。
在 coordinator 按选定的回调恢复策略依次验证 Webhook 和 WebSocket 路由之前，远程分支
或发布就绪状态仍然阻塞。

## 当前边界

L1 消息面相对 Node 参考实现的完整 T2 发送 helper 仍然是 owner 批准的
`narrower_surface`。它接受单个字符串用户标识和文本 payload，同时保留了本地校验、
client 侧生成的群消息 ID、类型化结果和防御性原始数据保留。收件人集合归一化、
富文本、Markdown、图片、回复、AT/CMD 变体仍然延后。

日历与会议 API 已经实现，不再延后。`client.Bot.Calendar`（qyOpenApi）在
`/workflow/api/calendar/qyOpenApi/v1` 路由上提供 `CreateEvent`、`UpdateEvent`、
`DeleteEvent`、`GetEvent` 和 `GetFreeBusy`；`client.Bot.Meeting` 提供 `CallMeeting`、
`BatchInvite`、`JoinGroup`、`FetchASR`、`FetchAIGC`、`FetchAigcByEventId` 和
`FetchLinkInfo`。用户身份下也有对应的日历/会议门面：`client.User.Calendar` /
`client.User.Meeting`。完整契约和真实 smoke 步骤见 `API_REFERENCE.md`。

群消息读取会把 `app_msg` / `work_card` 内容归一化为类型化的 `im.WorkCardContent`，
暴露 `cardId`，并渲染 transcript 文本行（`MessageItem.WorkCardTextLine`，格式为
`[工作卡片 cardId=<cardId>]`，前缀是北京时间 `[<time>] [msgId:<msgId>]`，机器人发送
者额外带 `bot#<agentId>` 标签）。其余消息内容形态仍然以原始 `json.RawMessage`
暴露。

文件能力不再延后。`client.Bot.IM.File` 支持内存中的 multipart BOS `Upload`（固定
`https://infoflow-open-gateway.baidu.com` 网关）、临时预签名 `GetURL`
（`GET /im/bos/getUrl`）、私聊与群聊文件下载 URL（`/open-file-service/file/get/download/url/*byFid`
上的 `GetDownloadURLPrivate` / `GetDownloadURLGroup`），以及使用
`x-openapi-gateway-identity` app-token header 的鉴权字节流 `Download`。
`StreamingCardSession` 包装器（`client.Bot.IM.Message.NewStreamingCardSession`）在
原始 streaming-card 路由之上补上了 create → append → complete/fail 生命周期语义，
`client.Bot.IM.Message.RenderBubbleWorkflowCard` 渲染气泡工作卡片
（`POST /robot/card/bubble-workflow-card/render`，B-bubble envelope），并配套类型化的
`client.Bot.Events.OnInteractionSubmit` 交互提交事件。

T4 是增量能力，且与传输方式无关。它有意不包含 HTTP 框架适配器、通用任意路由
client、内置 logger，或自动回调模式恢复。框架集成由应用自行负责；回调恢复，或明确的
owner 批准终态豁免，由协同的 smoke/发布流程负责。

## 本地校验

所有命令都在 `GOTOOLCHAIN=local` 下、针对两个受支持的工具链运行：

```bash
gofmt -l .
go vet ./...
go test ./...
go test -race ./...
```

## 文档地图

| 主题 | 文档 |
|-|-|
| 公开 API 面、请求与结果类型 | [docs/API_REFERENCE.md](docs/API_REFERENCE.md) |
| 发布渠道：tag 正式版、beta tag、消费方如何固定版本 | [docs/RELEASE.md](docs/RELEASE.md) |
| 本地校验、工具链与测试命令 | [docs/TESTING.md](docs/TESTING.md) |
| 公开行为契约：wire 映射、鉴权、错误、依赖 | [CONTRACT.md](CONTRACT.md) |
| 运行时结构、包归属与数据流 | [ARCHITECTURE.md](ARCHITECTURE.md) |
| 面向使用者的变更历史 | [CHANGELOG.md](CHANGELOG.md) |
| 实时 route 矩阵 | [spec/realtime.md](spec/realtime.md) |

## 参与贡献

提交变更前请遵循仓库的 patch 与质量检查要求。Go 编码约定见
[百度 Go 编码规范](https://ku.baidu-int.com/d/AD4lVjdO8PfAC6)。
