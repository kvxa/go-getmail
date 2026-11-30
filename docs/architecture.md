# 架构与开发指南

简体中文 | [English](architecture.en.md) | [返回首页](../README.md)

---

## 目录与模块结构

```text
├── LICENSE                        <- GNU AGPL v3 许可证
├── Makefile                       <- 构建、测试与镜像打包入口
├── Dockerfile                     <- 多阶段容器构建（非 root 用户 serve）
├── README.md                      <- 项目概览与快速开始
├── go.mod / go.sum                <- Go 模块依赖与校验锁定
│
├── docs
│   ├── configuration.md           <- 配置与 OAuth2 认证指南
│   └── architecture.md            <- 架构与开发指南
│
├── configs
│   └── go-getmail.example.yaml    <- 示例配置模板
│
├── cmd
│   └── go-getmail
│       ├── main.go                <- 进程入口、信号处理与组件装配
│       ├── auth.go                <- CLI 交互式 OAuth2 授权与连通性探测
│       └── process_test.go        <- 子进程探针、auth 子命令与 SIGTERM 测试
│
└── internal
    ├── config                     <- 配置加载、环境变量展开与启动校验
    │   ├── config.go
    │   └── config_test.go
    │
    ├── filter                     <- 两阶段邮件过滤引擎
    │   ├── search.go              <- 第一阶段：IMAP SearchCriteria 构造
    │   ├── rule.go                <- 第二阶段：RFC 2047 头解码与规则求值
    │   ├── cursor.go              <- 绑定 UIDVALIDITY 的跳过 UID 集合
    │   └── filter_test.go         <- 搜索、编码、规则与游标单元测试
    │
    ├── mail                       <- IMAP/SMTP 会话、IDLE 循环与搬运流水线
    │   ├── account.go             <- 账号状态机、防抖计时与重连循环
    │   ├── imap.go                <- TLS/XOAUTH2 连接、投递与源端清理
    │   ├── smtp.go                <- SMTP 会话、原样转发头构造与防环
    │   ├── account_notify.go      <- 故障计数、冷却抑制与恢复通知
    │   └── mail_test.go           <- 内存 IMAP/SMTP 端到端测试
    │
    ├── notify                     <- 外部告警通道
    │   ├── notify.go              <- 钉钉加签 Webhook 与 Telegram Bot
    │   └── notify_test.go         <- 签名、容错与超时测试
    │
    ├── oauth                      <- OAuth2 授权流、Token 存储与 SASL XOAUTH2
    │   ├── oauth.go               <- Microsoft 预设参数、租户与端点解析
    │   ├── authorize.go           <- localhost PKCE、device 与 authcode 授权流
    │   ├── store.go               <- 并发续期、0600 原子落盘与失效重刷
    │   ├── xoauth2.go             <- IMAP SASL XOAUTH2 客户端
    │   └── oauth_test.go          <- 授权流、续期与协议握手测试
    │
    └── observability              <- 指标采集与健康探针
        ├── collector.go           <- Prometheus 采集器
        ├── health.go              <- /healthz、/readyz、/health 路由
        └── observability_test.go  <- 指标对比与并发竞态测试
```

## 单账号处理流水线

每个 `Accounts` 条目在独立协程内按四步循环运行：

1. 连接探测与 `IDLE` 监听：依次验证源 IMAP、目标 IMAP 与源 SMTP 登录，随后在源邮箱开启只读连接执行 IMAP `IDLE`（每 `4` 分钟续期一次）。收到变动后等待 `HandleDelay` 秒防抖；处理期间到达的新变动标记为 `pending`，当前轮次结束后立即补跑。
2. 服务端预筛（`Search`）：执行 `UID SEARCH`（默认排除 `\Deleted`），过滤当前 `UIDVALIDITY` 周期内已跳过的 UID；`UIDVALIDITY` 变化时自动重置游标。
3. 规则求值（`Filter`）：拉取候选 UID 的 `BODY.PEEK[HEADER]`、`FLAGS` 与 `RFC822.SIZE`（保留未读状态），解码 RFC 2047 邮件头（`UTF-8`、`GBK`、`GB18030`、`Big5`），按顺序匹配 `Filter.Rules`。
4. 正文投递与源端清理：对 `forward` 邮件拉取 `BODY.PEEK[]`，投递目标 IMAP（剥离 `\Deleted`、`\Recent`、`\Seen` 标志）或源 SMTP，再按 `SourceAction` 或 `DeleteSource` 保留、归档或删除源邮件。

