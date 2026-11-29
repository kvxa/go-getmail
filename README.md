# go-getmail

跨邮箱实时收信、规则分拣与自动转发守护服务。

[![CI](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml)
[![Publish Docker image](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml)
[![Release](https://img.shields.io/github/v/release/kvxa/go-getmail?label=release&logo=github)](https://github.com/kvxa/go-getmail/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/kvxa/go-getmail?logo=go)](go.mod)
[![License](https://img.shields.io/github/license/kvxa/go-getmail?logo=data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjAgMCAyNCAyNCIgZmlsbD0ibm9uZSIgc3Ryb2tlPSIjZmZmIiBzdHJva2Utd2lkdGg9IjIuMiIgc3Ryb2tlLWxpbmVjYXA9InJvdW5kIiBzdHJva2UtbGluZWpvaW49InJvdW5kIj48cGF0aCBkPSJNMTIgM3YxOCIvPjxwYXRoIGQ9Im0xOSA4IDMgOGE1IDUgMCAwIDEtNiAwelY3Ii8%2BPHBhdGggZD0iTTMgN2gxYTE3IDE3IDAgMCAwIDgtMiAxNyAxNyAwIDAgMCA4IDJoMSIvPjxwYXRoIGQ9Im01IDggMyA4YTUgNSAwIDAgMS02IDB6VjciLz48cGF0aCBkPSJNNyAyMWgxMCIvPjwvc3ZnPg%3D%3D)](LICENSE)

简体中文 | [English](README.en.md)

---

`go-getmail` 持续监听源邮箱新邮件，按 YAML 规则分拣并投递至目标邮箱文件夹或转发至指定收件地址，单实例支持多账号并发运行。

## 功能亮点

- 实时监听：源邮箱到达新邮件时即时触发同步。
- 规则分拣：按发件人、收件人、主题、邮件头或体积匹配规则，转发、跳过、归档或删除邮件。
- 双路投递：归入目标邮箱文件夹，或通过源邮箱原样转发至指定收件人。
- 邮箱认证：支持密码登录，内置 Microsoft Outlook（个人与 Microsoft 365）OAuth2 授权与自动续期。
- 监控告警：提供健康探针与 Prometheus 指标，通过钉钉机器人与 Telegram Bot 推送故障与恢复通知。

## 项目结构

配置说明见 [docs/configuration.md](docs/configuration.md)，架构与开发说明见 [docs/architecture.md](docs/architecture.md)：

```text
├── LICENSE                        <- GNU AGPL v3 许可证
├── Makefile                       <- 构建、测试与镜像打包入口
├── Dockerfile                     <- 多阶段容器构建配置
├── README.md                      <- 项目概览与快速开始
├── go.mod / go.sum                <- Go 模块定义与依赖锁定
│
├── configs
│   └── go-getmail.example.yaml    <- 示例配置模板
│
├── docs
│   ├── configuration.md           <- 配置参数、过滤规则与 OAuth2 认证指南
│   └── architecture.md            <- 架构流水线、监控指标与开发命令
│
├── cmd/go-getmail                 <- 服务主程序与 OAuth2 授权命令行入口
└── internal                       <- 核心功能包
```

## 安装

预编译发布包与容器镜像支持 `amd64` 与 `arm64`；源码编译要求 Go `1.24+`：

```bash
make build
# 或通过 Go 工具链安装
go install github.com/kvxa/go-getmail/cmd/go-getmail@latest
```

## 快速开始

1. 复制 [go-getmail.example.yaml](configs/go-getmail.example.yaml) 为 `./go-getmail.yaml`，或参考下方最小配置（支持 `${ENV_VAR}` 引用环境变量）：

```yaml
DeleteSource: false
ArchiveMailbox: Archive

Accounts:
  - Name: Mail Router
    Filter:
      DefaultAction: skip
      Rules:
        - Name: forward-codes
          Match:
            SubjectRegex: "(验证码|verification code)"
          Action: forward
          ForwardTo:
            - ${TARGET_EMAIL}
          SourceAction: keep
    Source:
      IMAP:
        Server: imap.source.example.com:993
        Username: ${SOURCE_USERNAME}
        Password: ${SOURCE_PASSWORD}
        Mailbox: INBOX
      SMTP:
        Server: smtp.source.example.com:465
```

2. 接入 Outlook 或 Microsoft 365 时，在宿主机或容器终端执行一次授权：

```bash
./bin/go-getmail auth -flow device -email your-account@outlook.com
```

3. 启动服务：

```bash
# 本地运行
./bin/go-getmail ./go-getmail.yaml

# Docker 运行
docker build -t go-getmail:local .
docker run -d \
  --name go-getmail \
  --restart unless-stopped \
  -p 9090:9090 \
  -v $(pwd)/go-getmail.yaml:/etc/go-getmail/go-getmail.yaml:ro \
  go-getmail:local
```

## 致谢与许可证

原始项目由 Marc Hoersken（[`mback2k/go-getmail`](https://github.com/mback2k/go-getmail)）创建，IMAP 支持基于 [@emersion](https://github.com/emersion) 开源组件。采用 [GNU Affero General Public License v3.0](LICENSE) 发布。
