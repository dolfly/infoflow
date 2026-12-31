# 快速开始

建议先用只读接口验证凭据、网络和权限，再执行发送等写操作。下面的示例只打印分类字段，不记录消息正文、凭据或 token。

## 1. 构造 Client

```go
package main

import (
	"context"
	"fmt"
	"log"

	infoflow "github.com/dolfly/infoflow"
)

func main() {
	client, err := infoflow.NewClient(infoflow.Config{
		AppKey:    "your-app-key",
		AppSecret: "your-original-app-secret",
	})
	if err != nil {
		log.Fatal(err)
	}
	ctx := context.Background()

	// 只读：先验证配置、网络和群消息读取权限。
	result, err := client.Bot.IM.Message.ListGroupMessages(ctx, "your-group-id", 20)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("messages", len(result.Items))
}
```

`NewClient` 在发起任何网络请求之前完成本地校验。空配置会返回
`invalid InfoFlow configuration for AppKey: must not be blank`。

## 2. 接收事件

事件 handler 注册一次，Webhook 与 WebSocket 两种接收方式共用：

```go
if err := client.Bot.Events.On("private.text", func(ctx context.Context, event events.Event) error {
	log.Println("event received", event.Type, event.MessageType)
	return nil
}); err != nil {
	log.Fatal(err)
}
```

WebSocket 模式需要显式调用 `Connect`：

```go
session, err := client.Bot.WebSocket.NewSession(websocket.SessionOptions{})
if err != nil {
	log.Fatal(err)
}
if err := session.Connect(ctx); err != nil {
	log.Fatal(err)
}
defer session.Disconnect(context.Background())
```

Webhook 模式不建 session，把框架解析前的原始请求交给 receiver：

```go
receiver, err := client.Bot.Webhook.NewReceiver()
if err != nil {
	log.Fatal(err)
}
// 在 HTTP handler 中：
// response := receiver.Handle(r.Context(), webhook.Request{Method: r.Method, Body: rawBody})
```

## 3. 再执行写操作

只读调用成功后，再发送消息。消息发送不会自动重试；超时后不要直接重复发送，应先确认第一次请求是否已生效。

```go
result, err := client.Bot.IM.Message.SendToUser(ctx, "zhangsan", "Hello!")
if err != nil {
	log.Fatal(err)
}
log.Println(result.MessageKey)
```

## 4. 配置默认值

`Config` 的必填字段只有 `AppKey` 和 `AppSecret`。完整配置项、环境变量归属、代理/TLS、WebSocket 两阶段和排障见[配置参考](configuration.md)。

| 字段 | 默认值 | 说明 |
|-|-|-|
| `BaseURL` | `infoflow.DefaultBaseURL` | 平台 OpenAPI 地址 |
| 连接超时 | 10 秒 | `HTTPClient` 未注入时生效 |
| 请求超时 | 30 秒 | 注入 `HTTPClient` 时仍生效 |
| token 刷新提前量 | 60 秒 | 自动刷新 |
| 消息发送重试 | 不重试 | 非幂等发送不自动重试 |

## 下一步

- [配置参考](configuration.md)
- [实时能力（Events / Webhook / WebSocket）](realtime.md)
- [常用能力与限制](usage.md)
- [AI 动态卡](dynamic-card.md)
- [完整 API 参考](API_REFERENCE.md)