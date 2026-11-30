package mail

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	imap "github.com/emersion/go-imap"
	"github.com/emersion/go-imap/backend/memory"
	client "github.com/emersion/go-imap/client"
	"github.com/emersion/go-imap/server"
	"github.com/emersion/go-sasl"

	"github.com/kvxa/go-getmail/internal/config"
	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/notify"
	"github.com/kvxa/go-getmail/internal/oauth"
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

	acc := NewAccount(context.Background(), accCfg, nil)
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

type recordedSMTPMessage struct {
	AuthMech string
	AuthUser string
	MailFrom string
	RcptTo   []string
	Data     string
}

type memorySMTPServer struct {
	addr      string
	authMechs string
	wantUser  string
	wantPass  string

	mu       sync.Mutex
	messages []recordedSMTPMessage
}

func startMemorySMTPServer(t *testing.T, authMechs, wantUser, wantPass string) *memorySMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &memorySMTPServer{
		addr:      ln.Addr().String(),
		authMechs: authMechs,
		wantUser:  wantUser,
		wantPass:  wantPass,
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go srv.handleConn(conn)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
	})
	return srv
}

func (s *memorySMTPServer) recorded() []recordedSMTPMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]recordedSMTPMessage, len(s.messages))
	copy(out, s.messages)
	return out
}

