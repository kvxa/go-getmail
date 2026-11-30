# Configuration and OAuth2 Guide

[简体中文](configuration.md) | English | [Back to README](../README.en.md)

---

Full commented template: [go-getmail.example.yaml](../configs/go-getmail.example.yaml).

## Configuration File Lookup

When you pass a file path argument such as `go-getmail ./go-getmail.yaml`, `go-getmail` reads that file. Without a path argument, `go-getmail` searches these directories in order for `go-getmail.yaml`:

1. `/etc/go-getmail/`
2. `$HOME/.go-getmail/`
3. `$HOME/`
4. `.`

## Global and Account Keys

Top-level synchronization and filter keys set defaults that individual `Accounts` entries can override.

| Key | Default | Account Override | Environment Variable | Description |
| :--- | :--- | :---: | :--- | :--- |
| `DeleteSource` | `true` | Yes | `DELETE_SOURCE` | Delete source mail after forwarding, or move to `ArchiveMailbox` when `false` |
| `ArchiveMailbox` | `"Archive"` | Yes | `ARCHIVE_MAILBOX` | Source archive folder name, created automatically when absent |
| `ReconnectDelay` | `30` | Yes | `RECONNECT_DELAY` | Seconds before reconnecting after an error (minimum `1` second) |
| `HandleDelay` | `5` | Yes | `HANDLE_DELAY` | Seconds to wait after a mailbox update (`0` processes immediately) |
| `PreserveInternalDate` | `false` | Yes | `PRESERVE_INTERNAL_DATE` | Keep the source delivery timestamp on `Target.IMAP` |
| `Search` | Empty | Yes | - | Stage 1 server-side `IMAP SEARCH` criteria |
| `Filter` | Empty | Yes | - | Stage 2 client-side YAML rule chain |
| `Logging.Level` | `"info"` | No | `LOG_LEVEL` | Log level (`debug`, `info`, `warn`, `error`) |
| `Metrics.ListenAddress` | Empty | No | `METRICS_LISTEN_ADDRESS` | Listen address for HTTP metrics and health probes, such as `":9090"` |

## Alert Keys (`Notify`)

When DingTalk or Telegram is configured, `go-getmail` sends failure alerts at the threshold and recovery notifications on reconnect.

| Key | Default | Environment Variable | Description |
| :--- | :--- | :--- | :--- |
| `Notify.FailureThreshold` | `3` | `NOTIFY_FAILURE_THRESHOLD` | Consecutive connection failures before sending an alert |
| `Notify.CooldownSeconds` | `1800` | `NOTIFY_COOLDOWN_SECONDS` | Minimum seconds between repeated alerts of the same type |
| `Notify.DingTalk.WebhookUrl` | Empty | `DINGTALK_WEBHOOK_URL` | DingTalk robot webhook URL |
| `Notify.DingTalk.Secret` | Empty | `DINGTALK_SECRET` | DingTalk HMAC-SHA256 signing secret |
| `Notify.Telegram.BotToken` | Empty | `TELEGRAM_BOT_TOKEN` | Telegram Bot token |
| `Notify.Telegram.ChatId` | Empty | `TELEGRAM_CHAT_ID` | Destination Telegram chat or channel ID |
| `Notify.Telegram.ApiEndpoint` | `"https://api.telegram.org"` | `TELEGRAM_API_ENDPOINT` | Base URL for the Telegram Bot API |

## IMAP and SMTP Endpoint Keys

When all `forward` rules in an account use `ForwardTo` over SMTP, you can omit `Target`.

### `Accounts[].Source.IMAP` and `Accounts[].Target.IMAP`

| Key | Default | Description |
| :--- | :--- | :--- |
| `Server` | Required | IMAP server address (`host:port`), such as `imap.example.com:993` |
| `Username` | Required | Login username or email address |
| `Password` | Empty | Account password or app password |
| `Mailbox` | Empty | Source folder to watch or default target folder, such as `INBOX` |
| `Provider` | Empty | OAuth2 provider (`microsoft`) |

### `Accounts[].Source.SMTP`

| Key | Default | Description |
| :--- | :--- | :--- |
| `Server` | Empty | Source SMTP server (`host:port`), such as `smtp.example.com:465` or `:587` |
| `Username` | `Source.IMAP.Username` | SMTP login username |
| `Password` | `Source.IMAP.Password` | SMTP password when both `Password` and `Provider` are empty |
| `Provider` | `Source.IMAP.Provider` | OAuth2 provider (inherits OAuth2 parameters and shares renewal with `Source.IMAP`) |
| `From` | `Source.SMTP.Username` | `MAIL FROM` and `Resent-From` address (required when `Username` is not an email) |
| `TLSMode` | `"auto"` | `auto` (implicit TLS on `465`, `STARTTLS` on other ports), `tls`, `starttls`, `none` |
| `RewriteFrom` | `false` | Rewrite `From` to `Source.SMTP.From`, store the original sender in `X-Original-From`, and move `Reply-To` to `X-Original-Reply-To` |

## OAuth2 Authentication for Outlook and Microsoft 365

`Source.IMAP`, `Source.SMTP`, and `Target.IMAP` support OAuth2 (`XOAUTH2`) for personal Outlook (`outlook.com`, `hotmail.com`, `live.com`) and Microsoft 365 mailboxes. By default, `Provider: microsoft` uses the Thunderbird public `ClientID` (`9e5f94bc-e8a4-4e73-b8be-63364c29d753`), the `common` tenant, and the `offline_access`, `IMAP.AccessAsUser.All`, and `SMTP.Send` scopes.

### OAuth2 Keys

