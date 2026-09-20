# Go SDK 发布说明

本文说明 InfoFlow Go SDK 的发布途径：版本从哪里产生、消费者怎么取、Agent 做到哪一步、
人从哪一步接手。本文可脱离控制面仓库独立阅读。

事实来源：《1.3 百度内Go Module使用指南》
`https://ku.baidu-int.com/knowledge/HFVrC7hq1Q/9IaD11zSiz/a1zD7CMpKX/0dd43c1b6d1a49`
（goproxy、`GONOPROXY`/`GOPRIVATE`、icode go meta 协议），以及控制面正本
`open-api-spec/spec/sdk-release-channels.md` 的 Go 章节。

## 一句话结论

Go SDK 没有"上传包"这一步：**发布版本 = iCode 仓库上的一个 semver tag**。
消费者按 module path 直连 iCode 拉取；厂内 `goproxy.baidu-int.com` 只是外部依赖的
代理与缓存，不是发布目标。

## 发布流程

```text
人工合入 iCode CR
  -> master
  -> 人工打 tag：正式版 git tag vX.Y.Z / beta git tag vX.Y.Z-beta.N
     （git push origin <tag>）
  -> 消费者按 module path 解析并拉取
```

- 合入 CR 由人完成；Agent 的终点是 review handoff，不是合入。
- 打 tag 由人完成，tag 形态有两种：正式版 `vX.Y.Z`（如首发正式版 `v0.1.0`），
  beta 预发布 `vX.Y.Z-beta.N` / `vX.Y.Z-rc.N`（如 `v0.1.0-beta.1`）；仓库中没有也不
  需要发布脚本，没有 `publish` 流水线 profile。
- tag 推送成功即发布完成：没有上传步骤，没有私服 artifact，没有发布流水线触发。

## 模块与仓库布局

- module path / import path：`icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk`
- `go.mod` 位于仓库根目录，`module` 行等于上述路径；不额外建 `src/` 目录。
- `go.mod` 与 `go.sum` 随代码提交，消费者据此锁定版本。
- 仓库内 `go.env` 提供厂内等价环境（`GOPROXY=http://goproxy.baidu-int.com`、
  `GOPRIVATE=*.baidu.com`、`GO111MODULE=on`），Makefile 通过 `GOENV` 使用它。

## 消费者接入

```bash
go env -w GO111MODULE=on
go env -w GOPROXY=https://goproxy.baidu-int.com
go env -w GOPRIVATE=*.baidu.com
go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@vX.Y.Z
```

也可以直接写进 `go.mod`：

```text
require icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk vX.Y.Z
```

## goproxy 的定位

- `GOPROXY=https://goproxy.baidu-int.com` 只用于代理与缓存外部第三方依赖，
  让内部网络下的依赖下载更快更稳。
- `GONOPROXY` / `GOPRIVATE=*.baidu.com` 让 `icode.baidu.com` 模块绕过代理，
  直接按 iCode 的 go meta 协议解析并拉取；厂内 goproxy 里没有内部模块（走代理会 404）。
- 因此不存在"把本模块上传到 goproxy"的步骤，也不存在厂内 Go 私服 artifact。
- `GONOSUMDB=*` 用于屏蔽尚未支持 sumdb 索引的内部库，可选。

## 版本规则

- tag 形如 `vX.Y.Z`；Go 只把符合 semver 的 tag 当作版本，非 semver tag 不参与 `go get`。
- 已发布的 tag 不可重写：移动或覆盖 tag 会让消费者的 `go.sum` 与模块校验失败；
  需要修正时必须发新版本。
- 主版本 v2 起 module path 必须带 `/v2` 后缀，否则消费者无法解析该主版本。
- 未打 tag 时消费者拿到的是伪版本（pseudo-version），伪版本不构成发布事实。
- 回滚等价于发布新版本：`vX.Y.(Z+1)`，必要时 `vX.(Y+1).0`。

## 正式版 / beta 通道

Go 用 semver 预发布标识区分通道：两条通道共用同一个 iCode 仓库和同一个 module path，
靠 tag 区分，不做物理隔离，也不需要额外基础设施。

| 通道 | tag 形态 | 消费者入口 | 最新版解析 |
|-|-|-|-|
| 正式版 | `v0.1.0`（本仓库首发正式版）、`v0.2.0` | `go get <module>@v0.1.0` | `@latest` / `@upgrade` 命中 |
| beta | `v0.1.0-beta.1`、`v0.1.0-beta.2`、`v0.1.0-rc.1` | `go get <module>@v0.1.0-beta.1` | 存在正式版 tag 时不命中，必须显式指定 |

- beta 只在消费者显式指定版本时才拿得到：

  ```bash
  go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@v0.1.0-beta.1
  ```

- 只要存在正式版 tag，`@latest` / `@upgrade` 就不会选中 beta；只有全部 tag 都是预发布时，
  默认解析才可能落到 beta。
- `-beta.N`、`-rc.N` 都是合法的 semver 预发布标识，`v0.1.0-beta.1` 排序低于 `v0.1.0`。
- 预发布 tag 与正式版 tag 一样不可重写；需要修正时发新的 `-beta.N` 或新的正式版本。

## 人工边界

- SDK Worker / Agent 可以：写代码、跑本地验证、维护本文档与 handoff 证据。
- SDK Worker / Agent 不可以：创建或推送 tag、改 `go.mod` 的 module 路径、以"发布"为名
  修改版本号、触发任何发布动作。
- 由人决定并执行：版本号与发布时机、`git tag` / `git push origin <tag>`、
  `CHANGELOG.md` 与 release note、必要时流转 iCafe 卡片状态。
- 发布前人工确认项：tag 版本号与发布时机；`CHANGELOG.md` / release note 是否同步；
  若未来出现厂内 Go 模块镜像需求，需要重新评估本文档（当前平台事实来源中没有
  Go 私服上传途径）。
