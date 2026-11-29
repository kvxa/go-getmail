package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kvxa/go-getmail/internal/filter"
)

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "go-getmail.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadFromInheritanceAndAccountOverrides(t *testing.T) {
	path := writeTempConfig(t, `
DeleteSource: false
ArchiveMailbox: Kept
ReconnectDelay: 12
HandleDelay: 7
PreserveInternalDate: true

Search:
  Unseen: true

Filter:
  DefaultAction: forward
  Rules:
    - Name: global-rule
      Match:
        From: "@global.example"
      Action: skip

Accounts:
- Name: inherit
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
- Name: override
  DeleteSource: true
  ArchiveMailbox: CustomArchive
  ReconnectDelay: 45
  HandleDelay: 30
  PreserveInternalDate: false
  Search:
    From: "alerts@example.com"
  Filter:
    DefaultAction: skip
    Rules:
      - Name: account-rule
        Match:
          Subject: "VIP"
        Action: forward
        TargetMailbox: VIP
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
- Name: immediate
  HandleDelay: 0
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)

	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Accounts) != 3 {
		t.Fatalf("accounts=%d", len(cfg.Accounts))
	}

	inherit := cfg.Accounts[0]
	if inherit.EffectiveDeleteSource {
		t.Fatal("inherit EffectiveDeleteSource should be false")
	}
	if inherit.EffectiveArchiveMailbox != "Kept" || inherit.EffectiveReconnectDelay != 12 || inherit.EffectiveHandleDelay != 7 {
		t.Fatalf("inherit resolved fields mismatch: %+v", inherit)
	}
	if !inherit.EffectivePreserveInternalDate {
		t.Fatal("inherit EffectivePreserveInternalDate should be true")
	}
	if inherit.EffectiveSearch == nil || !inherit.EffectiveSearch.Unseen {
		t.Fatalf("inherit EffectiveSearch=%+v", inherit.EffectiveSearch)
	}
	if inherit.CompiledFilter == nil {
		t.Fatal("inherit CompiledFilter should be compiled from global Filter")
	}

	over := cfg.Accounts[1]
	if !over.EffectiveDeleteSource || over.EffectiveArchiveMailbox != "CustomArchive" || over.EffectiveReconnectDelay != 45 || over.EffectiveHandleDelay != 30 {
		t.Fatalf("override resolved fields mismatch: %+v", over)
	}
	if over.EffectivePreserveInternalDate {
		t.Fatal("override EffectivePreserveInternalDate should be false")
	}
	if over.EffectiveSearch == nil || over.EffectiveSearch.From != "alerts@example.com" || over.EffectiveSearch.Unseen {
		t.Fatalf("override EffectiveSearch=%+v", over.EffectiveSearch)
	}
	dec := over.CompiledFilter.Evaluate(filter.ParseMessageMeta(1, 100, nil, []byte("Subject: VIP Notice\r\n\r\n")))
	if dec.Action != filter.ActionForward || dec.TargetMailbox != "VIP" {
		t.Fatalf("override filter decision=%+v", dec)
	}

	if cfg.Accounts[2].EffectiveHandleDelay != 0 {
		t.Fatalf("immediate EffectiveHandleDelay=%d want 0", cfg.Accounts[2].EffectiveHandleDelay)
	}
}

func TestLoadFromDefaults(t *testing.T) {
	path := writeTempConfig(t, `
Accounts:
- Name: only
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HandleDelay != 5 || cfg.Accounts[0].EffectiveHandleDelay != 5 {
		t.Fatalf("default HandleDelay=%d", cfg.HandleDelay)
	}
	if !cfg.DeleteSource || !cfg.Accounts[0].EffectiveDeleteSource {
		t.Fatal("DeleteSource default should be true")
	}
	if cfg.ReconnectDelay != 30 || cfg.ArchiveMailbox != "Archive" {
		t.Fatalf("defaults: ReconnectDelay=%d ArchiveMailbox=%s", cfg.ReconnectDelay, cfg.ArchiveMailbox)
	}
	if cfg.PreserveInternalDate {
		t.Fatal("PreserveInternalDate default should be false")
	}
}