| Key | Default | Description |
| :--- | :--- | :--- |
| `Provider` | Empty | `microsoft` (aliases `outlook`, `office365`) |
| `TokenFile` | Empty | Local JSON token file (`0600` atomic write, persists rotated `refresh_token`) |
| `RefreshToken` | Empty | Initial `refresh_token` from an environment variable or initial seed for `TokenFile` |
| `ClientID` | Thunderbird public ID | OAuth2 application client ID (override for a custom Entra application) |
| `ClientSecret` | Empty | Confidential client secret (leave empty for public clients) |
| `Tenant` | `"common"` | Microsoft Entra tenant ID or domain |
| `Scopes` | IMAP, SMTP, `offline_access` | Custom OAuth2 scopes |

### `go-getmail auth` CLI

Run `go-getmail auth` on the host or inside a running container (`docker exec -it` or Portainer Console) before first start:

| Flag | Default | Description |
| :--- | :--- | :--- |
| `-flow` | `"localhost"` | `localhost` (local PKCE listener or URL paste), `device` (device code), `authcode` (`nativeclient` URL paste) |
| `-email` | Empty | Authorize one email address without a configuration file and print `RefreshToken` |
| `-account` | Empty | Authorize only the matching account `Name` in the configuration file |
| `-token-file` | Empty | Set or override the output token JSON path |
| `-print-refresh-token` | `false` | Print `RefreshToken` even when `TokenFile` is saved |
| `-test` | `false` | Test IMAP and SMTP `XOAUTH2` login after authorization |
| `-client-id` / `-tenant` | Empty | Override `ClientID` or `Tenant` in `-email` mode |
| `-listen` | `"127.0.0.1:0"` | Loopback bind address for `-flow localhost` |

```bash
# Container or headless server: get RefreshToken for environment variables
go-getmail auth -flow device -email user@outlook.com

# Authorize go-getmail.yaml, write TokenFile, and test IMAP and SMTP
go-getmail auth -flow device -test ./go-getmail.yaml

# Paste callback URL when organizational policy blocks device codes
go-getmail auth -flow authcode -email user@company.com
```

If a Microsoft 365 tenant restricts public applications, have an administrator approve the Thunderbird `ClientID` or set a custom `ClientID` and `Tenant`:

```yaml
Source:
  IMAP:
    Server: outlook.office365.com:993
    Username: ${OUTLOOK_USERNAME}
    Provider: microsoft
    RefreshToken: ${OUTLOOK_REFRESH_TOKEN} # Or TokenFile: /data/tokens/outlook.json
    Mailbox: INBOX
  SMTP:
    Server: smtp.office365.com:587
```

## Environment Variable Placeholders

`${ENV_VAR}` expansion applies to:

- `Accounts[].Source.IMAP` and `Accounts[].Target.IMAP`: `Server`, `Username`, `Password`, `Provider`, `ClientID`, `ClientSecret`, `Tenant`, `RefreshToken`, `TokenFile`, `Mailbox`
- `Accounts[].Source.SMTP`: `Server`, `Username`, `Password`, `Provider`, `ClientID`, `ClientSecret`, `Tenant`, `RefreshToken`, `TokenFile`, `From`
- Global and account `Filter`: `DefaultForwardTo`, `Rules[].ForwardTo`
- `Rollbar`: `AccessToken`, `Environment`
- `Notify.DingTalk` and `Notify.Telegram` fields when the matching direct environment variable is unset

Rules:

- Only valid `${VAR_NAME}` identifiers expand. Plain `$` characters and `$` regex anchors stay unchanged.
- Write `$${VAR_NAME}` for a literal `${VAR_NAME}`.
- Unset or empty referenced variables stop startup with an error.

## Two-Stage Mail Filtering (`Search` and `Filter`)

### Stage 1: Server Pre-Filter (`Search`)

Populated keys combine with `AND` in `UID SEARCH` (deleted messages are excluded unless `WithFlags` contains `\Deleted`):

- Flags: `Unseen`, `Seen`, `Flagged`, `Unflagged`, `Answered`, `Unanswered`, `WithFlags`, `WithoutFlags`
- Headers and body: `From`, `To`, `Cc`, `Bcc`, `Subject`, `Header` (map), `Body` (list), `Text` (list)
- Size and time: `Larger`, `Smaller` (bytes), `SinceAge` (such as `"168h"`), `Since`, `Before` (`YYYY-MM-DD` or RFC3339)

### Stage 2: Client Rule Chain (`Filter`)

`Filter.Rules` evaluates decoded headers from top to bottom and runs the first matching `Action`. Unmatched mail uses `DefaultAction` (`forward` by default) along with `DefaultTargetMailbox`, `DefaultForwardTo`, `DefaultSourceAction`, and `DefaultArchiveMailbox`.

Actions:

- `forward`: Deliver to `ForwardTo` over `Source.SMTP`, to `TargetMailbox` on `Target.IMAP`, or to both. Rule `SourceAction` (`keep`, `archive`, `delete`) overrides `DeleteSource`.
- `skip` (`ignore`): Keep the source message unread and skip it in the active cycle.
- `archive` (`move`): Move the source message to `ArchiveMailbox`.
- `delete` (`drop`, `discard`): Delete the source message.

`Match` keys combine with `AND` by default and nest with `All`, `Any`, and `Not`:

- Substring (case-insensitive): `From`, `To`, `Cc`, `Recipient`, `Subject`, `Headers` (`""` tests header presence)
- Regex (Go RE2): `FromRegex`, `ToRegex`, `RecipientRegex`, `SubjectRegex`, `HeadersRegex`
- Flags and size: `HasFlags`, `NotFlags`, `Larger`, `Smaller`

### Multi-Rule Routing Example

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