func (s *memorySMTPServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	writeLine := func(line string) {
		_, _ = fmt.Fprintf(conn, "%s\r\n", line)
	}

	writeLine("220 127.0.0.1 ESMTP test ready")

	var (
		authed   bool
		authMech string
		authUser string
		mailFrom string
		rcptTo   []string
	)

	for {
		rawLine, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line := strings.TrimRight(rawLine, "\r\n")
		upper := strings.ToUpper(line)

		switch {
		case strings.HasPrefix(upper, "EHLO ") || strings.HasPrefix(upper, "HELO "):
			writeLine("250-127.0.0.1")
			if s.authMechs != "" {
				writeLine("250 AUTH " + s.authMechs)
			} else {
				writeLine("250 SIZE 52428800")
			}

		case strings.HasPrefix(upper, "AUTH PLAIN"):
			initial := strings.TrimSpace(line[len("AUTH PLAIN"):])
			if initial == "" {
				writeLine("334 ")
				next, err := r.ReadString('\n')
				if err != nil {
					return
				}
				initial = strings.TrimSpace(next)
			}
			decoded, err := base64.StdEncoding.DecodeString(initial)
			parts := bytes.Split(decoded, []byte{0})
			if err != nil || len(parts) != 3 || string(parts[1]) != s.wantUser || string(parts[2]) != s.wantPass {
				writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			authed = true
			authMech = "PLAIN"
			authUser = string(parts[1])
			writeLine("235 2.7.0 Authentication successful")

		case strings.HasPrefix(upper, "AUTH LOGIN"):
			writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Username:")))
			uLine, err := r.ReadString('\n')
			if err != nil {
				return
			}
			uBytes, uErr := base64.StdEncoding.DecodeString(strings.TrimSpace(uLine))
			writeLine("334 " + base64.StdEncoding.EncodeToString([]byte("Password:")))
			pLine, err := r.ReadString('\n')
			if err != nil {
				return
			}
			pBytes, pErr := base64.StdEncoding.DecodeString(strings.TrimSpace(pLine))
			if uErr != nil || pErr != nil || string(uBytes) != s.wantUser || string(pBytes) != s.wantPass {
				writeLine("535 5.7.8 Authentication credentials invalid")
				continue
			}
			authed = true
			authMech = "LOGIN"
			authUser = string(uBytes)
			writeLine("235 2.7.0 Authentication successful")

		case strings.HasPrefix(upper, "AUTH XOAUTH2"):
			initial := strings.TrimSpace(line[len("AUTH XOAUTH2"):])
			if initial == "" {
				writeLine("334 ")
				next, err := r.ReadString('\n')
				if err != nil {
					return
				}
				initial = strings.TrimSpace(next)
			}
			decoded, err := base64.StdEncoding.DecodeString(initial)
			expectPayload := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", s.wantUser, s.wantPass)
			if err != nil || string(decoded) != expectPayload {
				errChallenge := base64.StdEncoding.EncodeToString([]byte(`{"status":"401","schemes":"Bearer"}`))
				writeLine("334 " + errChallenge)
				_, _ = r.ReadString('\n')
				writeLine("535 5.7.3 Authentication unsuccessful")
				continue
			}
			authed = true
			authMech = "XOAUTH2"
			authUser = s.wantUser
			writeLine("235 2.7.0 Authentication successful")

		case strings.HasPrefix(upper, "MAIL FROM:"):
			if s.authMechs != "" && !authed {
				writeLine("530 5.7.0 Authentication required")
				continue
			}
			addr := strings.TrimSpace(line[len("MAIL FROM:"):])
			mailFrom = strings.Trim(addr, "<>")
			rcptTo = nil
			writeLine("250 2.1.0 OK")

		case strings.HasPrefix(upper, "RCPT TO:"):
			addr := strings.TrimSpace(line[len("RCPT TO:"):])
			rcptTo = append(rcptTo, strings.Trim(addr, "<>"))
			writeLine("250 2.1.5 OK")

		case upper == "DATA":
			writeLine("354 End data with <CR><LF>.<CR><LF>")
			var dataBuf strings.Builder
			for {
				dLine, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if dLine == ".\r\n" || dLine == ".\n" {
					break
				}
				if strings.HasPrefix(dLine, "..") {
					dLine = dLine[1:]
				}
				dataBuf.WriteString(dLine)
			}
			s.mu.Lock()
			s.messages = append(s.messages, recordedSMTPMessage{
				AuthMech: authMech,
				AuthUser: authUser,
				MailFrom: mailFrom,
				RcptTo:   append([]string(nil), rcptTo...),
				Data:     dataBuf.String(),
			})
			s.mu.Unlock()
			mailFrom = ""
			rcptTo = nil
			writeLine("250 2.0.0 Queued")

		case upper == "RSET":
			mailFrom = ""
			rcptTo = nil
			writeLine("250 2.0.0 OK")

		case upper == "NOOP":
			writeLine("250 2.0.0 OK")

		case upper == "QUIT":
			writeLine("221 2.0.0 Bye")
			return

		default:
			writeLine("500 Unrecognized command")
		}
	}
}

func clearMemoryInbox(t *testing.T, addr string) {
	t.Helper()
	c, err := client.Dial(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Logout() }()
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
}

func TestPrepareSMTPForwardGmailRawLoopAndRewriteFrom(t *testing.T) {
	fixedNow := time.Date(2026, 11, 28, 3, 0, 0, 0, time.UTC)
	origRaw := "DKIM-Signature: v=1; a=rsa-sha256; d=vendor.com; s=sel; b=abc123==\r\n" +
		"From: Billing Team <billing@vendor.com>\r\n" +
		"To: user@source.example.com\r\n" +
		"Subject: Receipt #88\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n" +
		"\r\n" +
		"Exact body bytes preserved.\r\n"

	t.Run("Gmail-style raw redirect preserves original headers and DKIM byte-for-byte", func(t *testing.T) {
		payload, active, err := PrepareSMTPForward([]byte(origRaw), ForwardBuildOptions{
			SenderEmail: "user@source.example.com",
			FromHeader:  "user@source.example.com",
			Recipients:  []string{"dest@target.example.com", "user@source.example.com"}, // self is filtered out
			RewriteFrom: false,
			Now:         fixedNow,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(active) != 1 || active[0] != "dest@target.example.com" {
			t.Fatalf("active=%v want [dest@target.example.com]", active)
		}
		got := string(payload)
		if !strings.HasSuffix(got, origRaw) {
			t.Fatalf("expected original RFC 5322 message to remain untouched at suffix, got:\n%s", got)
		}
		for _, header := range []string{
			"Resent-From: user@source.example.com\r\n",
			"Resent-To: dest@target.example.com\r\n",
			"X-Forwarded-To: dest@target.example.com\r\n",
			"X-Forwarded-For: user@source.example.com dest@target.example.com\r\n",
			"Auto-Submitted: auto-forwarded\r\n",
		} {
			if !strings.Contains(got, header) {
				t.Fatalf("missing prepended header %q in:\n%s", header, got)
			}
		}

		// Multi-hop forwarding (dest@target.example.com -> third@final.example.com) succeeds,
		// while looping back to user@source.example.com is suppressed.
		hop2Payload, hop2Active, err := PrepareSMTPForward(payload, ForwardBuildOptions{
			SenderEmail: "dest@target.example.com",
			Recipients:  []string{"user@source.example.com", "third@final.example.com"},
			Now:         fixedNow,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(hop2Active) != 1 || hop2Active[0] != "third@final.example.com" || len(hop2Payload) == 0 {
			t.Fatalf("unexpected multi-hop result: active=%v", hop2Active)
		}
	})

	t.Run("RewriteFrom rewrites From without injecting external Reply-To", func(t *testing.T) {
		payload, active, err := PrepareSMTPForward([]byte(origRaw), ForwardBuildOptions{
			SenderEmail: "user@source.example.com",
			Recipients:  []string{"dest@target.example.com"},
			RewriteFrom: true,
			Now:         fixedNow,
		})
		if err != nil || len(active) != 1 {
			t.Fatalf("err=%v active=%v", err, active)
		}
		got := string(payload)
		if !strings.Contains(got, `From: "Billing Team (billing@vendor.com)" <user@source.example.com>`) {
			t.Fatalf("expected rewritten From header, got:\n%s", got)
		}
		if !strings.Contains(got, "X-Original-From: Billing Team <billing@vendor.com>\r\n") {
			t.Fatalf("expected X-Original-From preserving original sender, got:\n%s", got)
		}
		if strings.Contains(got, "\nReply-To:") || strings.HasPrefix(got, "Reply-To:") {
			t.Fatalf("expected no Reply-To header when RewriteFrom=true, got:\n%s", got)
		}
		if !strings.HasSuffix(got, "\r\n\r\nExact body bytes preserved.\r\n") {
			t.Fatalf("expected MIME body preserved intact, got:\n%s", got)
		}
	})

	t.Run("RewriteFrom moves folded external Reply-To into X-Original-Reply-To", func(t *testing.T) {
		rawWithReplyTo := "From: Rewards <noreply@nxrewards.com>\r\n" +
			"Reply-To: Customer Service\r\n" +
			" <support@completesavings.co.uk>\r\n" +
			"To: user@att.net\r\n" +
			"Subject: Monthly Reward\r\n" +
			"\r\n" +
			"Reward body.\r\n"

		payload, active, err := PrepareSMTPForward([]byte(rawWithReplyTo), ForwardBuildOptions{
			SenderEmail: "user@att.net",
			Recipients:  []string{"dest@target.example.com"},
			RewriteFrom: true,
			Now:         fixedNow,
		})
		if err != nil || len(active) != 1 {
			t.Fatalf("err=%v active=%v", err, active)
		}
		got := string(payload)
		if !strings.Contains(got, `From: "Rewards (noreply@nxrewards.com)" <user@att.net>`) {
			t.Fatalf("expected rewritten From header, got:\n%s", got)
		}
		if !strings.Contains(got, "X-Original-From: Rewards <noreply@nxrewards.com>\r\n") {
			t.Fatalf("expected X-Original-From header, got:\n%s", got)
		}
		if !strings.Contains(got, "X-Original-Reply-To: Customer Service <support@completesavings.co.uk>\r\n") {
			t.Fatalf("expected X-Original-Reply-To header, got:\n%s", got)
		}
		if strings.Contains(got, "\nReply-To:") || strings.HasPrefix(got, "Reply-To:") ||
			strings.Contains(got, " <support@completesavings.co.uk>\r\nTo:") {
			t.Fatalf("expected original folded Reply-To header to be stripped completely, got:\n%s", got)
		}
	})
}

func TestEndToEndPureSMTPForwardAndSourceActions(t *testing.T) {
	srcAddr := startMemoryIMAPServer(t)
	clearMemoryInbox(t, srcAddr)
	smtpSrv := startMemorySMTPServer(t, "PLAIN LOGIN", "username@source.example.com", "password")

	// 1. OTP code -> Forward via SMTP + SourceAction: keep (stays unread in INBOX, not re-sent on next pass)
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: auth@service.com\r\nTo: username@source.example.com\r\nSubject: Your OTP Code 123456\r\n\r\nCode is 123456.\r\n")
	// 2. Invoice -> Forward via SMTP + SourceAction: archive to "ForwardedArchive"
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: billing@service.com\r\nTo: username@source.example.com\r\nSubject: Tax Invoice\r\n\r\nAttached invoice.\r\n")
	// 3. Alert -> Forward via SMTP + SourceAction: delete
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: ops@service.com\r\nTo: username@source.example.com\r\nSubject: Server Alert\r\n\r\nCPU high.\r\n")
	// 4. Looping message -> Already has X-Forwarded-To: main@target.example.com -> suppressed and kept safely
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"X-Forwarded-To: main@target.example.com\r\nFrom: auth@service.com\r\nSubject: Your OTP Code Loop\r\n\r\nLoop.\r\n")

	engine, err := filter.NewEngine(&filter.FilterConfig{
		DefaultAction: "skip",
		Rules: []filter.RuleConfig{
			{
				Name:         "forward-otp-keep",
				Match:        filter.MatchConfig{Subject: "OTP Code"},
				Action:       "forward",
				ForwardTo:    []string{"main@target.example.com"},
				SourceAction: "keep",
			},
			{
				Name:           "forward-invoice-archive",
				Match:          filter.MatchConfig{Subject: "Tax Invoice"},
				Action:         "forward",
				ForwardTo:      []string{"finance@target.example.com", "audit@target.example.com"},
				SourceAction:   "archive",
				ArchiveMailbox: "ForwardedArchive",
			},
			{
				Name:         "forward-alert-delete",
				Match:        filter.MatchConfig{Subject: "Server Alert"},
				Action:       "forward",
				ForwardTo:    []string{"oncall@target.example.com"},
				SourceAction: "delete",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	accCfg := &config.AccountConfig{
		Name:                    "pure-smtp-e2e",
		EffectiveDeleteSource:   true,
		EffectiveArchiveMailbox: "Archive",
		CompiledFilter:          engine,
		Source: config.EndpointSourceConfig{
			IMAP: config.IMAPServerConfig{
				Server:   srcAddr,
				Username: "username",
				Password: "password",
				Mailbox:  "INBOX",
			},
			SMTP: config.SMTPServerConfig{
				Server:   smtpSrv.addr,
				Username: "username@source.example.com",
				TLSMode:  "none",
			},
		},
	}

	acc := NewAccount(context.Background(), accCfg, nil)
	acc.dialFn = plainDialAndAuth

	// Verify Account.init() succeeds without Target.IMAP and probes Source.SMTP
	if err := acc.init(); err != nil {
		t.Fatalf("init failed for pure-SMTP account: %v", err)
	}
	_ = acc.close()

	if err := acc.handle(); err != nil {
		t.Fatalf("first handle failed: %v", err)
	}

	sent := smtpSrv.recorded()
	if len(sent) != 3 {
		t.Fatalf("expected 3 SMTP deliveries (looping message suppressed), got %d", len(sent))
	}
	if sent[0].AuthMech != "PLAIN" || sent[0].MailFrom != "username@source.example.com" {
		t.Fatalf("unexpected envelope/auth on sent[0]: %+v", sent[0])
	}
	if !strings.Contains(sent[0].Data, "X-Forwarded-To: main@target.example.com") ||
		!strings.Contains(sent[0].Data, "From: auth@service.com") {
		t.Fatalf("expected Gmail-style raw redirect headers on sent[0], got:\n%s", sent[0].Data)
	}
	if len(sent[1].RcptTo) != 2 {
		t.Fatalf("expected 2 RCPT TO addresses for invoice, got %v", sent[1].RcptTo)
	}

	if acc.MessagesTotal() != 3 || acc.ActionTotal(filter.ActionForward) != 3 {
		t.Fatalf("forward counters=%d/%d want 3", acc.MessagesTotal(), acc.ActionTotal(filter.ActionForward))
	}

	// Source INBOX retains kept OTP (#1) + loop-suppressed OTP (#4) = 2 messages
	if got := countMailboxMessages(t, srcAddr, "INBOX"); got != 2 {
		t.Fatalf("source INBOX count=%d want 2", got)
	}
	// ForwardedArchive receives archived invoice (#2) = 1 message
	if got := countMailboxMessages(t, srcAddr, "ForwardedArchive"); got != 1 {
		t.Fatalf("source ForwardedArchive count=%d want 1", got)
	}

	// Second handle() must not re-send the kept message (#1) or loop-suppressed message (#4)
	if err := acc.handle(); err != nil {
		t.Fatalf("second handle failed: %v", err)
	}
	if got := len(smtpSrv.recorded()); got != 3 {
		t.Fatalf("expected no duplicate SMTP sends on second handle, got %d", got)
	}
}

func TestEndToEndDualTargetIMAPAndSMTPLoginAuth(t *testing.T) {
	srcAddr := startMemoryIMAPServer(t)
	dstAddr := startMemoryIMAPServer(t)
	clearMemoryInbox(t, srcAddr)
	clearMemoryInbox(t, dstAddr)
	smtpSrv := startMemorySMTPServer(t, "LOGIN", "username@source.example.com", "password")

	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: secops@example.com\r\nSubject: Critical Audit Event\r\n\r\nAudit body.\r\n")

	engine, err := filter.NewEngine(&filter.FilterConfig{
		DefaultAction: "skip",
		Rules: []filter.RuleConfig{
			{
				Name:          "dual-route",
				Match:         filter.MatchConfig{Subject: "Critical Audit"},
				Action:        "forward",
				TargetMailbox: "SecurityAudit",
				ForwardTo:     []string{"siem@target.example.com"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	acc := NewAccount(context.Background(), &config.AccountConfig{
		Name:                  "dual-e2e",
		EffectiveDeleteSource: true,
		CompiledFilter:        engine,
		Source: config.EndpointSourceConfig{
			IMAP: config.IMAPServerConfig{
				Server:   srcAddr,
				Username: "username",
				Password: "password",
				Mailbox:  "INBOX",
			},
			SMTP: config.SMTPServerConfig{
				Server:   smtpSrv.addr,
				Username: "username@source.example.com",
				TLSMode:  "none",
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
	}, nil)
	acc.dialFn = plainDialAndAuth

	if err := acc.handle(); err != nil {
		t.Fatalf("dual handle failed: %v", err)
	}

	sent := smtpSrv.recorded()
	if len(sent) != 1 || sent[0].AuthMech != "LOGIN" || sent[0].RcptTo[0] != "siem@target.example.com" {
		t.Fatalf("unexpected SMTP delivery: %+v", sent)
	}
	if got := countMailboxMessages(t, dstAddr, "SecurityAudit"); got != 1 {
		t.Fatalf("target SecurityAudit count=%d want 1", got)
	}
	if got := countMailboxMessages(t, srcAddr, "INBOX"); got != 0 {
		t.Fatalf("source INBOX count=%d want 0 after DeleteSource=true", got)
	}
	if acc.MessagesTotal() != 1 {
		t.Fatalf("MessagesTotal=%d want 1", acc.MessagesTotal())
	}
}

type testXOAuth2SASLServer struct {
	conn      server.Conn
	be        *memory.Backend
	wantUser  string
	wantToken func() string
	step      int
}

func (s *testXOAuth2SASLServer) Next(response []byte) ([]byte, bool, error) {
	if s.step > 0 {
		return nil, true, errors.New("XOAUTH2 authentication failed")
	}
	s.step = 1
	expect := fmt.Sprintf("user=%s\x01auth=Bearer %s\x01\x01", s.wantUser, s.wantToken())
	if string(response) != expect {
		return []byte(`{"status":"401","schemes":"Bearer"}`), false, nil
	}
	user, err := s.be.Login(nil, "username", "password")
	if err != nil {
		return nil, true, err
	}
	s.conn.Context().State = imap.AuthenticatedState
	s.conn.Context().User = user
	return nil, true, nil
}

func startMemoryXOAuth2IMAPServer(t *testing.T, wantUser string, wantToken func() string) string {
	t.Helper()
	be := memory.New()
	srv := server.New(be)
	srv.AllowInsecureAuth = true
	srv.EnableAuth(oauth.XOAuth2Mechanism, func(conn server.Conn) sasl.Server {
		return &testXOAuth2SASLServer{
			conn:      conn,
			be:        be,
			wantUser:  wantUser,
			wantToken: wantToken,
		}
	})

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

func TestEndToEndOutlookXOAuth2IMAPAndSMTPSharedTokenRefresh(t *testing.T) {
	var (
		tokenCalls  atomic.Int32
		activeToken atomic.Value
	)
	activeToken.Store("bearer-tok-1")

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if got := r.Form.Get("client_id"); got != oauth.ThunderbirdClientID {
			t.Errorf("client_id=%q want %q", got, oauth.ThunderbirdClientID)
		}
		tokenCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.Form.Get("refresh_token") {
		case "initial-outlook-rt":
			_, _ = io.WriteString(w, `{"access_token":"bearer-tok-1","token_type":"Bearer","refresh_token":"rotated-outlook-rt","expires_in":3600}`)
		case "rotated-outlook-rt":
			_, _ = io.WriteString(w, `{"access_token":"bearer-tok-2","token_type":"Bearer","refresh_token":"rotated-outlook-rt-2","expires_in":3600}`)
		default:
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		}
	}))
	defer tokenSrv.Close()

	outlookUser := "user@outlook.com"
	srcAddr := startMemoryXOAuth2IMAPServer(t, outlookUser, func() string {
		return activeToken.Load().(string)
	})
	clearMemoryInbox(t, srcAddr)
	seedMailboxMessage(t, srcAddr, "INBOX", nil,
		"From: noreply@microsoft.com\r\nTo: user@outlook.com\r\nSubject: Security Code 987654\r\n\r\nYour code is 987654.\r\n")

	smtpSrv := startMemorySMTPServer(t, "XOAUTH2", outlookUser, "bearer-tok-1")

	engine, err := filter.NewEngine(&filter.FilterConfig{
		DefaultAction: "skip",
		Rules: []filter.RuleConfig{
			{
				Name:         "fwd-security-code",
				Match:        filter.MatchConfig{Subject: "Security Code"},
				Action:       "forward",
				ForwardTo:    []string{"archive@target.example.com"},
				SourceAction: "delete",
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	tokenFile := filepath.Join(t.TempDir(), "outlook-token.json")
	imapCfg := config.IMAPServerConfig{
		Server:       srcAddr,
		Username:     outlookUser,
		Provider:     "microsoft",
		RefreshToken: "initial-outlook-rt",
		TokenFile:    tokenFile,
		Mailbox:      "INBOX",
	}
	smtpCfg, err := config.ResolveSMTPConfig(imapCfg, config.SMTPServerConfig{
		Server:  smtpSrv.addr,
		TLSMode: "none",
	})
	if err != nil {
		t.Fatal(err)
	}

	acc := NewAccount(context.Background(), &config.AccountConfig{
		Name:                  "outlook-xoauth2",
		EffectiveDeleteSource: true,
		EffectiveSMTP:         smtpCfg,
		CompiledFilter:        engine,
		Source: config.EndpointSourceConfig{
			IMAP: imapCfg,
			SMTP: smtpCfg,
		},
	}, nil)
	acc.Source.OAuth.TokenURL = tokenSrv.URL
	acc.Source.OAuth.HTTPClient = tokenSrv.Client()
	acc.SMTP.OAuth.TokenURL = tokenSrv.URL
	acc.SMTP.OAuth.HTTPClient = tokenSrv.Client()
	acc.dialFn = func(ctx context.Context, s *ServerConn) (*client.Client, error) {
		c, err := client.Dial(s.Server)
		if err != nil {
			return nil, err
		}
		if err := s.AuthenticateClient(ctx, c); err != nil {
			_ = c.Logout()
			return nil, err
		}
		return c, nil
	}

	if err := acc.handle(); err != nil {
		t.Fatalf("XOAUTH2 handle failed: %v", err)
	}

	// IMAP and SMTP must share the single refreshed bearer token without duplicate /token requests.
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("token endpoint calls=%d want 1", got)
	}
	sent := smtpSrv.recorded()
	if len(sent) != 1 || sent[0].AuthMech != "XOAUTH2" || sent[0].AuthUser != outlookUser {
		t.Fatalf("unexpected XOAUTH2 SMTP delivery: %+v", sent)
	}

	persisted, err := oauth.LoadTokenFile(tokenFile)
	if err != nil {
		t.Fatalf("LoadTokenFile: %v", err)
	}
	if persisted.RefreshToken != "rotated-outlook-rt" {
		t.Fatalf("persisted RefreshToken=%q want rotated-outlook-rt", persisted.RefreshToken)
	}

	// Simulate early revocation of bearer-tok-1 on the IMAP server: first attempt fails and invalidates
	// the cached access token; immediate retry refreshes via rotated-outlook-rt and succeeds.
	activeToken.Store("bearer-tok-2")
	if err := acc.handle(); err == nil {
		t.Fatal("expected first handle after server token rotation to fail with XOAUTH2 401")
	}
	if err := acc.handle(); err != nil {
		t.Fatalf("second handle should auto-refresh invalidated access token and succeed: %v", err)
	}
	if got := tokenCalls.Load(); got != 2 {
		t.Fatalf("token endpoint calls after invalidation=%d want 2", got)
	}
}

type idleTimeoutListener struct {
	net.Listener
	readIdleTimeout time.Duration
	doneCount       *atomic.Int32
}

func (l *idleTimeoutListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &idleTimeoutConn{
		Conn:            c,
		readIdleTimeout: l.readIdleTimeout,
		doneCount:       l.doneCount,
	}, nil
}

type idleTimeoutConn struct {
	net.Conn
	readIdleTimeout time.Duration
	doneCount       *atomic.Int32
}

func (c *idleTimeoutConn) Read(p []byte) (int, error) {
	if c.readIdleTimeout > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.readIdleTimeout))
	}
	n, err := c.Conn.Read(p)
	if n > 0 && bytes.Contains(bytes.ToUpper(p[:n]), []byte("DONE\r\n")) {
		c.doneCount.Add(1)
	}
	if err != nil {
		_ = c.Conn.Close()
	}
	return n, err
}

func TestIdleWatchRenewsBeforeServerTimeout(t *testing.T) {
	var doneCount atomic.Int32
	be := memory.New()
	srv := server.New(be)
	srv.AllowInsecureAuth = true

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srcAddr := rawLn.Addr().String()

	wrappedLn := &idleTimeoutListener{
		Listener:        rawLn,
		readIdleTimeout: 0,
		doneCount:       &doneCount,
	}
	go func() {
		_ = srv.Serve(wrappedLn)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})
	clearMemoryInbox(t, srcAddr)

	// Start a second server that strictly drops idle connections after 180ms without client traffic.
	rawIdleLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	strictSrv := server.New(be)
	strictSrv.AllowInsecureAuth = true
	strictLn := &idleTimeoutListener{
		Listener:        rawIdleLn,
		readIdleTimeout: 180 * time.Millisecond,
		doneCount:       &doneCount,
	}
	go func() {
		_ = strictSrv.Serve(strictLn)
	}()
	t.Cleanup(func() {
		_ = strictSrv.Close()
	})
	strictAddr := rawIdleLn.Addr().String()

	smtpSrv := startMemorySMTPServer(t, "PLAIN", "user@att.net", "password")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	acc := NewAccount(ctx, &config.AccountConfig{
		Name:                    "att-idle",
		EffectiveDeleteSource:   true,
		EffectiveReconnectDelay: 5,
		Source: config.EndpointSourceConfig{
			IMAP: config.IMAPServerConfig{
				Server:   strictAddr,
				Username: "username",
				Password: "password",
				Mailbox:  "INBOX",
			},
			SMTP: config.SMTPServerConfig{
				Server:   smtpSrv.addr,
				Username: "user@att.net",
				Password: "password",
				TLSMode:  "none",
			},
		},
	}, nil)
	acc.dialFn = plainDialAndAuth

	if err := acc.init(); err != nil {
		t.Fatalf("init: %v", err)
	}
	if acc.Source.idle.LogoutTimeout != 4*time.Minute {
		t.Fatalf("default LogoutTimeout=%s want 4m0s", acc.Source.idle.LogoutTimeout)
	}
	_ = acc.close()

	doneCount.Store(0)
	acc.idleLogoutTimeout = 40 * time.Millisecond
	runDone := make(chan error, 1)
	go func() {
		runDone <- acc.Run()
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && doneCount.Load() < 4 {
		time.Sleep(15 * time.Millisecond)
	}
	if got := doneCount.Load(); got < 4 {
		cancel()
		<-runDone
		t.Fatalf("expected IDLE DONE renewal at least 4 times without server disconnect, got %d", got)
	}
	if st := acc.State(); st != WatchingState {
		cancel()
		<-runDone
		t.Fatalf("expected account to remain in WatchingState across IDLE renewals, got %s", StateName(st))
	}

	cancel()
	if err := <-runDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run exit err=%v want context.Canceled", err)
	}
}
