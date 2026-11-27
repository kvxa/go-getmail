package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	imap "github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend/memory"
	client "github.com/emersion/go-imap/client"
	"github.com/emersion/go-imap/server"

	"github.com/kvxa/go-getmail/internal/config"
	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/notify"
)

func TestStateNameAndBootstrapHelpers(t *testing.T) {
	if ShouldHandleBootstrap(0) {
		t.Fatal("empty mailbox should skip bootstrap")
	}
	if !ShouldHandleBootstrap(1) {
		t.Fatal("non-empty mailbox should run bootstrap")
	}

	cases := map[State]string{
		InitialState:    "initial",
		ConnectingState: "connecting",
		ConnectedState:  "connected",
		WatchingState:   "watching",
		HandlingState:   "handling",
		ShutdownState:   "shutdown",
		State(99):       "unknown",
	}
	for s, want := range cases {
		if got := StateName(s); got != want {
			t.Fatalf("StateName(%d)=%q want %q", s, got, want)
		}
	}
}

func TestMailboxErrorHelpers(t *testing.T) {
	if !IsMissingMailboxError(errors.New("NO [TRYCREATE] Mailbox does not exist")) {
		t.Fatal("expected missing mailbox true")
	}
	if IsMissingMailboxError(errors.New("permission denied")) {
		t.Fatal("expected missing mailbox false")
	}
	if !IsMailboxExistsError(errors.New("Mailbox already exists")) {
		t.Fatal("expected mailbox exists true")
	}
}

func TestAccountNotificationThresholdCooldownAndRecovery(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		if text, _ := body["text"].(string); text == "" {
			t.Fatal("empty alert text")
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	n := notify.New(&notify.Config{
		FailureThreshold: 2,
		CooldownSeconds:  60,
		Telegram: &notify.TelegramConfig{
			BotToken:    "TOKEN",
			ChatId:      "1",
			ApiEndpoint: srv.URL,
		},
	})
	n.SetHTTPClient(srv.Client())

	acc := &Account{
		Name:           "acc",
		ReconnectDelay: 3,
		ctx:            context.Background(),
		notifier:       n,
	}

	acc.notifyConnectionFailure(errors.New("fail-1"))
	if hits.Load() != 0 || acc.alerting {
		t.Fatal("should not notify before threshold")
	}
	acc.notifyConnectionFailure(errors.New("fail-2"))
	if hits.Load() != 1 || !acc.alerting {
		t.Fatalf("hits=%d alerting=%v", hits.Load(), acc.alerting)
	}
	acc.notifyConnectionFailure(errors.New("fail-3"))
	if hits.Load() != 1 {
		t.Fatal("cooldown should suppress")
	}

	acc.notifyConnectionRecovered()
	if acc.failureCount != 0 || acc.alerting || hits.Load() != 2 {
		t.Fatalf("recovery state: failures=%d alerting=%v hits=%d", acc.failureCount, acc.alerting, hits.Load())
	}

	acc.notifyMessageHandlingFailure(errors.New("boom"))
	acc.notifyMessageHandlingFailure(errors.New("boom"))
	if hits.Load() != 3 {
		t.Fatalf("handle failure hits=%d want 3", hits.Load())
	}
}

func startMemoryIMAPServer(t *testing.T) (addr string) {
	t.Helper()
	be := memory.New()
	srv := server.New(be)
	srv.AllowInsecureAuth = true

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})
	return ln.Addr().String()
}

func plainDialAndAuth(_ context.Context, s *ServerConn) (*client.Client, error) {
	c, err := client.Dial(s.Server)
	if err != nil {
		return nil, err
	}
	if err := c.Login(s.Username, s.Password); err != nil {
		_ = c.Logout()
		return nil, err
	}
	return c, nil
}

func seedMailboxMessage(t *testing.T, addr, mailbox string, flags []string, raw string) {
	t.Helper()
	c, err := client.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Logout() }()
	if err := c.Login("username", "password"); err != nil {
		t.Fatal(err)
	}
	if err := c.Append(mailbox, flags, time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC), bytes.NewReader([]byte(raw))); err != nil {
		t.Fatal(err)
	}
}

func countMailboxMessages(t *testing.T, addr, mailbox string) uint32 {
	t.Helper()
	c, err := client.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Logout() }()
	if err := c.Login("username", "password"); err != nil {
		t.Fatal(err)
	}
	st, err := c.Status(mailbox, []imap.StatusItem{imap.StatusMessages})
	if err != nil {
		t.Fatalf("status %s: %v", mailbox, err)
	}
	return st.Messages
}

