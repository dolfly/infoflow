# Go SDK API 参考

本文以当前源码中的 exported API、请求类型和请求构造逻辑为准。示例均可作为调用骨架；`AppKey`、`AppSecret`、用户令牌和业务 ID 必须替换为调用方自己的值。除特别说明外，所有方法都接受 `context.Context`，`ctx` 不能为 `nil`。

## 公共约定

### 创建 Client 与认证

`NewClient` 只做配置校验和服务组装，不发起网络请求。

```go
client, err := infoflow.NewClient(infoflow.Config{
	AppKey: "your-app-key", AppSecret: "your-app-secret",
	User: user.Config{Robot2CToken: "robot2c-token", UGateToken: "ugate-token"},
})
if err != nil { log.Fatal(err) }
```

`Config` 的必填字段是 `AppKey`、`AppSecret`。`BaseURL` 默认是 `https://api.im.baidu.com/api/v1`；连接超时默认为 10 秒，请求超时默认为 30 秒，负数非法。`HTTPClient`、`Realtime.Observer`、`Realtime.Diagnostics` 和 `Realtime.OnError` 可选。`User` 中的 `Robot2CBaseURL`、`CalendarBaseURL`、`MeetingBaseURL` 为空时使用各包默认地址。

认证请求是 `POST /auth/app_access_token`，请求体为 `{"app_key":"...","app_secret":"..."}`。SDK 自动缓存并刷新 token，业务请求使用 `Authorization: Bearer ...`。不要记录凭据、token、回调密钥、一次性 WebSocket URL 或消息原文。

### 错误

可用 `errors.As` 判断 `*infoflow.ConfigError`（参数/配置）、`*infoflow.AuthError`（认证或 token 业务失败）、`*infoflow.HTTPError`（非 2xx）、`*infoflow.BusinessError`（平台业务码非成功）和 `*infoflow.MalformedResponseError`（响应结构无法解析）。`BusinessError` 可读取业务码、消息和 `RawJSON()`；其余类型按源码提供的 `Body()`、`RawJSON()` 或 `RawResponse()` 读取诊断信息。

成功响应通常是平台 envelope，例如 `{"code":"ok","data":{"msgkey":123}}` 或 `{"errcode":0,"errmsg":"ok"}`。业务失败不会只看 HTTP 状态，而会检查 envelope、`code`、`errcode`、`data.code` 或 `bizCode`。

## Bot IM：消息

入口为 `client.Bot.IM.Message`。`SendToUser` 和 `SendToGroup` 是最小文本 API；需要图片、Markdown、富文本、图文、回复或群消息元素时使用结构化方法。

### SendToUser

- 用途：向一个用户发送文本。
- 签名：`SendToUser(ctx context.Context, userID, text string) (SendToUserResult, error)`。
- 参数：`userID`、`text` 必填且不能是空白字符串。
- 请求：`POST /app/message/send`；请求 JSON：`{"touser":"u001","msgtype":"text","text":{"content":"你好"}}`。
- 返回：`SendToUserResult{MessageKey int64, InvalidUser string}`；典型响应：`{"code":"ok","data":{"msgkey":12345}}`。
- 错误：空参数为 `ConfigError`；平台返回非成功 envelope 为 `AuthError`、`BusinessError` 或 `MalformedResponseError`。

```go
r, err := client.Bot.IM.Message.SendToUser(ctx, "u001", "你好")
fmt.Println(r.MessageKey, err)
```

### SendToGroup

- 用途：向群发送文本机器人消息。
- 签名：`SendToGroup(ctx context.Context, groupID int64, text string) (SendToGroupResult, error)`。
- 参数：`groupID` 必须为正数，`text` 必填；客户端自动生成正数 `clientmsgid`。
- 请求：`POST /robot/msg/groupmsgsend`；请求 JSON：`{"message":{"header":{"toid":1001,"totype":"GROUP","msgtype":"TEXT","clientmsgid":1700000000000,"role":"robot"},"body":[{"type":"TEXT","content":"你好"}]}}`。
- 返回：`SendToGroupResult{MessageID, MessageSequenceID, CreatedAtMillis}`；典型 `data` 为 `{"messageid":123,"msgseqid":456,"ctime":1700000000000}`。
- 错误：ID 或文本非法为 `ConfigError`；缺字段或业务失败为 `MalformedResponseError`/`BusinessError`。

```go
r, err := client.Bot.IM.Message.SendToGroup(ctx, 1001, "群公告")
fmt.Println(r.MessageID, err)
```

### SendUserMessage

