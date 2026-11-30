# Architecture and Development Guide

[简体中文](architecture.md) | English | [Back to README](../README.en.md)

---

## Repository Layout

```text
├── LICENSE                        <- GNU AGPL v3 license
├── Makefile                       <- Build, test, and container targets
├── Dockerfile                     <- Multi-stage container build (non-root user serve)
├── README.en.md                   <- Project overview and quick start
├── go.mod / go.sum                <- Go module definition and checksums
│
├── docs
│   ├── configuration.en.md        <- Configuration and OAuth2 guide
│   └── architecture.en.md         <- Architecture and development guide
│
├── configs
│   └── go-getmail.example.yaml    <- Commented configuration template
│
├── cmd
│   └── go-getmail
│       ├── main.go                <- CLI entrypoint, signal handler, lifecycle wiring
│       ├── auth.go                <- Interactive OAuth2 authorization and probe CLI
│       └── process_test.go        <- Subprocess probe, auth CLI, and SIGTERM tests
│
└── internal
    ├── config                     <- Configuration loader, placeholder expansion, validation
    │   ├── config.go
    │   └── config_test.go
    │
    ├── filter                     <- Two-stage mail filter engine
    │   ├── search.go              <- Stage 1: IMAP SearchCriteria builder
    │   ├── rule.go                <- Stage 2: RFC 2047 decoder and rule evaluator
    │   ├── cursor.go              <- UIDVALIDITY tracker for skipped UIDs
    │   └── filter_test.go         <- Search, charset, rule, and cursor tests
    │
    ├── mail                       <- IMAP/SMTP sessions, IDLE loop, pipeline
    │   ├── account.go             <- Account state machine, timer, reconnect loop
    │   ├── imap.go                <- TLS/XOAUTH2 dialer, routing, source cleanup
    │   ├── smtp.go                <- SMTP client, raw redirect headers, loop guard
    │   ├── account_notify.go      <- Failure counters, cooldowns, recovery alerts
    │   └── mail_test.go           <- In-memory IMAP/SMTP end-to-end tests
    │
    ├── notify                     <- External alert channels
    │   ├── notify.go              <- DingTalk webhook and Telegram Bot clients
    │   └── notify_test.go         <- Signature, partial-success, and timeout tests
    │
    ├── oauth                      <- OAuth2 flows, token store, and SASL XOAUTH2
    │   ├── oauth.go               <- Microsoft defaults, tenant, and endpoints
    │   ├── authorize.go           <- Localhost PKCE, device, and authcode flows
    │   ├── store.go               <- Thread-safe refresh, 0600 atomic write, reload
    │   ├── xoauth2.go             <- IMAP SASL XOAUTH2 client
    │   └── oauth_test.go          <- Flow, rotation, and SASL tests
    │
    └── observability              <- Metrics and HTTP health probes
        ├── collector.go           <- Prometheus collector
        ├── health.go              <- /healthz, /readyz, and /health handlers
        └── observability_test.go  <- Metric output and concurrent race tests
```

## Account Processing Pipeline

Each entry under `Accounts` runs in an isolated goroutine in four steps:

1. Connection and `IDLE` watch: Tests endpoint logins and watches the source mailbox with IMAP `IDLE` (renewed every `4` minutes). It waits `HandleDelay` seconds after updates, and new updates during an active pass set `pending` for an immediate follow-up run.
2. Stage 1 server pre-filter (`Search`): Runs `UID SEARCH` on the source server and skips UIDs recorded under the active `UIDVALIDITY`.
3. Stage 2 header evaluation (`Filter`): Reads `BODY.PEEK[HEADER]`, `FLAGS`, and `RFC822.SIZE` (keeping mail unread), decodes RFC 2047 headers (`UTF-8`, `GBK`, `GB18030`, `Big5`), and evaluates `Filter.Rules`.
4. Delivery and source cleanup: Reads `BODY.PEEK[]` for `forward` UIDs, delivers mail to `Target.IMAP` or `Source.SMTP`, and keeps, archives, or deletes source messages.

## Protocol Handling and Safeguards

### Folder Auto-Creation and `MOVE` Fallback

- Missing target folders or source archive folders trigger `CREATE` followed by an automatic retry.
- Source archiving runs RFC 6851 `UID MOVE` first and falls back to `UID COPY`, `UID STORE +FLAGS (\Deleted)`, and `EXPUNGE` when `MOVE` is unsupported.

### Raw SMTP Auto-Forwarding and Loop Guard

- Byte preservation: When `RewriteFrom` is `false`, `go-getmail` keeps original headers, DKIM signatures, and MIME bodies intact and prepends `Resent-*`, `X-Forwarded-To`, `X-Forwarded-For`, and `Auto-Submitted: auto-forwarded`.
- `From` rewrite: When `RewriteFrom` is `true`, `go-getmail` sets `From` to the sender address and records the original sender in the display name and `X-Original-From`. It also moves any original `Reply-To` value to `X-Original-Reply-To` and removes `Reply-To`.
- Loop suppression: `go-getmail` removes recipients that match the sender address or appear in `X-Forwarded-To`, `X-Forwarded-For`, or `X-Loop`. If no recipient remains, `go-getmail` records the UID as skipped.

### OAuth2 Token Renewal and Live Reload

- `Source.IMAP` and `Source.SMTP` on the same account share one mutex-guarded `ManagedTokenSource` that refreshes access tokens `60` seconds before expiration.
- When `TokenFile` is set, `go-getmail` writes refreshed access tokens and rotated refresh tokens to a `0600` temporary file, syncs disk state, and renames the file atomically.
- If a server rejects a cached access token early, `go-getmail` invalidates that token so the next reconnect refreshes immediately. Updating `TokenFile` with `go-getmail auth` reloads the new token from disk on the next retry.

## Health Probes and Prometheus Metrics

Setting `Metrics.ListenAddress` exposes four HTTP endpoints:

| Endpoint | Purpose | Behavior |
| :--- | :--- | :--- |
| `GET /healthz` | Liveness probe | Returns `200` (`{"status":"ok"}`) while running, or `503` during shutdown |
| `GET /readyz` | Readiness probe | Returns `200` when all accounts are `connected`, `watching`, or `handling`, or `503` otherwise |
| `GET /health` | JSON snapshot | Returns account status codes, state names, and message counters |
| `GET /metrics` | Prometheus metrics | Exposes account state and filter action counters |

Prometheus metrics:

- `mail_account_state{name}`: Numeric state bitmask (`initial=0`, `connecting=1`, `connected=2`, `watching=4`, `handling=8`, `shutdown=16`).
- `mail_account_state_info{name,state}`: State matrix gauge (`1` for the active state and `0` for other states).
- `mail_account_messages_total{name}`: Total messages forwarded by the account.
- `mail_account_filter_actions_total{name,action}`: Total messages handled per action (`forward`, `skip`, `archive`, `delete`).

## Build and Test Commands

Integration tests run on in-memory IMAP and SMTP servers. Run `make check` before submitting changes:

```bash
make help          # List Makefile targets
make fmt           # Format Go source files with gofmt
make vet           # Run go vet static analysis
make test          # Run unit and end-to-end tests
make race          # Run all tests with the Go race detector
make check         # Run vet and race tests
make build         # Build ./bin/go-getmail
make build-all     # Cross-compile linux/darwin binaries for amd64 and arm64
make docker-build  # Build local container image
```
