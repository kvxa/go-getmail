# go-getmail

A Go daemon that watches, filters, and forwards email across IMAP and SMTP servers.

[![CI](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml)
[![Publish Docker image](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml)
[![Release](https://img.shields.io/github/v/release/kvxa/go-getmail?label=release&logo=github)](https://github.com/kvxa/go-getmail/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/kvxa/go-getmail)](go.mod)
[![License](https://img.shields.io/github/license/kvxa/go-getmail)](LICENSE)

[简体中文](README.md) | English

---

`go-getmail` watches source IMAP mailboxes with IMAP `IDLE` and filters messages in two stages. It delivers matching mail to target IMAP folders or forwards mail through the source SMTP server. Each mail account runs an isolated worker that moves messages through a four-step pipeline.

## Features

`go-getmail` combines server-side pre-filtering, client-side rule routing, and runtime metrics in one binary:

- Watches source mailboxes with IMAP `IDLE` and waits `HandleDelay` seconds so source server rules finish first.
- Runs server-side `IMAP SEARCH` criteria first, then evaluates YAML rules on decoded RFC 2047 headers (`UTF-8`, `GBK`, `GB18030`, `Big5`).
- Routes forwarded mail to target IMAP folders, redirects mail over SMTP, or keeps, archives, or deletes source mail.
- Preserves raw headers, DKIM signatures, and MIME bodies on SMTP redirects with `Resent-*`, `X-Forwarded-*`, and loop protection.
- Creates missing folders automatically, and falls back to `UID COPY`, `STORE \Deleted`, and `EXPUNGE` when `MOVE` is absent.
- Exposes Prometheus `/metrics` plus HTTP health probes, and sends alerts through DingTalk and Telegram bots.
- Authenticates over TLS or `STARTTLS` with `PLAIN`, `LOGIN`, or XOAUTH2 through `go-modernauth` and Home Assistant MQTT.

## Project Organization

The repository separates the command entrypoint, internal packages, example configuration, and build automation. Each internal package owns one area of configuration, mail filters, mail transfer, alerts, or metrics. Run `make help` from the root directory to list all build and test targets.

```text
├── LICENSE                        <- GNU AGPL v3 open-source license
├── Makefile                       <- Build, test, static analysis, and Docker commands
├── Dockerfile                     <- Multi-stage container build running as non-root user
├── README.md                      <- Main documentation in Simplified Chinese
├── README.en.md                   <- Main documentation in English
├── go.mod                         <- Go module definition and direct dependencies
├── go.sum                         <- Checksums for pinned dependencies
│
├── .github
│   └── workflows
│       ├── ci.yml                 <- CI workflow for vet, race tests, and binary build
│       ├── docker.yml             <- Multi-tag Docker image build and registry push
│       └── release.yml            <- Release workflow for archives and checksums
│
├── configs
│   └── go-getmail.example.yaml    <- Reference configuration file with comments
│
├── cmd
│   └── go-getmail
│       ├── main.go                <- CLI entrypoint, signal handler, lifecycle wiring
│       └── process_test.go        <- Subprocess probe and SIGTERM integration test
│
└── internal
    ├── config                     <- Configuration loader, env bindings, validation
    │   ├── config.go
    │   └── config_test.go
    │
    ├── filter                     <- Two-stage mail filter engine
    │   ├── search.go              <- Stage 1: server-side IMAP SearchCriteria builder
    │   ├── rule.go                <- Stage 2: RFC 2047 decoder and YAML rule evaluator
    │   ├── cursor.go              <- UIDVALIDITY tracker for skipped source UIDs
    │   └── filter_test.go         <- Unit tests for search, encodings, rules, cursor
    │
    ├── mail                       <- IMAP and SMTP sessions, IDLE loop, pipeline
    │   ├── account.go             <- Atomic state machine, wait timer, reconnect loop
    │   ├── imap.go                <- TLS and XOAUTH2 dialer, routing, source cleanup
    │   ├── smtp.go                <- SMTP client, raw redirect builder, loop guard
    │   ├── account_notify.go      <- Failure counters, alert cooldowns, recovery alerts
    │   └── mail_test.go           <- End-to-end tests on in-memory IMAP and SMTP servers
    │
    ├── notify                     <- External alert channels
    │   ├── notify.go              <- DingTalk signed webhook and Telegram Bot client
    │   └── notify_test.go         <- Signature, partial-success, and timeout tests
    │
    └── observability              <- Runtime metrics and HTTP health probes
        ├── collector.go           <- Prometheus collector for states and action counts
        ├── health.go              <- HTTP handlers for /healthz, /readyz, and /health
        └── observability_test.go  <- Metric output and concurrent scrape race tests
```

## Pipeline Architecture

Each account runs in its own goroutine and processes updates in four ordered steps. A debounce (a short wait that groups rapid updates) lets server-side inbox rules finish before `go-getmail` reads mail. If an update arrives during an active transfer, the worker sets `pending` and runs again afterward:

1. The worker watches the source mailbox with IMAP `IDLE` and waits `HandleDelay` seconds after the last update.
2. The worker runs `UID SEARCH` on the source server and removes UIDs already skipped under the active `UIDVALIDITY`.
3. When `Filter` is present, the worker reads `BODY.PEEK[HEADER]`, `FLAGS`, and `RFC822.SIZE` without marking mail read.
4. The worker delivers `BODY.PEEK[]` for `forward` UIDs to target IMAP folders or SMTP recipients, then cleans up source messages.

## Getting Started

Prebuilt release archives and container images support both `amd64` and `arm64` architectures. You need Go `1.24` or newer to compile `go-getmail` from source on your host. Copy the example configuration file before you start the process.

1. Compile the binary into `./bin/go-getmail` with `make`, or install it with the `go` command:

```bash
make build
# Or install with the Go toolchain
go install github.com/kvxa/go-getmail/cmd/go-getmail@latest
```

2. Copy `configs/go-getmail.example.yaml` to `./go-getmail.yaml`, edit your IMAP credentials, and start `go-getmail`:

```bash
cp configs/go-getmail.example.yaml ./go-getmail.yaml
./bin/go-getmail ./go-getmail.yaml
```

If you omit the file path argument, `go-getmail` reads `go-getmail.yaml` from `/etc/go-getmail/`, `$HOME/.go-getmail/`, `$HOME/`, or the current directory.

3. If you deploy with Docker, build the image and mount `go-getmail.yaml` into `/data/go-getmail.yaml`:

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

## Configuration

Read [go-getmail.example.yaml](configs/go-getmail.example.yaml) for a full template. Synchronization and filter keys at the top level set global defaults. Any entry under `Accounts` can override those defaults for one mailbox pair.

| Key | Default | Account Override | Environment Variable | Description |
| :--- | :--- | :---: | :--- | :--- |
| `DeleteSource` | `true` | Yes | `DELETE_SOURCE` | Delete source mail after forwarding, or move to `ArchiveMailbox` when `false` |
| `ArchiveMailbox` | `"Archive"` | Yes | `ARCHIVE_MAILBOX` | Source archive folder name, created automatically when absent |
| `ReconnectDelay` | `30` | Yes | `RECONNECT_DELAY` | Seconds to wait before reconnecting after an error (minimum `1` second) |
| `HandleDelay` | `5` | Yes | `HANDLE_DELAY` | Seconds to wait after a mailbox update (`0` processes immediately) |
| `PreserveInternalDate` | `false` | Yes | `PRESERVE_INTERNAL_DATE` | Keep source `INTERNALDATE` on `APPEND` instead of current delivery time |
| `Search` | Empty | Yes | - | Stage 1 server-side `IMAP SEARCH` criteria |
| `Filter` | Empty | Yes | - | Stage 2 client-side YAML rules and default action |
| `Logging.Level` | `"info"` | No | `LOG_LEVEL` | Log level (`debug`, `info`, `warn`, `error`) |
| `Metrics.ListenAddress` | Empty | No | `METRICS_LISTEN_ADDRESS` | Listen address for HTTP metrics and health probes, such as `":9090"` |
| `Notify.FailureThreshold` | `3` | No | `NOTIFY_FAILURE_THRESHOLD` | Consecutive connection failures required before sending an alert |
| `Notify.CooldownSeconds` | `1800` | No | `NOTIFY_COOLDOWN_SECONDS` | Minimum seconds between repeated alerts of the same type |
| `Notify.DingTalk.WebhookUrl` | Empty | No | `DINGTALK_WEBHOOK_URL` | DingTalk robot webhook URL |
| `Notify.DingTalk.Secret` | Empty | No | `DINGTALK_SECRET` | DingTalk HMAC-SHA256 signing secret |
| `Notify.Telegram.BotToken` | Empty | No | `TELEGRAM_BOT_TOKEN` | Telegram Bot token |
| `Notify.Telegram.ChatId` | Empty | No | `TELEGRAM_CHAT_ID` | Destination Telegram chat or channel ID |
| `Notify.Telegram.ApiEndpoint` | `"https://api.telegram.org"` | No | `TELEGRAM_API_ENDPOINT` | Base URL for the Telegram Bot API |

### SMTP Auto-Forwarding (`Accounts[].Source.SMTP`)

If you want to forward matching mail over SMTP, configure `Accounts[].Source.SMTP` for the source mailbox. If every `forward` rule in an account uses `ForwardTo`, you can omit the `Target` block. When you omit SMTP credentials, `go-getmail` reuses the credentials from `Source.IMAP`.

| Key | Default | Description |
| :--- | :--- | :--- |
| `Server` | Empty | Source SMTP server address (`host:port`), such as `smtp.example.com:465` or `smtp.example.com:587` |
| `Username` | `Source.IMAP.Username` | Username for SMTP authentication |
| `Password` | `Source.IMAP.Password` | Password for SMTP authentication when both `Password` and `Provider` are empty |
| `Provider` | `Source.IMAP.Provider` | Provider name for XOAUTH2 authentication |
| `From` | `Source.SMTP.Username` | Sender email address for `MAIL FROM` and `Resent-From` (required if `Username` is not an email address) |
| `TLSMode` | `"auto"` | Encryption mode (`auto` uses implicit TLS on port `465` and `STARTTLS` on other ports, `tls`, `starttls`, `none`) |
| `RewriteFrom` | `false` | Rewrite header `From` to `Source.SMTP.From` and store the original sender in `Reply-To` and `X-Original-From` |

### Credential Placeholders

You can put `${ENV_VAR}` placeholders in YAML to load secrets from environment variables. This lets you keep `go-getmail.yaml` in Git and store passwords in Docker or Portainer environment variables.

Placeholder expansion applies to these fields:

- `Server`, `Username`, `Password`, and `Mailbox` under `Accounts[].Source.IMAP` and `Accounts[].Target.IMAP`
- `Server`, `Username`, `Password`, and `From` under `Accounts[].Source.SMTP`
- `DefaultForwardTo` and `Rules[].ForwardTo` under global `Filter` and `Accounts[].Filter`
- `URL`, `ClientID`, `Username`, and `Password` under `Broker`
- `AccessToken` and `Environment` under `Rollbar`
- `Notify.DingTalk` and `Notify.Telegram` fields when the matching direct environment variable is not set

Expansion rules:

- `go-getmail` expands only `${VAR_NAME}` placeholders with valid variable names. Plain `$` characters and `$` regex anchors in filter rules stay unchanged.
- Write `$${VAR_NAME}` to pass a literal `${VAR_NAME}` value.
- If a referenced environment variable is unset or empty, `go-getmail` stops with an error at startup.

```yaml
Source:
  IMAP:
    Server: imap.source.example.com:993
    Username: ${WORK_SRC_USER}
    Password: ${WORK_SRC_PASSWORD}
    Mailbox: INBOX
```

## Two-Stage Mail Filtering

Stage 1 (`Search`) filters messages on the source IMAP server before `go-getmail` downloads message headers. Unless `WithFlags` includes `\Deleted`, `go-getmail` excludes deleted messages automatically. All populated fields in `Search` combine with logical `AND` inside `UID SEARCH`:

- Flag keys: `Unseen`, `Seen`, `Flagged`, `Unflagged`, `Answered`, `Unanswered`, `WithFlags`, `WithoutFlags`.
- Header and content keys: `From`, `To`, `Cc`, `Bcc`, `Subject`, `Header` (key-value map), `Body` (list), `Text` (list).
- Size and time keys: `Larger`, `Smaller`, `SinceAge` (such as `"168h"`), `Since`, and `Before` (`YYYY-MM-DD` or RFC3339).

Stage 2 (`Filter`) evaluates `Filter.Rules` from top to bottom on decoded message headers. If no rule matches, `go-getmail` applies `Filter.DefaultAction` (`forward` by default). You can also set `DefaultTargetMailbox`, `DefaultForwardTo`, `DefaultSourceAction`, and `DefaultArchiveMailbox` under `Filter`. The first matching rule sets one of four actions:

- `forward`: Deliver to `ForwardTo` over `Source.SMTP`, to `TargetMailbox` on `Target.IMAP`, or to both when both keys are set. Set `SourceAction` (`keep`, `archive`, or `delete`) on the rule to override `DeleteSource` after delivery.
- `skip` (or `ignore`): Keep the source message unread in place and record its UID for the current `UIDVALIDITY`.
- `archive` (or `move`): Move the source message to `ArchiveMailbox` without forwarding it.
- `delete` (or `drop`, `discard`): Mark the source message `\Deleted` and expunge it without forwarding it.

Within one `Match` block, all populated keys combine with logical `AND`. You can nest `All` (logical `AND`), `Any` (logical `OR`), and `Not` (negation) to build compound rules:

- Substring keys (case-insensitive): `From`, `To`, `Cc`, `Recipient` (all recipient headers), `Subject`, `Headers` (`""` tests header presence).
- Go RE2 regular expression keys: `FromRegex`, `ToRegex`, `RecipientRegex`, `SubjectRegex`, `HeadersRegex`.
- Flag and size keys: `HasFlags`, `NotFlags`, `Larger`, `Smaller`.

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
              - SubjectRegex: "(?i)(newsletter|unsubscribe)"
          Action: archive
          ArchiveMailbox: Promotions
        - Name: route-bills
          Match:
            SubjectRegex: "(?i)(invoice|receipt|statement)"
          Action: forward
          TargetMailbox: Finance/Bills
        - Name: smtp-forward-codes
          Match:
            SubjectRegex: "(?i)(verification code|security alert|one-time)"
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

## Observability and Health Probes

When you set `Metrics.ListenAddress`, `go-getmail` starts an HTTP server on that address. A liveness probe (an endpoint that reports process health) runs alongside Prometheus metrics. A readiness probe (an endpoint that reports connection state) turns green when all accounts connect. On `SIGINT` or `SIGTERM`, the probes return `503` while workers close active sessions:

- `GET /healthz`: Returns `200` while the process runs, or `503` during shutdown.
- `GET /readyz`: Returns `200` when every account is in `connected`, `watching`, or `handling` state, or `503` otherwise.
- `GET /health`: Returns a JSON object with the status, state name, and message counters of every account.
- `GET /metrics`: Exposes `mail_account_state`, `mail_account_state_info`, `mail_account_messages_total`, and `mail_account_filter_actions_total`.

## Development

The `Makefile` runs formatting, static analysis, race-detector tests, and builds from the repository root. Run `make check` before you submit changes to make sure that static analysis and race tests pass. All end-to-end mail routing tests run against an in-memory IMAP server without external network calls.

```bash
make help          # List available targets
make fmt           # Format Go source files with gofmt
make vet           # Run go vet static analysis
make test          # Run unit and in-memory IMAP integration tests
make race          # Run all tests with the Go race detector
make check         # Run static analysis and race tests
make build         # Build ./bin/go-getmail
make docker-build  # Build the container image locally
```

## Acknowledgments and License

IMAP support builds on [`go-imap`](https://github.com/emersion/go-imap) and [`go-imap-idle`](https://github.com/emersion/go-imap-idle) by [@emersion](https://github.com/emersion). Marc Hoersken created the original [`mback2k/go-getmail`](https://github.com/mback2k/go-getmail) project. `go-getmail` is distributed under the [GNU Affero General Public License v3.0](LICENSE).