func TestEndToEndTwoStageSearchAndRuleRouting(t *testing.T) {
	srcAddr := startMemoryIMAPServer(t)
	dstAddr := startMemoryIMAPServer(t)

	// Clear default demo message in memory backend INBOX before seeding test fixtures.
	c, err := client.Dial(srcAddr)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Login("username", "password"); err != nil {
		t.Fatal(err)
	}
	st, err := c.Select("INBOX", false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Messages > 0 {
		seq := new(imap.SeqSet)
		seq.AddRange(1, st.Messages)
		_ = c.Store(seq, imap.AddFlags, []interface{}{imap.DeletedFlag}, nil)
		_ = c.Expunge(nil)
	}
	_ = c.Logout()

	cDst, err := client.Dial(dstAddr)
	if err != nil {
		t.Fatal(err)
	}
	_ = cDst.Login("username", "password")
	stDst, _ := cDst.Select("INBOX", false)
	if stDst.Messages > 0 {
		seq := new(imap.SeqSet)
		seq.AddRange(1, stDst.Messages)
		_ = cDst.Store(seq, imap.AddFlags, []interface{}{imap.DeletedFlag}, nil)
		_ = cDst.Expunge(nil)
	}
	_ = cDst.Logout()

	// Seed 5 messages on source:
	// 1. Already \Seen -> Stage 1 Search (Unseen: true) ignores it on server
	seedMailboxMessage(t, srcAddr, "INBOX", []string{imap.SeenFlag},
		"From: boss@example.com\r\nSubject: Invoice Old\r\n\r\nAlready read.\r\n")
	// 2. Unseen invoice -> Routed to target "Bills" (auto-created)
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: billing@vendor.com\r\nSubject: Monthly Invoice #42\r\n\r\nPlease pay.\r\n")
	// 3. Unseen newsletter -> Archived on source to "Filtered" (auto-created)
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: news@digest.com\r\nList-Unsubscribe: <mailto:unsub@digest.com>\r\nSubject: Digest\r\n\r\nNews.\r\n")
	// 4. Unseen spam -> Deleted & expunged on source
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: spam@bad.example\r\nX-Spam: YES\r\nSubject: Win Prize\r\n\r\nSpam.\r\n")
	// 5. Unseen casual chat -> Falls into DefaultAction: skip (kept unread in source INBOX)
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: friend@example.com\r\nSubject: Coffee tomorrow?\r\n\r\nLet's meet.\r\n")

	engine, err := filter.NewEngine(&filter.FilterConfig{
		DefaultAction: "skip",
		Rules: []filter.RuleConfig{
			{
				Name:          "route-invoices",
				Match:         filter.MatchConfig{SubjectRegex: `(?i)invoice`},
				Action:        "forward",
				TargetMailbox: "Bills",
			},
			{
				Name:           "archive-news",
				Match:          filter.MatchConfig{Headers: map[string]string{"List-Unsubscribe": ""}},
				Action:         "archive",
				ArchiveMailbox: "Filtered",
			},
			{
				Name:   "delete-spam",
				Match:  filter.MatchConfig{Headers: map[string]string{"X-Spam": "YES"}},
				Action: "delete",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	accCfg := &config.AccountConfig{
		Name:                          "e2e",
		EffectiveDeleteSource:         true,
		EffectiveArchiveMailbox:       "Archive",
		EffectivePreserveInternalDate: true,
		EffectiveSearch:               &filter.SearchConfig{Unseen: true},
		CompiledFilter:                engine,
		Source: config.EndpointSourceConfig{
			IMAP: config.IMAPServerConfig{
				Server:   srcAddr,
				Username: "username",
				Password: "password",
				Mailbox:  "INBOX",
			},
		},
		Target: config.EndpointTargetConfig{
			IMAP: config.IMAPServerConfig{
				Server:   dstAddr,
				Username: "username",
				Password: "password",
				Mailbox:  "INBOX",
			},
		},
	}

	acc := NewAccount(context.Background(), accCfg, nil, nil, nil)
	acc.dialFn = plainDialAndAuth

	if err := acc.handle(); err != nil {
		t.Fatalf("first handle failed: %v", err)
	}

	// Verify counters
	if acc.MessagesTotal() != 1 || acc.ActionTotal(filter.ActionForward) != 1 {
		t.Fatalf("forward count=%d/%d want 1", acc.MessagesTotal(), acc.ActionTotal(filter.ActionForward))
	}
	if acc.ActionTotal(filter.ActionArchive) != 1 {
		t.Fatalf("archive count=%d want 1", acc.ActionTotal(filter.ActionArchive))
	}
	if acc.ActionTotal(filter.ActionDelete) != 1 {
		t.Fatalf("delete count=%d want 1", acc.ActionTotal(filter.ActionDelete))
	}
	if acc.ActionTotal(filter.ActionSkip) != 1 {
		t.Fatalf("skip count=%d want 1", acc.ActionTotal(filter.ActionSkip))
	}

	// Verify mailbox contents:
	// Source INBOX keeps msg #1 (Seen) + msg #5 (Skipped Unseen) = 2 messages
	if got := countMailboxMessages(t, srcAddr, "INBOX"); got != 2 {
		t.Fatalf("source INBOX messages=%d want 2", got)
	}
	// Source Filtered has msg #3 = 1 message
	if got := countMailboxMessages(t, srcAddr, "Filtered"); got != 1 {
		t.Fatalf("source Filtered messages=%d want 1", got)
	}
	// Target Bills has msg #2 = 1 message; Target INBOX has 0
	if got := countMailboxMessages(t, dstAddr, "Bills"); got != 1 {
		t.Fatalf("target Bills messages=%d want 1", got)
	}
	if got := countMailboxMessages(t, dstAddr, "INBOX"); got != 0 {
		t.Fatalf("target INBOX messages=%d want 0", got)
	}

	// Run a second handle() pass: skipped message #5 must NOT be re-evaluated!
	if err := acc.handle(); err != nil {
		t.Fatalf("second handle failed: %v", err)
	}
	if acc.ActionTotal(filter.ActionSkip) != 1 {
		t.Fatalf("skipped message was re-processed on second handle: skipTotal=%d", acc.ActionTotal(filter.ActionSkip))
	}
}
