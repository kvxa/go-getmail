package config

import (
	"os"
	"path/filepath"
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