- 用途：发送用户文本、Markdown、图片、富文本或图文消息，并可携带回复信息。
- 签名：`SendUserMessage(ctx context.Context, request im.SendUserMessageRequest) (im.SendToUserResult, error)`。
- 参数：`ToUser`、`Type` 必填；`Type` 支持 `text`、`md`、`image`、`richtext`、`news`。对应必填字段分别为 `Text`、`Text`、`Image`、非空 `RichText`、非空 `Articles`；文章的 `Title` 和 `URL` 必填。`Reply` 可选。
- 请求：`POST /app/message/send`。例如文本 JSON 为 `{"touser":"u001","msgtype":"md","md":{"content":"**hi**"}}`；图片为 `{"touser":"u001","msgtype":"image","image":{"content":"image-key"}}`。
- 返回：`SendToUserResult`，典型 `{"code":"ok","data":{"msgkey":123}}`。
- 错误：不支持的类型、空内容或非法富文本节点为 `ConfigError`；平台业务失败见公共错误约定。

```go
r, err := client.Bot.IM.Message.SendUserMessage(ctx, im.SendUserMessageRequest{
	ToUser: "u001", Type: "text", Text: "可选类型消息",
})
```

### SendGroupMessage

- 用途：发送群文本、图片、Markdown、链接、@或快捷指令，并可回复消息。
- 签名：`SendGroupMessage(ctx context.Context, request im.SendGroupMessageRequest) (im.SendToGroupResult, error)`。
- 参数：`GroupID`、`Type`、非空 `Body` 必填；`Type` 为 `TEXT`、`IMAGE` 或 `MD`。`GroupBody.Type` 支持 `TEXT`、`IMAGE`、`MD`、`LINK`、`AT`、`CMD`，其内容字段按类型必填；`ClientMessageID` 可选，0 时自动生成；`Reply` 可选。
- 请求：`POST /robot/msg/groupmsgsend`；例如 `{"message":{"header":{"toid":1001,"totype":"GROUP","msgtype":"TEXT","clientmsgid":1,"role":"robot"},"body":[{"type":"TEXT","content":"hi"}]}}`。字段名由 `GroupBody` 的 JSON tag 拼接，`AtUserIDs`、`AtAgentIDs`、`TargetAgentID` 等不会被丢弃。
- 返回：`SendToGroupResult`，典型响应同 `SendToGroup`。
- 错误：文本最多 2000 字符，Markdown 最多 2048 字符；非法元素、ID 或类型为 `ConfigError`。

```go
r, err := client.Bot.IM.Message.SendGroupMessage(ctx, im.SendGroupMessageRequest{
	GroupID: 1001, Type: "TEXT", Body: []im.GroupBody{{Type: "TEXT", Content: "hi"}},
})
```

### SendInteractionMessage

- 用途：向群发送交互消息，支持文本、图片、Markdown、链接、@和原始 JSON panel。
- 签名：`SendInteractionMessage(ctx context.Context, r im.InteractionMessageRequest) error`。
- 参数：`Header.ToType` 必须是 `group`，`Header.ToID` 为正数，`Body` 非空；`Panel` 可选但必须是合法 JSON，图片最多 5 个。
- 请求：`POST /robot/group/sendInteractionMsg`；JSON 直接序列化 `InteractionMessageRequest`，例如 `{"header":{"totype":"group","toid":1001},"body":[{"type":"TEXT","content":"选择"}]}`。
- 返回：无业务数据，成功返回 `nil`；平台通常为 `{"errcode":0,"errmsg":"ok"}`。
- 错误：无效 body 为 `ConfigError`，非零 `errcode` 为 `BusinessError`。

```go
err := client.Bot.IM.Message.SendInteractionMessage(ctx, im.InteractionMessageRequest{
	Header: im.InteractionHeader{ToType: "group", ToID: 1001},
	Body: []im.InteractionBody{{Type: "TEXT", Content: "选择"}},
})
```

### ListGroupMessages

- 用途：按群读取历史消息。
- 签名：`ListGroupMessages(ctx context.Context, r im.ListGroupMessagesRequest) (im.ListGroupMessagesResult, error)`。
- 参数：`ReceiverID`、`StartTime`、`EndTime` 必填，时间窗口不能超过 24 小时；`PageSize` 可选，默认 20、最大 50；`SortType` 为 `asc`/`desc`，默认 `desc`；`PageToken` 可选。
- 请求：`GET /im/message/list`；典型 query 为 `?receiverId=1001&startTime=1700000000000&endTime=1700003600000&sortType=desc&pageSize=20`，下一页追加 `pageToken`。
- 返回：`ListGroupMessagesResult{Items []MessageItem, HasMore bool, PageToken string}`，`RawJSON()` 保留原始响应；典型 data 为 `{"items":[{"msgid":"m1"}]}`。
- 错误：非法窗口/分页为 `ConfigError`，响应中的业务 `code` 非成功为 `BusinessError`。

```go
r, err := client.Bot.IM.Message.ListGroupMessages(ctx, im.ListGroupMessagesRequest{ReceiverID: 1001, StartTime: start, EndTime: end, PageSize: 20})
```

### GetMessage

