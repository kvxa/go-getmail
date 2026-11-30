# 配置与认证指南

简体中文 | [English](configuration.en.md) | [返回首页](../README.md)

---

完整配置模板见 [go-getmail.example.yaml](../configs/go-getmail.example.yaml)。

## 配置文件加载顺序

命令行指定路径时（如 `go-getmail ./go-getmail.yaml`）直接读取该文件；未指定时依次查找 `go-getmail.yaml`：

1. `/etc/go-getmail/`
2. `$HOME/.go-getmail/`
3. `$HOME/`
4. `.`

## 基础与全局参数

同步与过滤参数可在顶层定义全局默认值，并在单个 `Accounts` 条目内覆盖。

| 参数 | 默认值 | 单账号覆盖 | 环境变量 | 说明 |
| :--- | :--- | :---: | :--- | :--- |
| `DeleteSource` | `true` | 支持 | `DELETE_SOURCE` | 转发后删除源邮件；`false` 时移入 `ArchiveMailbox` |
| `ArchiveMailbox` | `"Archive"` | 支持 | `ARCHIVE_MAILBOX` | 源端归档文件夹名，不存在时自动创建 |
| `ReconnectDelay` | `30` | 支持 | `RECONNECT_DELAY` | 断线或报错重连间隔秒数（下限 `1` 秒） |
| `HandleDelay` | `5` | 支持 | `HANDLE_DELAY` | 邮箱变动后的等待秒数；`0` 为立即处理 |
| `PreserveInternalDate` | `false` | 支持 | `PRESERVE_INTERNAL_DATE` | 投递目标 IMAP 时保留源邮件原始时间；`false` 使用当前时间 |
| `Search` | 空 | 支持 | - | 第一阶段源端 `IMAP SEARCH` 条件 |
| `Filter` | 空 | 支持 | - | 第二阶段客户端 YAML 过滤规则链 |
| `Logging.Level` | `"info"` | 否 | `LOG_LEVEL` | 日志级别：`debug`、`info`、`warn`、`error` |
| `Metrics.ListenAddress` | 空 | 否 | `METRICS_LISTEN_ADDRESS` | 指标与健康探针监听地址，如 `":9090"` |

## 告警通知参数 (`Notify`)

配置钉钉或 Telegram 后，连续连接失败达阈值、邮件处理报错及连接恢复时推送通知。

| 参数 | 默认值 | 环境变量 | 说明 |
| :--- | :--- | :--- | :--- |
| `Notify.FailureThreshold` | `3` | `NOTIFY_FAILURE_THRESHOLD` | 触发连接告警的连续失败次数 |
| `Notify.CooldownSeconds` | `1800` | `NOTIFY_COOLDOWN_SECONDS` | 同类告警最小冷却秒数 |
| `Notify.DingTalk.WebhookUrl` | 空 | `DINGTALK_WEBHOOK_URL` | 钉钉机器人 Webhook 地址 |
| `Notify.DingTalk.Secret` | 空 | `DINGTALK_SECRET` | 钉钉机器人 HMAC-SHA256 加签密钥 |
| `Notify.Telegram.BotToken` | 空 | `TELEGRAM_BOT_TOKEN` | Telegram Bot Token |
| `Notify.Telegram.ChatId` | 空 | `TELEGRAM_CHAT_ID` | Telegram 目标会话或频道 ID |
| `Notify.Telegram.ApiEndpoint` | `"https://api.telegram.org"` | `TELEGRAM_API_ENDPOINT` | Telegram Bot API 地址 |

## IMAP 与 SMTP 接入参数

全部 `forward` 规则均使用 `ForwardTo` 走 SMTP 转发时，可省略 `Target` 块。

### `Accounts[].Source.IMAP` 与 `Accounts[].Target.IMAP`

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `Server` | 必填 | IMAP 服务器地址（`host:port`），如 `imap.example.com:993` |
| `Username` | 必填 | 登录用户名或邮箱地址 |
| `Password` | 空 | 登录密码或应用专用密码 |
| `Mailbox` | 空 | 源端监听文件夹或目标端默认文件夹，如 `INBOX` |
| `Provider` | 空 | OAuth2 提供方（`microsoft`） |