## 协议与防环机制

### 自动建夹与 `MOVE` 回退

- 目标文件夹或源端归档文件夹不存在时，自动执行 `CREATE` 后重试。
- 源端归档优先使用 RFC 6851 `UID MOVE`；服务端不支持 `MOVE` 时回退为 `UID COPY + UID STORE +FLAGS (\Deleted) + EXPUNGE`。

### 原样 SMTP 转发与防环

- 原始报文保留：`RewriteFrom: false` 时保留原始邮件头、DKIM 签名与 MIME 正文字节，在顶部前置写入 `Resent-*`、`X-Forwarded-To`、`X-Forwarded-For` 与 `Auto-Submitted: auto-forwarded`。
- `From` 改写：`RewriteFrom: true` 时将 `From` 改写为当前发件地址，原发件人保留在显示名与 `X-Original-From` 中，原 `Reply-To` 移入 `X-Original-Reply-To` 并从外发邮件头移除。
- 环路抑制：扫描 `X-Forwarded-To`、`X-Forwarded-For`、`X-Loop` 及当前发件人地址，剔除已在转发链中的收件人；全部收件人均被剔除时将该 UID 记入跳过集合。

### OAuth2 续期与热恢复

- 同账号 `Source.IMAP` 与 `Source.SMTP` 共用同一互斥保护的 `ManagedTokenSource`，在 Access Token 到期前 `60` 秒用 `refresh_token` 续期。
- 配置 `TokenFile` 时，新 `access_token` 与滚动签发的 `refresh_token` 通过同目录 `0600` 临时文件、`fsync` 与原子 `rename` 落盘。
- 服务端提前拒绝缓存 Access Token 时立即清空缓存并在下次重连强制刷新；运行期间通过 `go-getmail auth` 更新 `TokenFile` 后，进程自动重读磁盘新凭据恢复连接。

## 监控探针与 Prometheus 指标

设置 `Metrics.ListenAddress` 后暴露以下 HTTP 端点：

| 路径 | 用途 | 返回行为 |
| :--- | :--- | :--- |
| `GET /healthz` | 存活探针 | 运行中返回 `200`（`{"status":"ok"}`），停机阶段返回 `503` |
| `GET /readyz` | 就绪探针 | 全部账号处于 `connected`、`watching` 或 `handling` 时返回 `200`，否则返回 `503` |
| `GET /health` | 状态快照 | 返回各账号状态码、状态名与累计转发计数的 JSON |
| `GET /metrics` | Prometheus 指标 | 输出账号状态与过滤动作计数 |

Prometheus 指标：
- `mail_account_state{name}`：状态位掩码（`initial=0`、`connecting=1`、`connected=2`、`watching=4`、`handling=8`、`shutdown=16`）。
- `mail_account_state_info{name,state}`：按状态名展开的布尔矩阵（当前状态为 `1`，其余为 `0`）。
- `mail_account_messages_total{name}`：累计转发邮件总数。
- `mail_account_filter_actions_total{name,action}`：按动作（`forward`、`skip`、`archive`、`delete`）统计的处理邮件数。

## 开发与测试命令

集成测试运行在内存 IMAP 与 SMTP 服务端上。提交变更前执行 `make check`：

```bash
make help          # 列出 Makefile 目标
make fmt           # gofmt 格式化源码
make vet           # go vet 静态分析
make test          # 单元与端到端测试
make race          # 开启竞态检测运行全部测试
make check         # 依次执行 vet 与 race
make build         # 编译 ./bin/go-getmail
make build-all     # 交叉编译 linux/darwin 的 amd64 与 arm64 二进制
make docker-build  # 构建本地容器镜像
```