func TestLoadFromEnvironmentOverrides(t *testing.T) {
	path := writeTempConfig(t, `
Accounts:
- Name: only
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	t.Setenv("HANDLE_DELAY", "11")
	t.Setenv("DELETE_SOURCE", "false")
	t.Setenv("LOG_LEVEL", "debug")
	t.Setenv("METRICS_LISTEN_ADDRESS", "127.0.0.1:9191")
	t.Setenv("DINGTALK_WEBHOOK_URL", "https://example.com/ding")
	t.Setenv("DINGTALK_SECRET", "sec")
	t.Setenv("TELEGRAM_BOT_TOKEN", "token")
	t.Setenv("TELEGRAM_CHAT_ID", "123")
	t.Setenv("NOTIFY_FAILURE_THRESHOLD", "4")
	t.Setenv("NOTIFY_COOLDOWN_SECONDS", "60")

	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HandleDelay != 11 || cfg.Accounts[0].EffectiveHandleDelay != 11 {
		t.Fatalf("env HandleDelay=%d", cfg.HandleDelay)
	}
	if cfg.DeleteSource || cfg.Accounts[0].EffectiveDeleteSource {
		t.Fatal("env DELETE_SOURCE=false not applied")
	}
	if cfg.Logging == nil || cfg.Logging.Level != "debug" {
		t.Fatalf("env LOG_LEVEL=%+v", cfg.Logging)
	}
	if cfg.Metrics == nil || cfg.Metrics.ListenAddress != "127.0.0.1:9191" {
		t.Fatalf("env METRICS_LISTEN_ADDRESS=%+v", cfg.Metrics)
	}
	if cfg.Notify == nil || cfg.Notify.DingTalk == nil || cfg.Notify.Telegram == nil {
		t.Fatalf("notify not populated: %+v", cfg.Notify)
	}
	if cfg.Notify.FailureThreshold != 4 || cfg.Notify.CooldownSeconds != 60 {
		t.Fatalf("notify thresholds: %+v", cfg.Notify)
	}
}

func TestLoadFromFailsFastOnInvalidFilterOrSearch(t *testing.T) {
	badFilter := writeTempConfig(t, `
Accounts:
- Name: bad
  Filter:
    Rules:
      - Name: invalid-regex
        Match:
          SubjectRegex: "[unclosed"
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(badFilter); err == nil {
		t.Fatal("expected invalid regex error")
	}

	badSearch := writeTempConfig(t, `
Search:
  Unseen: true
  Seen: true
Accounts: []
`)
	if _, err := LoadFrom(badSearch); err == nil {
		t.Fatal("expected conflicting Search flags error")
	}
}

func TestLoadFromEnvPlaceholders(t *testing.T) {
	path := writeTempConfig(t, `
Rollbar:
  AccessToken: ${ROLLBAR_TOKEN}
  Environment: ${ROLLBAR_ENV}
Notify:
  DingTalk:
    WebhookUrl: https://oapi.dingtalk.com/robot/send?access_token=${DT_TOKEN}
    Secret: ${DT_SECRET}
  Telegram:
    BotToken: ${TG_TOKEN}
    ChatId: ${TG_CHAT}
    ApiEndpoint: ${TG_API}
Filter:
  DefaultForwardTo:
    - ${GLOBAL_FWD_TO}
Accounts:
- Name: work
  Filter:
    DefaultForwardTo:
      - ${ACC_DEFAULT_FWD_TO}
    Rules:
      - Name: regex-with-dollar
        Match:
          SubjectRegex: "^Invoice #[0-9]+$"
        Action: forward
        ForwardTo:
          - ${RULE_FWD_TO}
  Source:
    IMAP:
      Server: ${SRC_SERVER}
      Username: ${SRC_USER}
      Password: ${SRC_PASS}
      Mailbox: ${SRC_BOX}
    SMTP:
      Server: ${SRC_SMTP_SERVER}
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: literal$user
      Password: "p$ss-$${NOT_EXPANDED}-${123}-${TGT_PASS}"
      Mailbox: INBOX
`)

	t.Setenv("ROLLBAR_TOKEN", "rb-tok")
	t.Setenv("ROLLBAR_ENV", "prod")
	t.Setenv("DT_TOKEN", "dt-tok")
	t.Setenv("DT_SECRET", "dt-sec")
	t.Setenv("TG_TOKEN", "tg-tok")
	t.Setenv("TG_CHAT", "999")
	t.Setenv("TG_API", "https://tg.example.com")
	t.Setenv("GLOBAL_FWD_TO", "global@example.com")
	t.Setenv("ACC_DEFAULT_FWD_TO", "default@example.com")
	t.Setenv("RULE_FWD_TO", "rule@example.com")
	t.Setenv("SRC_SERVER", "src.example.com:993")
	t.Setenv("SRC_SMTP_SERVER", "smtp.example.com:465")
	t.Setenv("SRC_USER", "src@example.com")
	t.Setenv("SRC_PASS", "s3cr3t$val")
	t.Setenv("SRC_BOX", "INBOX/Work")
	t.Setenv("TGT_PASS", "end-secret")

	cfg, err := LoadFrom(path)
	if err != nil {
		t.Fatal(err)
	}

	acc := cfg.Accounts[0]
	if acc.Source.IMAP.Server != "src.example.com:993" ||
		acc.Source.IMAP.Username != "src@example.com" ||
		acc.Source.IMAP.Password != "s3cr3t$val" ||
		acc.Source.IMAP.Mailbox != "INBOX/Work" {
		t.Fatalf("unexpected Source.IMAP: %+v", acc.Source.IMAP)
	}
	if acc.Target.IMAP.Username != "literal$user" {
		t.Fatalf("unexpected Target.IMAP.Username: %q", acc.Target.IMAP.Username)
	}
	if acc.Target.IMAP.Password != "p$ss-${NOT_EXPANDED}-${123}-end-secret" {
		t.Fatalf("unexpected Target.IMAP.Password: %q", acc.Target.IMAP.Password)
	}
	if cfg.Rollbar == nil || cfg.Rollbar.AccessToken != "rb-tok" || cfg.Rollbar.Environment != "prod" {
		t.Fatalf("unexpected Rollbar: %+v", cfg.Rollbar)
	}
	if cfg.Notify == nil || cfg.Notify.DingTalk == nil ||
		cfg.Notify.DingTalk.WebhookUrl != "https://oapi.dingtalk.com/robot/send?access_token=dt-tok" ||
		cfg.Notify.DingTalk.Secret != "dt-sec" {
		t.Fatalf("unexpected DingTalk: %+v", cfg.Notify)
	}
	if cfg.Notify.Telegram == nil ||
		cfg.Notify.Telegram.BotToken != "tg-tok" ||
		cfg.Notify.Telegram.ChatId != "999" ||
		cfg.Notify.Telegram.ApiEndpoint != "https://tg.example.com" {
		t.Fatalf("unexpected Telegram: %+v", cfg.Notify.Telegram)
	}
	if cfg.Filter == nil || len(cfg.Filter.DefaultForwardTo) != 1 || cfg.Filter.DefaultForwardTo[0] != "global@example.com" {
		t.Fatalf("unexpected global Filter.DefaultForwardTo: %+v", cfg.Filter)
	}
	dec := acc.CompiledFilter.Evaluate(filter.ParseMessageMeta(1, 100, nil, []byte("Subject: Invoice #42\r\n\r\n")))
	if dec.Action != filter.ActionForward || len(dec.ForwardTo) != 1 || dec.ForwardTo[0] != "rule@example.com" {
		t.Fatalf("regex with $ anchor should still match and expand ForwardTo, got %+v", dec)
	}
	defaultDec := acc.CompiledFilter.Evaluate(filter.ParseMessageMeta(2, 100, nil, []byte("Subject: Other\r\n\r\n")))
	if defaultDec.Action != filter.ActionForward || len(defaultDec.ForwardTo) != 1 || defaultDec.ForwardTo[0] != "default@example.com" {
		t.Fatalf("expected expanded DefaultForwardTo, got %+v", defaultDec)
	}
}

func TestLoadFromEnvPlaceholdersErrorsAndDirectEnvNotDoubleExpanded(t *testing.T) {
	missingPath := writeTempConfig(t, `
Accounts:
- Name: missing-var
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: ${UNSET_IMAP_PASSWORD_TEST}
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(missingPath); err == nil || !strings.Contains(err.Error(), "UNSET_IMAP_PASSWORD_TEST") {
		t.Fatalf("expected unset env var error, got: %v", err)
	}

	t.Setenv("EMPTY_IMAP_PASSWORD_TEST", "")
	emptyPath := writeTempConfig(t, `
Accounts:
- Name: empty-var
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: ${EMPTY_IMAP_PASSWORD_TEST}
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(emptyPath); err == nil || !strings.Contains(err.Error(), "EMPTY_IMAP_PASSWORD_TEST") {
		t.Fatalf("expected empty env var error, got: %v", err)
	}

	t.Setenv("DINGTALK_SECRET", "raw-${NOT_A_PLACEHOLDER}")
	directEnvPath := writeTempConfig(t, `
Accounts:
- Name: ok
  Source:
    IMAP:
      Server: src.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
  Target:
    IMAP:
      Server: dst.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	cfg, err := LoadFrom(directEnvPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notify == nil || cfg.Notify.DingTalk == nil || cfg.Notify.DingTalk.Secret != "raw-${NOT_A_PLACEHOLDER}" {
		t.Fatalf("direct env var should not be double-expanded, got: %+v", cfg.Notify)
	}
}

func TestLoadFromPureSMTPInheritanceAndValidation(t *testing.T) {
	t.Setenv("SMTP_SERVER_TEST", "smtp.source.example.com:465")
	pureSMTPPath := writeTempConfig(t, `
Accounts:
- Name: pure-smtp
  Filter:
    DefaultAction: skip
    Rules:
      - Name: auto-forward-codes
        Match:
          Subject: "Code"
        Action: forward
        ForwardTo:
          - dest@target.example.com
        SourceAction: keep
  Source:
    IMAP:
      Server: imap.source.example.com:993
      Username: sender@source.example.com
      Password: app-secret
      Mailbox: INBOX
    SMTP:
      Server: ${SMTP_SERVER_TEST}
`)

	cfg, err := LoadFrom(pureSMTPPath)
	if err != nil {
		t.Fatalf("pure-smtp config should load without Target.IMAP: %v", err)
	}
	acc := cfg.Accounts[0]
	if acc.EffectiveSMTP.Server != "smtp.source.example.com:465" ||
		acc.EffectiveSMTP.Username != "sender@source.example.com" ||
		acc.EffectiveSMTP.Password != "app-secret" ||
		acc.EffectiveSMTP.From != "sender@source.example.com" ||
		acc.EffectiveSMTP.TLSMode != "auto" {
		t.Fatalf("unexpected EffectiveSMTP: %+v", acc.EffectiveSMTP)
	}

	missingSMTP := writeTempConfig(t, `
Accounts:
- Name: missing-smtp
  Filter:
    DefaultAction: skip
    Rules:
      - Name: needs-smtp
        Match:
          Subject: "Code"
        Action: forward
        ForwardTo:
          - dest@target.example.com
  Source:
    IMAP:
      Server: imap.source.example.com:993
      Username: sender@source.example.com
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(missingSMTP); err == nil || !strings.Contains(err.Error(), "Source.SMTP.Server") {
		t.Fatalf("expected missing Source.SMTP.Server error, got: %v", err)
	}

	missingTarget := writeTempConfig(t, `
Accounts:
- Name: missing-target
  Source:
    IMAP:
      Server: imap.source.example.com:993
      Username: sender@source.example.com
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(missingTarget); err == nil || !strings.Contains(err.Error(), "Target.IMAP.Server or ForwardTo") {
		t.Fatalf("expected missing Target.IMAP.Server or ForwardTo error, got: %v", err)
	}

	nonEmailUser := writeTempConfig(t, `
Accounts:
- Name: non-email-login
  Filter:
    DefaultAction: skip
    Rules:
      - Name: fwd
        Match:
          Subject: "Hi"
        Action: forward
        ForwardTo:
          - dest@target.example.com
  Source:
    IMAP:
      Server: imap.source.example.com:993
      Username: localuser
      Password: p
      Mailbox: INBOX
    SMTP:
      Server: smtp.source.example.com:587
`)
	if _, err := LoadFrom(nonEmailUser); err == nil || !strings.Contains(err.Error(), "Source.SMTP.From") {
		t.Fatalf("expected Source.SMTP.From validation error, got: %v", err)
	}

	if _, err := LoadFrom(filepath.Join("..", "..", "configs", "go-getmail.example.yaml")); err != nil {
		t.Fatalf("configs/go-getmail.example.yaml failed validation: %v", err)
	}
}

func TestLoadFromOAuth2InheritanceAndValidation(t *testing.T) {
	t.Setenv("OUTLOOK_USER", "alice@outlook.com")
	t.Setenv("OUTLOOK_REFRESH_TOKEN", "rt-env-secret")
	t.Setenv("CORP_TENANT", "contoso.onmicrosoft.com")

	oauthPath := writeTempConfig(t, `
Accounts:
- Name: outlook-router
  Filter:
    DefaultAction: skip
    Rules:
      - Name: fwd-otp
        Match:
          Subject: "Code"
        Action: forward
        ForwardTo:
          - dest@example.com
  Source:
    IMAP:
      Server: outlook.office365.com:993
      Username: ${OUTLOOK_USER}
      Provider: Outlook
      Tenant: ${CORP_TENANT}
      RefreshToken: ${OUTLOOK_REFRESH_TOKEN}
      Mailbox: INBOX
    SMTP:
      Server: smtp.office365.com:587
`)
	cfg, err := LoadFrom(oauthPath)
	if err != nil {
		t.Fatalf("LoadFrom OAuth2 config failed: %v", err)
	}
	acc := cfg.Accounts[0]
	if acc.Source.IMAP.Provider != "microsoft" {
		t.Fatalf("Provider=%q want microsoft", acc.Source.IMAP.Provider)
	}
	if acc.EffectiveSMTP.Provider != "microsoft" ||
		acc.EffectiveSMTP.Username != "alice@outlook.com" ||
		acc.EffectiveSMTP.Tenant != "contoso.onmicrosoft.com" ||
		acc.EffectiveSMTP.RefreshToken != "rt-env-secret" {
		t.Fatalf("EffectiveSMTP did not inherit OAuth2 fields: %+v", acc.EffectiveSMTP)
	}

	// Missing TokenFile and RefreshToken fails LoadFrom (daemon mode), but succeeds in LoadForAuth (CLI auth mode).
	preAuthPath := writeTempConfig(t, `
Accounts:
- Name: pre-auth
  Source:
    IMAP:
      Server: outlook.office365.com:993
      Username: user@outlook.com
      Provider: microsoft
      Mailbox: INBOX
  Target:
    IMAP:
      Server: imap.target.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(preAuthPath); err == nil || !strings.Contains(err.Error(), "requires TokenFile or RefreshToken") {
		t.Fatalf("expected missing TokenFile/RefreshToken error in LoadFrom, got: %v", err)
	}
	if _, err := LoadForAuth(preAuthPath); err != nil {
		t.Fatalf("LoadForAuth should allow unpopulated OAuth2 token before initial auth: %v", err)
	}

	badProvider := writeTempConfig(t, `
Accounts:
- Name: bad-provider
  Source:
    IMAP:
      Server: outlook.office365.com:993
      Username: user@outlook.com
      Provider: yahoo
      RefreshToken: rt
      Mailbox: INBOX
  Target:
    IMAP:
      Server: imap.target.example.com:993
      Username: u
      Password: p
      Mailbox: INBOX
`)
	if _, err := LoadFrom(badProvider); err == nil || !strings.Contains(err.Error(), "unsupported OAuth2 Provider") {
		t.Fatalf("expected unsupported provider error, got: %v", err)
	}
}
