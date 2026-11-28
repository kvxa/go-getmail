# go-getmail

跨 IMAP 与 SMTP 服务器实时监听、过滤与分拣转发邮件的 Go 守护进程。

[![CI](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml)
[![Publish Docker image](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml)
[![Release](https://img.shields.io/github/v/release/kvxa/go-getmail?label=release&logo=github)](https://github.com/kvxa/go-getmail/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/kvxa/go-getmail)](go.mod)
[![License](https://img.shields.io/github/license/kvxa/go-getmail)](LICENSE)

简体中文 | [English](README.en.md)

---

`go-getmail` 通过 IMAP `IDLE` 监听源邮箱，按两阶段规则筛选邮件，支持投递至目标 IMAP 文件夹或通过当前邮箱 SMTP 原样自动转发至目标收件地址。

## 功能概览

- 实时监听与冷静期：使用 IMAP `IDLE` 接收源邮箱变动通知，等待 `HandleDelay` 秒后再执行同步，预留源端服务端规则执行时间。
- 两阶段过滤与分拣：第一阶段通过源端 `IMAP SEARCH` 预筛候选 UID；第二阶段解析邮件头（支持 UTF-8、GBK、GB18030、Big5 等 RFC 2047 编码）并执行 YAML 规则链，支持投递目标 IMAP 文件夹、SMTP 自动转发、原位跳过、源端归档或删除。
- Gmail 风格原样 SMTP 转发：在保留原始邮件头、DKIM 签名与 MIME 正文附件字节不变的前提下前置写入 `Resent-*`、`X-Forwarded-To` 与 `X-Forwarded-For` 头，内置转发环路检测，并可选开启 `RewriteFrom` 适配强制校验 `From` 头的 SMTP 服务端。
- 原位保留与跳过游标：`skip` 动作及转发规则 `SourceAction: keep` 均通过 `BODY.PEEK` 保留源邮件未读状态，并在当前 `UIDVALIDITY` 周期内记录 UID，后续变更不重复扫描。
- 自动建夹与回退：目标分拣文件夹或源端归档文件夹不存在时自动创建；源服务器不支持 RFC 6851 `MOVE` 扩展时，自动回退为 `UID COPY + STORE \Deleted + EXPUNGE`。
- 监控与告警：暴露 Prometheus `/metrics` 及 `/healthz`、`/readyz`、`/health` 探针，支持钉钉加签机器人与 Telegram Bot 故障告警、冷却抑制和恢复通知。
- 认证协议：支持 IMAP TLS、SMTP 隐式 TLS（`465`）与 `STARTTLS`（`587`）下的 `PLAIN`/`LOGIN` 密码登录，以及基于 `go-modernauth` 与 Home Assistant MQTT 的 XOAUTH2 认证。

## 项目结构

```text
├── LICENSE                        <- GNU AGPL v3 许可证
├── Makefile                       <- 构建、测试、静态检查与镜像打包入口
├── Dockerfile                     <- 多阶段容器构建配置（非 root 运行）
├── README.md                      <- 简体中文主文档
├── README.en.md                   <- 英文文档
├── go.mod                         <- Go 模块定义与依赖版本
├── go.sum                         <- 依赖校验和锁定文件
│
├── .github
│   └── workflows
│       ├── ci.yml                 <- 持续集成：静态检查、竞态测试与构建验证
│       ├── docker.yml             <- 容器镜像构建与推送工作流
│       └── release.yml            <- 版本发布与二进制打包工作流
│
├── configs
│   └── go-getmail.example.yaml    <- 示例配置文件
│
├── cmd
│   └── go-getmail
│       ├── main.go                <- 程序入口、信号处理与服务编排
│       └── process_test.go        <- 进程探针与 SIGTERM 退出集成测试
│
└── internal
    ├── config                     <- 配置加载、环境变量绑定、单账号继承与启动校验
    │   ├── config.go
    │   └── config_test.go
    │
    ├── filter                     <- 两阶段邮件过滤引擎
    │   ├── search.go              <- 第一阶段：IMAP SearchCriteria 构造与校验
    │   ├── rule.go                <- 第二阶段：RFC 2047 头解码与 YAML 规则求值
    │   ├── cursor.go              <- 绑定 UIDVALIDITY 的原位跳过 UID 集合
    │   └── filter_test.go         <- 搜索条件、编码解码、规则与游标单元测试
    │
    ├── mail                       <- IMAP/SMTP 会话、IDLE 循环与搬运流水线
    │   ├── account.go             <- 账号原子状态机、防抖计时与重连循环
    │   ├── imap.go                <- TLS/XOAUTH2 连接、分拣投递与源端清理
    │   ├── smtp.go                <- SMTP 会话、原样转发信头构造与环路防护
    │   ├── account_notify.go      <- 账号故障计数、冷却抑制与恢复通知
    │   └── mail_test.go           <- 内存 IMAP/SMTP 服务端端到端集成测试
    │
    ├── notify                     <- 告警通知通道
    │   ├── notify.go              <- 钉钉加签 Webhook 与 Telegram Bot 客户端
    │   └── notify_test.go         <- 签名、多通道容错与超时单元测试
    │
    └── observability              <- 指标采集与健康探针
        ├── collector.go           <- Prometheus 采集器
        ├── health.go              <- /healthz、/readyz、/health 路由实现
        └── observability_test.go  <- 指标对比与并发读写竞态测试
```

## 处理流程

每个账号在独立协程内按四步执行：

1. 监听与防抖：收到邮箱更新后启动 `HandleDelay` 计时器，窗口期内的新更新会重置计时器；同步执行期间到达的更新标记为 `pending`，在当前轮次结束后立即补跑。
2. 服务端预筛（`Search`）：在源邮箱执行 `UID SEARCH`（默认排除 `\Deleted`），并过滤当前 `UIDVALIDITY` 下已记录为 `skip` 的 UID。
3. 规则求值（`Filter`）：配置了 `Filter` 时，先对候选 UID 拉取 `BODY.PEEK[HEADER]`、`FLAGS` 和 `RFC822.SIZE`，按顺序匹配 `Filter.Rules`，输出每封邮件的处置动作。
4. 正文投递与源端清理：对命中 `forward` 的 UID 拉取 `BODY.PEEK[]`，按规则投递至目标 IMAP 文件夹、通过当前邮箱 SMTP 转发至 `ForwardTo` 收件人或同时投递两侧，完成后按规则 `SourceAction` 或账号 `DeleteSource` 保留、归档或删除源邮件；其余邮件按规则执行原位跳过、源端归档或删除。

## 安装与运行

预编译发布包与容器镜像均支持 `amd64` 与 `arm64` 架构；本地编译要求 Go `1.24+`：

```bash
# 编译二进制至 ./bin/go-getmail
make build

# 或直接通过 Go 工具链安装
go install github.com/kvxa/go-getmail/cmd/go-getmail@latest
```

复制示例配置并启动进程：

```bash
cp configs/go-getmail.example.yaml ./go-getmail.yaml
./bin/go-getmail ./go-getmail.yaml
```

未指定配置文件路径参数时，程序依次查找 `/etc/go-getmail/go-getmail.yaml`、`$HOME/.go-getmail/go-getmail.yaml`、`$HOME/go-getmail.yaml` 和 `./go-getmail.yaml`。

使用 Docker 构建并运行容器：

```bash
docker build -t go-getmail:local .

docker run -d \
  --name go-getmail \
  --restart unless-stopped \
  -p 9090:9090 \
  -v $(pwd)/go-getmail.yaml:/data/go-getmail.yaml:ro \
  -e HANDLE_DELAY=5 \
  go-getmail:local
```

## 配置说明

完整配置模板见 [go-getmail.example.yaml](configs/go-getmail.example.yaml)。同步与过滤参数均支持在顶层定义全局默认值，并在单个 `Accounts` 条目内覆盖。

### 基础与运行参数

| 参数 | 默认值 | 单账号覆盖 | 环境变量 | 说明 |
| :--- | :--- | :---: | :--- | :--- |
| `DeleteSource` | `true` | 支持 | `DELETE_SOURCE` | 转发后删除源邮件；设为 `false` 时移入 `ArchiveMailbox` |
| `ArchiveMailbox` | `"Archive"` | 支持 | `ARCHIVE_MAILBOX` | 源端归档文件夹名，缺失时自动创建 |
| `ReconnectDelay` | `30` | 支持 | `RECONNECT_DELAY` | 断线或报错后的重连间隔秒数（下限 `1` 秒） |
| `HandleDelay` | `5` | 支持 | `HANDLE_DELAY` | 邮箱更新后的等待秒数；设为 `0` 立即处理 |
| `PreserveInternalDate` | `false` | 支持 | `PRESERVE_INTERNAL_DATE` | 投递时保留源邮件 `INTERNALDATE`；设为 `false` 使用当前时间 |
| `Search` | 空 | 支持 | - | 第一阶段源端 `IMAP SEARCH` 条件 |
| `Filter` | 空 | 支持 | - | 第二阶段客户端 YAML 过滤规则链 |
| `Logging.Level` | `"info"` | 否 | `LOG_LEVEL` | 日志级别：`debug`、`info`、`warn`、`error` |
| `Metrics.ListenAddress` | 空 | 否 | `METRICS_LISTEN_ADDRESS` | 指标与探针监听地址，如 `":9090"` |

### 告警参数 (`Notify`)

| 参数 | 默认值 | 环境变量 | 说明 |
| :--- | :--- | :--- | :--- |
| `Notify.FailureThreshold` | `3` | `NOTIFY_FAILURE_THRESHOLD` | 触发连接失败告警所需的连续失败次数 |
| `Notify.CooldownSeconds` | `1800` | `NOTIFY_COOLDOWN_SECONDS` | 同类告警最小冷却秒数 |
| `Notify.DingTalk.WebhookUrl` | 空 | `DINGTALK_WEBHOOK_URL` | 钉钉机器人 Webhook 地址 |
| `Notify.DingTalk.Secret` | 空 | `DINGTALK_SECRET` | 钉钉机器人 HMAC-SHA256 加签密钥 |
| `Notify.Telegram.BotToken` | 空 | `TELEGRAM_BOT_TOKEN` | Telegram Bot Token |
| `Notify.Telegram.ChatId` | 空 | `TELEGRAM_CHAT_ID` | Telegram 目标会话或频道 ID |
| `Notify.Telegram.ApiEndpoint` | `"https://api.telegram.org"` | `TELEGRAM_API_ENDPOINT` | Telegram Bot API 地址 |

### SMTP 自动转发参数 (`Accounts[].Source.SMTP`)

当账号下全部 `forward` 规则均通过 `ForwardTo` 走 SMTP 转发时，可省略 `Target` 配置块。

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `Server` | 空 | 当前邮箱 SMTP 服务器地址（`host:port`），如 `smtp.example.com:465` 或 `:587` |
| `Username` | 继承 `Source.IMAP.Username` | SMTP 登录用户名 |
| `Password` | 继承 `Source.IMAP.Password` | SMTP 登录密码（未单独指定密码与 `Provider` 时继承） |
| `Provider` | 继承 `Source.IMAP.Provider` | XOAUTH2 认证提供方名称 |
| `From` | 继承 `Source.SMTP.Username` | SMTP 信封 `MAIL FROM` 与 `Resent-From` 发件地址（用户名非邮箱格式时必填） |
| `TLSMode` | `"auto"` | 加密模式：`auto`（`465` 端口使用隐式 TLS，其余端口使用 `STARTTLS`）、`tls`、`starttls`、`none` |
| `RewriteFrom` | `false` | 设为 `true` 时将邮件头 `From` 改写为当前邮箱地址，并将原发件人写入显示名、`X-Original-From` 与 `Reply-To` |

### 凭据环境变量占位符

以下配置字段支持在 YAML 中使用 `${ENV_VAR}` 占位符从环境变量注入敏感信息，便于将配置文件纳入 Git 管理并在 Docker 或 Portainer 中单独维护凭据：

- `Accounts[].Source.IMAP` 与 `Accounts[].Target.IMAP` 的 `Server`、`Username`、`Password`、`Mailbox`
- `Accounts[].Source.SMTP` 的 `Server`、`Username`、`Password`、`From`
- 全局 `Filter` 与 `Accounts[].Filter` 的 `DefaultForwardTo`、`Rules[].ForwardTo`
- `Broker` 的 `URL`、`ClientID`、`Username`、`Password`
- `Rollbar` 的 `AccessToken`、`Environment`
- `Notify.DingTalk` 与 `Notify.Telegram` 的凭据与接口字段（未通过对应全局环境变量覆盖时）

占位符解析规则：
- 仅展开标准标识符形式的 `${VAR_NAME}`，不影响裸 `$` 字符及过滤规则中的正则锚点。
- 若密码或字符串本身包含字面量 `${VAR_NAME}`，使用 `$${VAR_NAME}` 转义。
- 引用的环境变量未设置或为空字符串时，程序启动阶段直接报错退出。

```yaml
Source:
  IMAP:
    Server: imap.source.example.com:993
    Username: ${WORK_SRC_USER}
    Password: ${WORK_SRC_PASSWORD}
    Mailbox: INBOX
```

### 过滤规则参数 (`Search` 与 `Filter`)

`Search` 块内所有已配置字段按逻辑与（`AND`）组合生成 `UID SEARCH` 指令：
- 标志条件：`Unseen`、`Seen`、`Flagged`、`Unflagged`、`Answered`、`Unanswered`、`WithFlags`、`WithoutFlags`
- 邮件头与文本：`From`、`To`、`Cc`、`Bcc`、`Subject`、`Header`（键值映射）、`Body`、`Text`
- 体积与时间：`Larger`、`Smaller`（字节数），`SinceAge`（时长如 `"168h"`），`Since`、`Before`（`YYYY-MM-DD` 或 RFC3339）

`Filter.Rules` 从上到下求值，执行首条命中规则的 `Action`；未命中任何规则时执行 `Filter.DefaultAction`（默认 `forward`），并可通过 `DefaultTargetMailbox`、`DefaultForwardTo`、`DefaultSourceAction`、`DefaultArchiveMailbox` 指定默认转发目标与源邮件处置方式：
- `forward`：
  - 设置 `ForwardTo` 时通过 `Source.SMTP` 原样转发至目标邮箱列表；设置 `TargetMailbox` 时投递至目标 IMAP 指定文件夹；两者同时设置时双路投递；两者均未设置时依次回退至 `Filter.DefaultForwardTo`、`Filter.DefaultTargetMailbox` 或账号 `Target.IMAP.Mailbox`。
  - 支持通过规则级 `SourceAction`（`keep`、`archive`、`delete`）覆盖账号 `DeleteSource`：`keep` 在源邮箱原位保留未读邮件并记录 `UIDVALIDITY` 游标；`archive` 移入规则 `ArchiveMailbox`（未指定时使用账号 `ArchiveMailbox`）；`delete` 标记 `\Deleted` 并执行 `Expunge`。
- `skip`（别名 `ignore`）：源邮件原位保留，记录 UID 至当前 `UIDVALIDITY` 游标集合。
- `archive`（别名 `move`）：将源邮件移入规则 `ArchiveMailbox`（未指定时使用账号 `ArchiveMailbox`）。
- `delete`（别名 `drop`、`discard`）：在源端标记 `\Deleted` 并执行 `Expunge`。

单条规则的 `Match` 默认对块内字段取逻辑与（`AND`），可通过 `All`、`Any`、`Not` 嵌套组合：
- 子串匹配（忽略大小写）：`From`、`To`、`Cc`、`Recipient`（覆盖 `To`、`Cc`、`Bcc`、`Delivered-To`、`X-Original-To`、`Envelope-To`）、`Subject`、`Headers`（值为 `""` 时仅判断该邮件头存在）
- 正则匹配（Go RE2）：`FromRegex`、`ToRegex`、`RecipientRegex`、`SubjectRegex`、`HeadersRegex`
- 标志与体积：`HasFlags`、`NotFlags`、`Larger`、`Smaller`

```yaml
Accounts:
  - Name: Inbox Router
    DeleteSource: false
    ArchiveMailbox: Forwarded
    Search:
      Unseen: true
      SinceAge: "168h"
      Smaller: 26214400
    Filter:
      DefaultAction: skip
      Rules:
        - Name: drop-spam
          Match:
            Headers:
              X-Spam-Flag: "YES"
          Action: delete
        - Name: archive-promotions
          Match:
            Any:
              - Headers:
                  List-Unsubscribe: ""
              - SubjectRegex: "(?i)(newsletter|推广|退订)"
          Action: archive
          ArchiveMailbox: Promotions
        - Name: route-bills
          Match:
            SubjectRegex: "(?i)(invoice|账单|电子发票)"
          Action: forward
          TargetMailbox: Finance/Bills
        - Name: smtp-forward-codes
          Match:
            SubjectRegex: "(验证码|verification code|动态口令)"
          Action: forward
          ForwardTo:
            - user@target.example.com
          SourceAction: keep
    Source:
      IMAP:
        Server: imap.source.example.com:993
        Username: user@source.example.com
        Password: app-password
        Mailbox: INBOX
      SMTP:
        Server: smtp.source.example.com:465
    Target:
      IMAP:
        Server: imap.target.example.com:993
        Username: user@target.example.com
        Password: app-password
        Mailbox: INBOX
```

## 监控与探针

设置 `Metrics.ListenAddress` 后，HTTP 服务在同一监听地址提供以下接口：
- `GET /healthz`：存活探针，运行中返回 `200`，停机阶段返回 `503`。
- `GET /readyz`：就绪探针，全部账号处于 `connected`、`watching` 或 `handling` 状态时返回 `200`，否则返回 `503`。
- `GET /health`：返回各账号状态与处理计数的 JSON 快照。
- `GET /metrics`：暴露 `mail_account_state`、`mail_account_state_info`、`mail_account_messages_total` 与 `mail_account_filter_actions_total{name,action}`。

## 开发命令

```bash
make help          # 列出全部目标命令
make fmt           # 格式化 Go 源码
make vet           # 运行 go vet 静态分析
make test          # 运行单元与集成测试
make race          # 开启竞态检测运行全部测试
make check         # 依次执行 vet 与 race
make build         # 编译 ./bin/go-getmail
make docker-build  # 构建本地容器镜像
```

## 致谢与许可证

核心 IMAP 协议支持基于 [@emersion](https://github.com/emersion) 的 [`go-imap`](https://github.com/emersion/go-imap) 与 [`go-imap-idle`](https://github.com/emersion/go-imap-idle)，原始项目由 Marc Hoersken（[`mback2k/go-getmail`](https://github.com/mback2k/go-getmail)）创建。

本项目依据 GPLv3 第 13 条兼容条款，整体采用 [GNU Affero General Public License v3.0](LICENSE) 许可证发布。