- 用途：按发送者、接收者和消息 ID 获取单条或内层消息。
- 签名：`GetMessage(ctx context.Context, r im.GetMessageRequest) ([]im.MessageItem, error)`。
- 参数：`FromID`、`ReceiverID`、`MessageID` 必填；`ReceiverType` 只能为 2 或 7。四个 `Inner*` 字段要么全部省略，要么全部填写。
- 请求：`GET /im/message/getSingleMsg`；字段拼接为 `fromId`、`receiverId`、`receiverType`、`msgId`，内层字段为 `innerMsgId`、`innerMsgFromId`、`innerMsgReceiverId`、`innerMsgReceiverType`。
- 返回：`[]MessageItem`，典型成功路径为 `data.data.items`；业务成功码为外层 `code=ok` 且内层 `data.code=200`。
- 错误：参数不完整为 `ConfigError`；内层业务码非 200 为 `BusinessError`。

```go
items, err := client.Bot.IM.Message.GetMessage(ctx, im.GetMessageRequest{
	FromID: "u001", ReceiverID: 1001, ReceiverType: 2, MessageID: 123,
})
```

### RevokeUserMessage、RevokeGroupMessage、SetGroupMessagePin

- 用途：撤回用户消息、撤回群消息、置顶/取消置顶群消息。
- 签名：`RevokeUserMessage(ctx context.Context, r im.RevokeUserMessageRequest) error`；`RevokeGroupMessage(ctx context.Context, r im.RevokeGroupMessageRequest) error`；`SetGroupMessagePin(ctx context.Context, r im.PinGroupMessageRequest) error`。
- 参数：用户撤回需 `MessageKey`、正数 `AgentID`；群撤回需正数 `GroupID`、`MessageID`、`MessageSequenceID`；置顶需正数 `GroupID`、`MessageID`，`Operation` 为 1 或 2。
- 请求：分别为 `POST /app/message/revoke` JSON `{"msgkey":"k","agentid":1}`；`POST /robot/group/msgRecall` JSON `{"groupId":1001,"messageid":123,"msgseqid":456}`；`POST /robot/group/stickOnTop` JSON `{"groupId":1001,"opType":1,"msgId":123}`。
- 返回：无数据，成功 `nil`，典型响应 `{"errcode":0,"errmsg":"ok"}`。
- 错误：参数错误为 `ConfigError`；非零 `errcode` 为 `BusinessError`。

```go
err := client.Bot.IM.Message.SetGroupMessagePin(ctx, im.PinGroupMessageRequest{GroupID: 1001, Operation: 1, MessageID: 123})
```

### AddEmoji、DeleteEmoji

- 用途：为消息添加或删除表情。
- 签名：`AddEmoji(ctx context.Context, r im.EmojiRequest) error`；`DeleteEmoji(ctx context.Context, r im.EmojiRequest) error`。
- 参数：`FromUID`、`BaseMessageID` 必填，`ChatType` 为 2 或 7；添加表情还要求 `MessageID2` 和 `ReplyContent`，`ChatID` 等可选字段按服务要求填写。
- 请求：`POST /im/message/emoji/add` 或 `POST /im/message/emoji/del`，body 直接序列化 `EmojiRequest`，例如 `{"fromUid":"u001","chatType":2,"baseMsgId":"m1","msgId2":"m2","replyContent":"赞"}`。
- 返回：成功 `nil`；业务成功为外层 `code=ok` 且 `data.bizCode=200`。
- 错误：缺字段为 `ConfigError`，`bizCode` 非 200 为 `BusinessError`。

```go
err := client.Bot.IM.Message.AddEmoji(ctx, im.EmojiRequest{FromUID: "u001", ChatType: 2, BaseMessageID: "m1", MessageID2: "m2", ReplyContent: "赞"})
```

### TranscribeVoiceMessage

- 用途：查询语音转写结果。
- 签名：`TranscribeVoiceMessage(ctx context.Context, md5 string) (im.VoiceTranscriptionResult, error)`。
- 参数：`md5` 必填；以 form 字段 `md5` 发送。
- 请求：`POST /va/queryASRResult`，`application/x-www-form-urlencoded`：`md5=<value>`。
- 返回：`VoiceTranscriptionResult{Code, Content}`；典型响应 `{"code":"ok","data":{"code":200,"content":"转写文本"}}`。
- 错误：空 md5 为 `ConfigError`；`data.code` 非 200 为 `BusinessError`。

```go
r, err := client.Bot.IM.Message.TranscribeVoiceMessage(ctx, "voice-md5")
fmt.Println(r.Content, err)
```

### Streaming card 方法

`CreateStreamingCard(ctx, p json.RawMessage) (json.RawMessage, error)`、`UpdateUserStreamingCard(ctx, p json.RawMessage) (json.RawMessage, error)`、`UpdateGroupStreamingCard(ctx, p json.RawMessage) (json.RawMessage, error)` 分别调用 `POST /msg/sender/interactivity_msg`、`POST /msg/modifier/interactivity_personal_msg_content`、`POST /msg/modifier/dynamic_content`。`p` 必须是合法 JSON；字段由平台交互卡协议决定，SDK 原样转发并原样返回响应。典型响应为 `{"code":"ok","data":{...}}`；非法 JSON 为 `ConfigError`，响应业务失败为 `BusinessError`。

