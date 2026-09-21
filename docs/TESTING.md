# Go SDK 测试指南

本仓库的验证分为三层：

1. 本地 Go 测试和静态检查：确定性执行，不应发起网络请求。
2. 控制面回归运行器：执行解析后的测试计划，输出脱敏证据到 SDK 源码树之外。
3. 安全线上 smoke：唯一允许使用经 owner 批准的线上凭据或目标的层级，由 `open-api-spec` 协调；普通单元测试不能打开这些 gate。

## 本地检查

使用 `GOTOOLCHAIN=local`，避免检查过程静默下载其他 toolchain。仓库契约支持 Go 1.25.x 和 1.26.x；准备发布时应使用每个受支持的 toolchain 执行：

```bash
GOTOOLCHAIN=local go test ./...
GOTOOLCHAIN=local go vet ./...
GOTOOLCHAIN=local go test -race ./...
GOTOOLCHAIN=local go test ./... -cover
git diff --check
```

`gofmt -l .` 应无输出。修改 Go 源码时，测试前格式化修改文件：

```bash
gofmt -w path/to/changed.go path/to/changed_test.go
```

根目录的可执行示例也由 `go test ./...` 覆盖：

- `example_test.go:ExampleNewClient` 验证最小 Client 创建路径。
- `example_test.go:ExampleConfigError` 验证 typed configuration error。

`README.md` 只保留安装、最小可运行示例和常见问题；L1 Client、事件 dispatcher、
Webhook、WebSocket、可观测性和 typed error 的完整示例见
[API_REFERENCE.md](API_REFERENCE.md)。

## 提交与代码规范

提交变更前请遵循仓库的 patch 与质量检查要求：改动 Go 源码后先格式化再执行上面的本地
检查，保持 `git diff --check` 无输出，并在 Go 1.25.x 和 1.26.x 两个受支持工具链上执行。
Go 编码约定见[百度 Go 编码规范](https://ku.baidu-int.com/d/AD4lVjdO8PfAC6)。

## 回归测试

回归 adapter 消费 resolved plan。先从控制面测试目录生成计划，再将结果写到仓库外的证据路径：

```bash
CONTROL_PLANE=/path/to/open-api-spec
PLAN=/tmp/infoflow-go-dev-plan.json
OUT=/tmp/infoflow-go-regression-result.json

node "$CONTROL_PLANE/tools/resolve-tests.js" \
  --change <change-id> \
  --sdk go \
  --suite dev-targeted \
  --out "$PLAN" \
  --format json

make regression-test PLAN="$PLAN" OUT="$OUT"
```

计划和输出路径必须是绝对路径。adapter 会校验测试计划、`.sdk-test/adapter.json`，只运行所需 capability 的映射检查，并输出 `passed` 或 `blocked` 及脱敏证据。缺少计划、required adapter 未映射、检查失败或结果缺失都属于验证阻塞；不能把部分回归运行描述为可发布。

## 真实 smoke（控制面归口）

真实服务 smoke 由控制面（`open-api-spec`）唯一归口，SDK 仓库不再包含连真实服务的
smoke 实现，也不再有 SDK-local adapter 或实时 smoke 命令。统一入口是控制面的
`tools/run-smoke.sh`，suite 选择、执行顺序与证据位置以控制面 smoke 文档为准：

```bash
CONTROL_PLANE=/absolute/path/to/open-api-spec
"$CONTROL_PLANE/tools/run-smoke.sh" <change-id> go <smoke-id>
```

runner 注入统一凭据（`smoke.env`）、run ID、批准的群别名和请求间隔，拒绝输出中的
敏感值，只把标准化证据持久化到控制面 `.runs/**` matrix 与 resource-ledger。
SDK Worker 在自己的 `.runs/<change-id>/go/result.json` 记录 smoke 证据或显式
blocked/waived；Team Lead 负责跨语言编排与聚合门禁。

## 实时 smoke

实时 smoke（通常先 Webhook、再 WebSocket）是独立 gate，由控制面 coordinator 按顺序
执行，验证 endpoint 分配、连接、心跳、回调注册、事件分发、ACK、重连、断开和恢复等
阶段。它不能替代确定性的 `go test`，而是带外部状态的实时协议检查。Webhook 模式要求
owner 批准的 HTTPS callback URL、token、AES key 和监听地址；恢复路径与
`INFOFLOW_REALTIME_SMOKE_FINAL_MODE=websocket` owner waiver 语义由控制面套件执行
并记录。

## 统一 smoke 环境

共享环境文件由控制面仓库维护：

```text
/path/to/open-api-spec/smoke.env
```

只在需要执行 smoke 的 shell 或 runner 中加载，不能打印、提交或把值复制到证据：

```bash
set -a
. /path/to/open-api-spec/smoke.env
set +a
```

该文件是 app credentials、批准的 robot/group 身份、安全 member 或 callback 输入和可选 cleanup 控制的来源。runner 可以把 `INFOFLOW_NODE_TEST_GROUP_ID`、`INFOFLOW_PYTHON_TEST_GROUP_ID` 等语言别名映射为子进程使用的通用变量；不要为同一凭据再创建 SDK 私有环境文件。

## 清理与阻塞边界

每个线上 case 都必须声明资源是创建、修改、保留还是清理。清理是结果的一部分：

- 创建的 disposable resource 必须在 case 标记 `passed` 前恢复或删除。
- 选择性保留的 case 必须显式报告 `observation_retained`，不能发明不存在的 cleanup 请求。
- cleanup 失败时立即停止批次，保留脱敏诊断，并报告 `cleanup_failed_needs_owner_attention` 或 adapter 更具体的状态。
- 如果 case 在创建资源前失败，应报告不需要 cleanup；不能对未创建的资源执行 disband、revoke 或 delete。
- 共享批准资源不能由每个 case 创建或解散，由 coordinator 管理 lease 和最终清理。

只有缺少凭据、owner 批准的目标或权限、网络/服务不可用、必需人工决策等外部前置条件才使用 `blocked`。代码、adapter、证据格式和普通测试失败必须修复后重跑。`local_validated` 表示本地检查通过但必需线上 smoke 尚未完成，不等于 `validated`；未执行的线上 smoke 必须在证据中保持 `not_run`、`blocked` 或 `deferred`。