### `Accounts[].Source.SMTP`

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `Server` | 空 | 源邮箱 SMTP 地址（`host:port`），如 `smtp.example.com:465` 或 `:587` |
| `Username` | 继承 `Source.IMAP.Username` | SMTP 登录用户名 |
| `Password` | 继承 `Source.IMAP.Password` | SMTP 登录密码（未单独指定密码与 `Provider` 时继承） |
| `Provider` | 继承 `Source.IMAP.Provider` | OAuth2 提供方，同账号继承 `Source.IMAP` 的 OAuth2 参数并共享续期 |
| `From` | 继承 `Source.SMTP.Username` | `MAIL FROM` 与 `Resent-From` 地址（用户名非邮箱格式时必填） |
| `TLSMode` | `"auto"` | `auto`（`465` 隐式 TLS，其余端口 `STARTTLS`）、`tls`、`starttls`、`none` |
| `RewriteFrom` | `false` | `true` 时将 `From` 改写为当前发件地址，原发件人保留在显示名与 `X-Original-From`，原 `Reply-To` 移入 `X-Original-Reply-To` |

## Outlook 个人与企业 OAuth2 认证

`Source.IMAP`、`Source.SMTP` 与 `Target.IMAP` 支持个人 Outlook（`outlook.com`、`hotmail.com`、`live.com`）与企业 Microsoft 365 的 OAuth2（`XOAUTH2`）认证。默认使用 Thunderbird 公共 `ClientID`（`9e5f94bc-e8a4-4e73-b8be-63364c29d753`）、`common` 租户及 `offline_access`、`IMAP.AccessAsUser.All`、`SMTP.Send` 权限。

### OAuth2 配置字段

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `Provider` | 空 | `microsoft`（别名 `outlook`、`office365`） |
| `TokenFile` | 空 | 本地 Token JSON 路径（`0600` 原子写入，持久化滚动更新的 `refresh_token`） |
| `RefreshToken` | 空 | 初始 `refresh_token`（可由环境变量注入，或作为 `TokenFile` 首次种子） |
| `ClientID` | Thunderbird 公共 ID | OAuth2 应用 Client ID，企业自建 Entra 应用可覆盖 |
| `ClientSecret` | 空 | 机密客户端密钥，公共客户端留空 |
| `Tenant` | `"common"` | Microsoft Entra 租户 ID 或域名 |
| `Scopes` | IMAP + SMTP + `offline_access` | 自定义 OAuth2 权限范围列表 |

### `go-getmail auth` 命令行授权

首次运行前在宿主机或容器终端（`docker exec -it` / Portainer Console）执行授权：

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-flow` | `"localhost"` | `localhost`（本地临时端口 PKCE 回调或粘贴 URL）、`device`（设备码）、`authcode`（粘贴 `nativeclient` URL） |
| `-email` | 空 | 无配置文件授权指定邮箱并输出 `RefreshToken` |
| `-account` | 空 | 仅授权配置文件中指定 `Name` 的账号 |
| `-token-file` | 空 | 指定或覆盖 Token JSON 保存路径 |
| `-print-refresh-token` | `false` | 保存 `TokenFile` 时同时打印 `RefreshToken` |
| `-test` | `false` | 授权后立即验证 IMAP 与 SMTP 登录 |
| `-client-id` / `-tenant` | 空 | `-email` 模式下覆盖 `ClientID` 或 `Tenant` |
| `-listen` | `"127.0.0.1:0"` | `-flow localhost` 本地监听地址 |

```bash
# 容器或无桌面环境获取 RefreshToken（用于环境变量注入）
go-getmail auth -flow device -email user@outlook.com

# 按配置文件授权写入 TokenFile，并验证 IMAP/SMTP 登录
go-getmail auth -flow device -test ./go-getmail.yaml

# 企业策略禁用设备码时，使用 authcode 流粘贴浏览器回调 URL
go-getmail auth -flow authcode -email user@company.com
```

企业租户限制第三方公共应用授权时，由租户管理员对 Thunderbird 应用 ID 授予同意，或配置自建应用的 `ClientID` 与 `Tenant`：

```yaml
Source:
  IMAP:
    Server: outlook.office365.com:993
    Username: ${OUTLOOK_USERNAME}
    Provider: microsoft
    RefreshToken: ${OUTLOOK_REFRESH_TOKEN} # 或 TokenFile: /data/tokens/outlook.json
    Mailbox: INBOX
  SMTP:
    Server: smtp.office365.com:587