```go
raw, err := client.Bot.IM.Message.CreateStreamingCard(ctx, json.RawMessage(`{"content":"开始"}`))
```

## Bot IM：群生命周期

入口为 `client.Bot.IM.Group`。请求类型字段如下：`CreateGroupRequest.MemberList` 是 `[]string`；`MembersRequest.MemberList` 与 `MembersRequest.AgentIDList` 是平台约定的逗号分隔字符串；`GroupID` 为群 ID；`GroupOwner` 为群主；`Name`、`Bulletin`、`SidebarLink` 按名称填写；`SetManagersRequest` 同时携带用户和机器人管理员数组；`ModifyUserRemarkRequest` 携带群 ID、用户标识和备注。

| 方法 | 签名 | 请求路径与 JSON | 返回/必填校验 |
|-|-|-|-|
| `Create` | `Create(ctx context.Context, r im.CreateGroupRequest) (im.CreateGroupResult, error)` | `POST /robot/group/create`；body 直接序列化请求，例如 `{"groupName":"测试群","groupOwner":"owner@example.com","memberList":["u001"]}` | 返回 `GroupID`、`FailMembers`、`FailRobotIDs`；`GroupName`、`GroupOwner` 必填，平台字段按请求类型拼接。 |
| `Disband` | `Disband(ctx context.Context, r im.DisbandGroupRequest) (im.RawResult, error)` | `POST /robot/group/disband`；`{"groupId":1001,"groupOwner":"owner@example.com"}` | `GroupID`、`GroupOwner` 必填；成功返回 `RawResult`。 |
| `Quit` | `Quit(ctx context.Context, r im.GroupIDRequest) (im.RawResult, error)` | `POST /im/group/quit`；`{"groupId":1001}` | `GroupID` 必须为正数。 |
| `GetInfo` | `GetInfo(ctx context.Context, r im.GroupIDRequest) (im.RawResult, error)` | `POST /robot/group/getGroupInfo`；`{"groupId":1001}` | 返回原始 envelope；`GroupID` 必填。 |
| `Members` | `Members(ctx context.Context, r im.MemberListRequest) (im.RawResult, error)` | `POST /robot/group/memberList`；包含 `groupId`，可选 `recallType` | `GroupID` 必填；返回成员原始 JSON。 |
| `AddMembers` | `AddMembers(ctx context.Context, r im.MembersRequest) (im.RawResult, error)` | `POST /robot/group/addMembers`；包含 `groupId`、`memberList`、`agentIdList` | `GroupID` 和至少一种成员列表必填。 |
| `RemoveMembers` | `RemoveMembers(ctx context.Context, r im.MembersRequest) (im.RawResult, error)` | `POST /robot/group/removeMembers`；字段同 `AddMembers` | 同上。 |
| `UpdateName` | `UpdateName(ctx context.Context, r im.UpdateGroupNameRequest) (im.RawResult, error)` | `POST /robot/group/updateName`；`{"groupId":1001,"name":"新名称"}` | `GroupID`、`Name` 必填。 |
| `UpdateBulletin` | `UpdateBulletin(ctx context.Context, r im.UpdateBulletinRequest) (im.RawResult, error)` | `POST /robot/group/updateBulletin`；包含 `groupId`、`bulletin` | `GroupID`、`Bulletin` 必填。 |
| `SetSidebar` | `SetSidebar(ctx context.Context, r im.SidebarRequest) (im.RawResult, error)` | `PUT /im/group/sidebar`；包含 `groupId`、`sidebarLink`、`autoOpen`、`customSidebar` | `GroupID` 必填。 |
| `AddChatTab` | `AddChatTab(ctx context.Context, r im.AddChatTabRequest) (im.RawResult, error)` | `POST /robot/group/addChatTab`；包含 `chatId`、`tabName`、`tabLink` | `ChatID`、`TabName`、`TabLink` 必填。 |
| `UpdateMenuVisible` | `UpdateMenuVisible(ctx context.Context, r im.UpdateMenuVisibilityRequest) (im.RawResult, error)` | `POST /robot/group/updateMenuVisible`；包含 `groupId` 和 `customMenus:{"operationType":"show|hide","mainMenuKeys":[],"subMenuKeys":[]}` | `GroupID` 必填，`OperationType` 必须为 `show` 或 `hide`。 |
| `SupportAuth` | `SupportAuth(ctx context.Context, r im.GroupIDRequest) (im.RawResult, error)` | `POST /robot/group/supportAuth`；`{"groupId":1001}` | `GroupID` 必填。 |
| `CancelAuth` | `CancelAuth(ctx context.Context, r im.GroupIDRequest) (im.RawResult, error)` | `POST /robot/group/cancelAuth`；`{"groupId":1001}` | `GroupID` 必填。 |
| `SetManagers` | `SetManagers(ctx context.Context, r im.SetManagersRequest) (im.RawResult, error)` | `POST /im/group/managers/set`；包含 `groupId`、`userEmails`、`robotAgentIds`，两个数组都会发送 | `GroupID` 必填，管理员总数为 1 到 19。 |
| `ModifyUserRemark` | `ModifyUserRemark(ctx context.Context, r im.ModifyUserRemarkRequest) (im.RawResult, error)` | `POST /im/group/modifyUserRemark`；包含 `toUserId`、`groupId`、`remark`，邮箱会先拼接为 UUAP 前缀 | 群、用户标识和备注必填。 |

