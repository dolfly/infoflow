# 厂内安装与环境

> 本文件只保留在 iCode 主干，不随 GitHub 镜像和公开文档站发布。

## 环境变量

```bash
go env -w GO111MODULE=on
go env -w GOPROXY=https://goproxy.baidu-int.com
go env -w GOPRIVATE=*.baidu.com
```

- `GOPROXY=https://goproxy.baidu-int.com` 只用于代理与缓存外部第三方依赖。
- `GONOPROXY` / `GOPRIVATE=*.baidu.com` 让 `icode.baidu.com` 模块绕过代理，直接按 iCode
  的 go meta 协议解析并拉取；厂内 goproxy 里没有内部模块（走代理会 404）。
- 因此不存在“把本模块上传到 goproxy”的步骤，也不存在厂内 Go 私服 artifact。
- `GONOSUMDB=*` 用于屏蔽尚未支持 sumdb 索引的内部库，可选。

仓库内 `go.env` 提供等价的厂内环境，Makefile 通过 `GOENV` 使用它。`go.env` 和
`ci.yml` 属于 iCode 侧配置，发布 GitHub 镜像时会被排除。

## 安装

```bash
go get icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk@vX.Y.Z
```

也可以写进 `go.mod`：

```text
require icode.baidu.com/baidu/baidu-hi/infoflow-go-sdk vX.Y.Z
```

## 相关文档

- [发布说明](RELEASE.md)
- [控制面回归与 smoke](REGRESSION.md)
