# go-getmail

A background service that watches, filters, and forwards email across mailboxes.

[![CI](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/ci.yml)
[![Publish Docker image](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml/badge.svg)](https://github.com/kvxa/go-getmail/actions/workflows/docker.yml)
[![Release](https://img.shields.io/github/v/release/kvxa/go-getmail?label=release&logo=github)](https://github.com/kvxa/go-getmail/releases)
[![Go Version](https://img.shields.io/github/go-mod/go-version/kvxa/go-getmail?logo=go)](go.mod)
[![License](https://img.shields.io/github/license/kvxa/go-getmail?logo=data:image/svg+xml;base64,PHN2ZyB4bWxucz0iaHR0cDovL3d3dy53My5vcmcvMjAwMC9zdmciIHZpZXdCb3g9IjAgMCAyNCAyNCIgZmlsbD0ibm9uZSIgc3Ryb2tlPSIjZmZmIiBzdHJva2Utd2lkdGg9IjIuMiIgc3Ryb2tlLWxpbmVjYXA9InJvdW5kIiBzdHJva2UtbGluZWpvaW49InJvdW5kIj48cGF0aCBkPSJNMTIgM3YxOCIvPjxwYXRoIGQ9Im0xOSA4IDMgOGE1IDUgMCAwIDEtNiAwelY3Ii8%2BPHBhdGggZD0iTTMgN2gxYTE3IDE3IDAgMCAwIDgtMiAxNyAxNyAwIDAgMCA4IDJoMSIvPjxwYXRoIGQ9Im01IDggMyA4YTUgNSAwIDAgMS02IDB6VjciLz48cGF0aCBkPSJNNyAyMWgxMCIvPjwvc3ZnPg%3D%3D)](LICENSE)

[简体中文](README.md) | English

---

`go-getmail` watches source mailboxes in real time, evaluates YAML filter rules, and delivers mail to target folders or recipient addresses. One process manages multiple mail accounts concurrently.

## Highlights

- Real-time watching: Triggers synchronization as soon as new mail arrives.
- Rule-based routing: Matches sender, recipient, subject, headers, or size to forward, skip, archive, or delete mail.
- Dual delivery paths: Stores mail into target folders or forwards mail to recipient addresses.
- Password and OAuth2 login: Supports password authentication and Microsoft Outlook or Microsoft 365 OAuth2 login with automatic token renewal.
- Health probes and alerts: Exposes HTTP health probes and Prometheus metrics, and sends alerts through DingTalk and Telegram bots.

## Project Organization

Configuration reference is in [docs/configuration.en.md](docs/configuration.en.md), and architecture and build details are in [docs/architecture.en.md](docs/architecture.en.md):

```text
├── LICENSE                        <- GNU AGPL v3 license
├── Makefile                       <- Build, test, and container targets
├── Dockerfile                     <- Multi-stage container build
├── README.en.md                   <- Project overview and quick start
├── go.mod / go.sum                <- Go module definition and checksums
│
├── configs
│   └── go-getmail.example.yaml    <- Commented configuration template
│
├── docs
│   ├── configuration.en.md        <- Configuration, filter rules, and OAuth2 guide
│   └── architecture.en.md         <- Pipeline, probes, metrics, and build commands
│
├── cmd/go-getmail                 <- Daemon entrypoint and OAuth2 CLI
└── internal                       <- Core packages
```

## Quick Install

Prebuilt archives and container images support `amd64` and `arm64` hosts. Building from source requires Go `1.24+`:

```bash
make build
# Or install with the Go toolchain
go install github.com/kvxa/go-getmail/cmd/go-getmail@latest
```

## Quick Start

1. Copy [go-getmail.example.yaml](configs/go-getmail.example.yaml) to `./go-getmail.yaml`, or use this minimal configuration (`${ENV_VAR}` reads environment variables):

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
            SubjectRegex: "(?i)(verification code|security code)"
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

2. If you connect an Outlook or Microsoft 365 mailbox, authorize once on the host or inside the container:

```bash
./bin/go-getmail auth -flow device -email your-account@outlook.com
```

3. Start the service:

```bash
# Host binary
./bin/go-getmail ./go-getmail.yaml

# Docker container
docker build -t go-getmail:local .
docker run -d \
  --name go-getmail \
  --restart unless-stopped \
  -p 9090:9090 \
  -v $(pwd)/go-getmail.yaml:/etc/go-getmail/go-getmail.yaml:ro \
  go-getmail:local
```

## Acknowledgments and License

Marc Hoersken created the original [`mback2k/go-getmail`](https://github.com/mback2k/go-getmail) project, and IMAP support uses libraries by [@emersion](https://github.com/emersion). Distributed under the [GNU Affero General Public License v3.0](LICENSE).