群变更都会校验 `context`、正数 ID 和源码声明的必填字段；平台非成功 envelope 为 `BusinessError`，无法解析为 `MalformedResponseError`。`RawResult.RawJSON()` 返回防御性拷贝。最小示例：

```go
result, err := client.Bot.IM.Group.GetInfo(ctx, im.GroupIDRequest{GroupID: 1001})
if err == nil { fmt.Println(string(result.RawJSON())) }
```

## Bot Robot：资料、菜单、快捷指令、回调

### 机器人资料与快捷指令

- `GetInfo(ctx context.Context) (robot.Result, error)`：用途是读取机器人资料；`POST /imRobot/detail`，JSON `{}`；返回 `robot.Result` 和原始 JSON；成功 envelope 为 `code=ok` 或 `errcode=0`。
- `GetShortcutCommands(ctx context.Context) (robot.Result, error)`：读取快捷指令；`POST /robot/commands/get`，JSON `{}`；返回原始 `robot.Result`。
- `SetShortcutCommands(ctx context.Context, commands []robot.ShortcutCommandGroup) (robot.Result, error)`：整体替换指令；`POST /robot/commands/set`，JSON `{"all_commands":[{"type":1,"commands":[{"name":"帮助","description":"查看帮助"}]}]}`。
- `AppendShortcutCommands(ctx context.Context, commands []robot.ShortcutCommandGroup) (robot.Result, error)`：追加指令；路径为 `POST /robot/commands/append`，JSON 与 `SetShortcutCommands` 相同。
- `GetUserFollowStatus(ctx context.Context, userIDs []string) ([]robot.FollowUser, error)`：查询 1 到 100 个用户；`POST /app/agent/isFollow`，JSON `{"userids":["u001"]}`；返回 `FollowUser{UserID, IsFollow, FollowTime}`。
- `IsUserFollowing(ctx context.Context, userID string) (bool, error)`：查询单个用户，内部复用上一个方法和同一路径；`userID` 必填，返回单个 `IsFollow`。

快捷指令的 `Type` 必须为 1 到 4，名称和描述各 1 到 100 个字符；空用户 ID、超过 100 个用户和空指令均为 `ConfigError`。业务错误为 `BusinessError`，结果的 `RawJSON()` 可保留完整响应。

```go
following, err := client.Bot.Robot.IsUserFollowing(ctx, "u001")
fmt.Println(following, err)
```

### 菜单

- `Get(ctx context.Context) (robot.MenuDefinitionResult, error)`：读取菜单；`GET /robot/menu/get`，无请求体；返回 `Menus []MenuItem`，典型 `{"errcode":0,"menus":[{"name":"帮助","action":{"dataType":"event","eventkey":"help"}}]}`。
- `Update(ctx context.Context, menus []robot.MenuItem) (robot.MenuUpdateResult, error)`：替换完整菜单；`POST /robot/menu/update`，JSON `{"menus":[...]}`；顶层至少 1 项、最多 20 项，子菜单最多 10 项，每项必须有名称且不能同时缺少 action 和 subMenus。

`MenuItem` 的 `Action` 由 `DataType`、可选 `EventKey` 和 `MenuLinkConfig` 组成；链接配置字段为 `pcUrl`、`pcBrowser`、`mobileUrl`、`mobileOpenType`、可选 `width`/`height`。非法菜单为 `ConfigError`，非零 `errcode` 为 `BusinessError`。

```go
result, err := client.Bot.IM.Menu.Update(ctx, []robot.MenuItem{{Name: "帮助", Action: &robot.MenuAction{DataType: "event", EventKey: "help"}}})
```

### UpdateCallbackURL

- 用途：一次性更新机器人回调配置。
- 签名：`UpdateCallbackURL(ctx context.Context, request robot.CallbackUpdateRequest) (robot.Result, error)`。
- 参数：`CallbackURL`、`Token`、`EncodingAESKey`、`ReceiveMsgState`、`EnableWebSocket` 均可选，但至少提供一个回调字段。
- 请求：`POST /imRobot/updateReCallUrl`；JSON 字段为 `recallUrl`、`token`、`encodingAesKey`、`receiveMsgState`、`enWebSocket`。
- 返回：`robot.Result`；典型成功 `{"errcode":0,"errmsg":"ok"}`。
- 错误：空更新为 `ConfigError`，非零业务码为 `BusinessError`。