```

## 凭据环境变量占位符

以下字段支持 `${ENV_VAR}` 占位符：

- `Accounts[].Source.IMAP` 与 `Accounts[].Target.IMAP`：`Server`、`Username`、`Password`、`Provider`、`ClientID`、`ClientSecret`、`Tenant`、`RefreshToken`、`TokenFile`、`Mailbox`
- `Accounts[].Source.SMTP`：`Server`、`Username`、`Password`、`Provider`、`ClientID`、`ClientSecret`、`Tenant`、`RefreshToken`、`TokenFile`、`From`
- 全局与单账号 `Filter`：`DefaultForwardTo`、`Rules[].ForwardTo`
- `Rollbar`：`AccessToken`、`Environment`
- `Notify.DingTalk` 与 `Notify.Telegram` 凭据与接口字段（未设置对应全局环境变量时）

解析规则：
- 仅展开合法变量名 `${VAR_NAME}`，裸 `$` 与正则锚点 `$` 保持不变。
- 字面量 `${VAR_NAME}` 写为 `$${VAR_NAME}`。
- 引用的环境变量未设置或为空时，启动阶段直接报错退出。

## 两阶段过滤规则 (`Search` 与 `Filter`)

### 第一阶段：服务端预筛 (`Search`)

已配置条件按 `AND` 组合生成 `UID SEARCH`（未显式指定 `\Deleted` 时默认排除已删除邮件）：

- 标志：`Unseen`、`Seen`、`Flagged`、`Unflagged`、`Answered`、`Unanswered`、`WithFlags`、`WithoutFlags`
- 头与正文：`From`、`To`、`Cc`、`Bcc`、`Subject`、`Header`（键值映射）、`Body`（列表）、`Text`（列表）
- 体积与时间：`Larger`、`Smaller`（字节），`SinceAge`（如 `"168h"`），`Since`、`Before`（`YYYY-MM-DD` 或 RFC3339）

### 第二阶段：客户端规则链 (`Filter`)

`Filter.Rules` 按顺序匹配解码后的邮件头，执行首条命中规则的 `Action`；未命中时执行 `DefaultAction`（默认 `forward`），支持 `DefaultTargetMailbox`、`DefaultForwardTo`、`DefaultSourceAction`、`DefaultArchiveMailbox`。

处置动作（`Action`）：
- `forward`：设置 `ForwardTo` 走 `Source.SMTP` 转发，设置 `TargetMailbox` 投递 `Target.IMAP`，同时设置则双路投递；均未设置时依次回退至 `DefaultForwardTo`、`DefaultTargetMailbox` 或 `Target.IMAP.Mailbox`。规则级 `SourceAction`（`keep`、`archive`、`delete`）可覆盖账号 `DeleteSource`。
- `skip`（`ignore`）：源邮件保留未读，当前周期跳过后续扫描。
- `archive`（`move`）：移入规则 `ArchiveMailbox`（缺省用账号 `ArchiveMailbox`）。
- `delete`（`drop`、`discard`）：在源端删除邮件。

匹配条件（`Match` 内默认取 `AND`，支持 `All`、`Any`、`Not` 嵌套）：
- 子串（忽略大小写）：`From`、`To`、`Cc`、`Recipient`（含 `To`、`Cc`、`Bcc`、`Delivered-To`、`X-Original-To`、`Envelope-To`）、`Subject`、`Headers`（值 `""` 仅判断存在）
- 正则（Go RE2）：`FromRegex`、`ToRegex`、`RecipientRegex`、`SubjectRegex`、`HeadersRegex`
- 标志与体积：`HasFlags`、`NotFlags`、`Larger`、`Smaller`

### 多规则分拣示例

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
        Username: ${SOURCE_USER}
        Password: ${SOURCE_PASSWORD}
        Mailbox: INBOX
      SMTP:
        Server: smtp.source.example.com:465
    Target:
      IMAP:
        Server: imap.target.example.com:993
        Username: ${TARGET_USER}
        Password: ${TARGET_PASSWORD}
        Mailbox: INBOX
```