```go
r, err := client.Bot.Robot.UpdateCallbackURL(ctx, robot.CallbackUpdateRequest{EnableWebSocket: 1})
```

## Bot Events：事件分发

入口为 `client.Bot.Events`，Webhook 和 WebSocket 共用同一个 dispatcher。

- `NewDispatcher(options events.Options) *events.Dispatcher`：创建 dispatcher，不联网；`Options` 可配置 `Observer`、`Diagnostics`、`OnError`、`Now`。
- `On(route string, handler events.Handler) error`：按注册顺序持续监听；`route` 非空，handler 非 nil。典型路由为 `private.text`、`group.text`、`event.message_summary_result`、`*`。
- `Once(route string, handler events.Handler) error`：注册一次性监听，第一次调用前移除；参数和 `On` 相同。
- `Off(route string, handler events.Handler) bool`：移除同一个函数值注册，返回是否移除。
- `Dispatch(ctx context.Context, route string, event events.Event) error`：发送已经标准化的事件，调用精确路由后再调用 `*`。
- `DispatchFrame(ctx context.Context, raw []byte) error`：解析 JSON 并自动识别 private/group/event/trigger 路由；`raw` 必须是 JSON 对象。
- `DispatchPayload(ctx context.Context, payload map[string]any, raw []byte) error`：用于传输层已解码的 payload，payload 和 raw 会复制后再交给 handler。
- `OnSummary(route string, options events.SummaryEventOptions, handler events.SummaryHandler) (func(), error)`：将摘要事件转换为 `SummaryEventResult`；返回幂等清理函数。`IncludeRaw` 为 true 才保留原始 payload。

事件 handler 签名为 `func(context.Context, events.Event) error`。`Event.Payload()`、`RawPayload()` 都返回防御性拷贝。解析失败返回 `*events.ParseError`，handler 错误通过 `OnError`/诊断回调报告。最小示例：

```go
handler := func(ctx context.Context, event events.Event) error {
	log.Println(event.Type, event.MessageType)
	return nil
}
if err := client.Bot.Events.On("group.text", handler); err != nil { log.Fatal(err) }
```

## Bot Webhook

### NewReceiver、Handle、Register

- `NewReceiver(options webhook.Options) (*webhook.Receiver, error)`：创建框架无关接收器，不联网。`Dispatcher` 必填；`CheckToken`、`EncodingAESKey` 用于验签/解密；时间、去重容量、最大 body 和 `Executor` 可选。
- `Service.NewReceiver(options webhook.Options) (*webhook.Receiver, error)`：同上，但自动使用 `client.Bot.Events` 和 Client 的诊断配置。
- `Receiver.Handle(ctx context.Context, request webhook.Request) webhook.Response`：处理原始 HTTP 请求；`Request.Body` 必须是网络收到的完整字节，不能先由框架解析。支持 `application/x-www-form-urlencoded` 和 `text/plain`，返回 `Status` 与 `Body`，失败时可能返回 400、413 或 503。
- `Receiver.Dispatcher() *events.Dispatcher`：取得共享 dispatcher，不联网。
- `Service.Register(ctx context.Context, registration webhook.Registration) (webhook.RegistrationResult, error)`：切换平台到 Webhook；`POST /imRobot/updateReCallUrl`，JSON `{"recallUrl":"https://example.test/callback","token":"token","encodingAesKey":"aes-key","receiveMsgState":1}`；要求绝对 HTTPS URL、Token 和 AES key 非空。

注册成功返回 `RegistrationResult{Code, Message, LogID}`，原始 JSON 可用 `RawJSON()` 获取；业务失败为 `BusinessError`。接收器默认同步执行 callback，配置 `Executor` 时，若 `Submit` 返回 false 会返回 503，让平台重试。默认 body 上限 20 MiB、验签时间容差和去重 TTL 均为 5 分钟。

```go
receiver, err := client.Bot.Webhook.NewReceiver(webhook.Options{CheckToken: "token", EncodingAESKey: "aes-key"})
if err != nil { log.Fatal(err) }
resp := receiver.Handle(ctx, webhook.Request{Method: http.MethodPost, Headers: headers, Body: body})
```

## Bot WebSocket

- `Service.NewSession(options websocket.SessionOptions) (*websocket.Session, error)`：校验并创建重连会话，不联网；默认由 Client 创建 endpoint allocator、dialer 和 WebSocket callback registrar。`Dispatcher` 可省略，自动使用共享事件分发器。
- `Service.Register(ctx context.Context, callbackToken string) error`：同步切换 WebSocket 回调模式；`POST /imRobot/updateReCallUrl`，JSON `{"enWebSocket":1,"receiveMsgState":1,"token":"32位小写十六进制"}`；callback token 必须正好 32 位小写十六进制。
- `NewEndpointAllocator(options websocket.EndpointOptions) (websocket.EndpointAllocator, error)`：创建独立 endpoint 分配器，不联网；实际分配时 `POST https://<gateway>/open/ws/endpoint`，JSON `{"app_key":"...","app_secret":"..."}`，返回一次性 `Endpoint{URL, Config}`。不要持久化或打印 URL。
- `Session.WaitRegistration(ctx context.Context) error`：等待自动注册结果；关闭自动注册时立即返回 nil。
- `Session.State() websocket.State`：读取当前状态；常见值为 `disconnected`、`connecting`、`connected`。
- `Session.Connect(ctx context.Context) error`：分配 endpoint、建立连接并等待连接阶段完成；可并发调用，调用会合并到一次尝试。
- `Session.Disconnect(ctx context.Context) error`：主动断开当前 generation 并取消重连；之后可重新 Connect。
- `Session.SendFrame(ctx context.Context, frame *websocket.Frame) error`：发送 protobuf frame；会复制 frame，必须已连接。
- `Session.SendData(ctx context.Context, payload any) error`：把 payload JSON 编码为 DATA frame；必须已连接，payload 为 nil 时编码为 `{}`。
- `EncodeFrame`/`DecodeFrame`：确定性 protobuf 编解码；`CloneFrame`：防御性复制；`EncodePayload`/`DecodePayload`：开放 JSON payload 编解码，解码大整数为 `json.Number`。

典型连接顺序如下；`AutoRegister` 默认 true，仍应等待注册结果后再宣告 ready：

```go
session, err := client.Bot.WebSocket.NewSession(websocket.SessionOptions{})
if err != nil { log.Fatal(err) }
if err = session.Connect(ctx); err != nil { log.Fatal(err) }
if err = session.WaitRegistration(ctx); err != nil { log.Fatal(err) }
err = session.SendData(ctx, map[string]any{"type": "ping"})
defer session.Disconnect(context.Background())
```

连接阶段错误为 `*websocket.SessionError` 或 `*websocket.EndpointError`；常见 category 包括 `not_connected`、`queue_full`、`invalid_context`、`timeout`。HTTP endpoint 非成功、回调注册业务失败分别按 endpoint/session 错误或 `BusinessError` 处理。

## User API

User 服务通过 `infoflow.Config.User` 配置 Robot2C/UGate 身份，入口为 `client.User`。大多数返回类型为 `RawResult`，其 `Data` 是 SDK 提取的 data 节点，`RawJSON()` 保留完整响应。

### User IM

- `GetLatestContacts(ctx context.Context, r userim.LatestContactsRequest) (userim.LatestContactsResult, error)`：分页读取最近联系人；反复 `POST /im/get_latest_contacts`，JSON 从 `{"timestamp":0,"page_start":0}` 开始，以响应 timestamp 继续，`MaxPages` 默认 10，`Limit` 为 0 表示不限制，`IncludeRaw` 保存原始页。返回去重后的 `Contacts{ID,Type,Name,Raw}` 和数量文本；业务继续码为 210。
- `CreateSummary(ctx context.Context, r userim.CreateSummaryRequest) (userim.SummaryResult, error)`：创建消息摘要任务；`POST /im/robot/summary`，JSON `{"chatId":"1001","chatType":2,"startTime":1700000000000,"endTime":1700003600000}`；`ChatID`、`ChatType`（字符串 `1`、`2` 或 `7`）、递增毫秒窗口必填，返回 `RequestID`。
- `ImportSummary(ctx context.Context, r userim.ImportSummaryRequest) (userim.SummaryResult, error)`：导入/查询摘要任务；`POST /im/importMsgSummary`，body 包含字符串形式 `startQueryTime`、`endQueryTime` 以及可选 `topicType`、`intent`、`unreadType`；时间窗口必填，`topicType` 只能为 `1`/`2`，`unreadType` 只能为 `1`，intent 最多 50 字符。

```go
contacts, err := client.User.IM.Message.GetLatestContacts(ctx, userim.LatestContactsRequest{Limit: 20, IncludeRaw: true})
```

### User Calendar

- `CreateEvent(ctx context.Context, r usercalendar.CalendarRequest) (usercalendar.RawResult, error)`：创建日程；`POST /v1/calendar/events/v4`，body 为 `r.Body`，必须非空。
- `UpdateEvent(ctx context.Context, r usercalendar.CalendarRequest) (usercalendar.RawResult, error)`：更新日程；`POST /v1/calendar/events/v4/update`，将 `EventID` 拼入 body 的 `eventId`，EventID 必填。
- `DeleteEvent(ctx context.Context, r usercalendar.CalendarRequest) (usercalendar.RawResult, error)`：删除日程；`GET /v1/calendar/events/v4/delete?eventId=<id>`，EventID 必填。
- `GetEvent(ctx context.Context, r usercalendar.CalendarRequest) (usercalendar.RawResult, error)`：读取日程；`GET /calendar/openUGate/api/v1/events?eventId=<id>`，使用 Calendar/UGate base URL，EventID 必填。
- `QueryMyMeetingDetail(ctx context.Context, r usercalendar.MeetingListRequest) (usercalendar.RawResult, error)`：查询我的会议详情；`POST /workflow/api/meeting/inner/listall`，body 由会议查询字段拼接。
- `GetFreeBusy(ctx context.Context, r usercalendar.FreeBusyRequest) (usercalendar.RawResult, error)`：查询忙闲；`POST /v1/calendar/freebusy`，JSON `{"startTime":1700000000000,"endTime":1700003600000,"emails":["a@example.com"]}`；时间递增且 emails 非空。
- `QuerySchedule(ctx context.Context, r usercalendar.FreeBusyRequest) (usercalendar.RawResult, error)`：查询日程，当前实现复用 `GetFreeBusy`，路径和请求完全相同。

```go
result, err := client.User.Calendar.GetFreeBusy(ctx, usercalendar.FreeBusyRequest{StartTime: start, EndTime: end, Emails: []string{"a@example.com"}})
```

### User Meeting

- `ListMeetings(ctx context.Context, r usermeeting.ListRequest) (usermeeting.RawResult, error)`：分页列出会议；`POST /workflow/api/meeting/inner/listall`，JSON 字段为 `beginTime`、`endTime`、`timeZone`、`pageSize`、`showEnd`、`showCalendar`、`pageNumber`、`filterTypes`、`filterItems`。`BeginTime`、`TimeZone`、正数 `PageSize`/`PageNumber` 必填；数字时区字符串会拼接为 JSON 数字。
- `FetchASR(ctx context.Context, eventID string) (usermeeting.RawResult, error)`：获取会议 ASR；`POST /calendar/openUGate/api/v1/fetchasr`，JSON `{"eventId":"event-1"}`。
- `FetchAIGC(ctx context.Context, eventID string) (usermeeting.RawResult, error)`：获取会议 AIGC；`POST /calendar/openUGate/api/v1/fetchaigc`，JSON 同上。
- `FetchLinkInfo(ctx context.Context, eventID string) (usermeeting.RawResult, error)`：获取会议链接；`POST /calendar/openUGate/api/v1/fetchLinkInfo`，JSON 同上。
- `CallMeeting(ctx context.Context, r usermeeting.CallRequest) (usermeeting.RawResult, error)`：发起会议；`POST /calendar/openUGate/api/v1/callMeeting`，JSON `{"subject":"例会","inviteUsers":["a@example.com"],"startRecord":false,"startAigc":false}`；Subject 和 InviteUsers 必填。

```go
meetings, err := client.User.Meeting.ListMeetings(ctx, usermeeting.ListRequest{BeginTime: start, TimeZone: "8", PageSize: 20, PageNumber: 1})
```

### UserAuthorization

- `List(ctx context.Context, r userauthorization.ListRequest) (userauthorization.Result, error)`：查询授权关系；`GET /robot2c/auth/list`，可选 query `instanceId`、`status`、`st`、`pageSize`、`pageToken`。
- `Grant(ctx context.Context, r userauthorization.GrantRequest) (userauthorization.Result, error)`：授予权限；`POST /robot2c/auth/grant`，JSON `{"instanceId":"instance-1","user":"u001","permissions":["calendar.read"],"expiredDays":30}`；InstanceID、User、Permissions、正数 ExpiredDays 必填。
- `Revoke(ctx context.Context, r userauthorization.RevokeRequest) (userauthorization.Result, error)`：撤销权限；`POST /robot2c/auth/revoke`，JSON `{"instanceId":"instance-1","user":"u001"}`；InstanceID、User 必填。

```go
r, err := client.UserAuthorization.List(ctx, userauthorization.ListRequest{InstanceID: "instance-1", PageSize: 20})
```

用户接口使用 UGate/Robot2C headers 和配置的独立 base URL；空 token、参数非法为 `ConfigError`，平台 envelope 的 `code`、嵌套业务码失败为 `BusinessError`，无法解析为 `MalformedResponseError`。涉及创建、更新、删除或发起会议的接口会改变真实资源，调用方应使用已获批准的目标并自行清理。

## 最小完整示例

```go
package main

import (
	"context"
	"fmt"
	"log"

	"icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk"
)

func main() {
	client, err := infoflow.NewClient(infoflow.Config{AppKey: "app-key", AppSecret: "app-secret"})
	if err != nil { log.Fatal(err) }
	r, err := client.Bot.IM.Message.SendToUser(context.Background(), "user-id", "hello")
	if err != nil { log.Fatal(err) }
	fmt.Println(r.MessageKey)
}
```

更完整的事件、Webhook、WebSocket 和错误处理流程见 [README](README.md)；验证命令和安全线上 smoke 边界见 [测试指南](docs/TESTING.md)。
