package filter

import (
	"encoding/base64"
	"slices"
	"testing"
	"time"

	imap "github.com/emersion/go-imap"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestSearchConfigValidationAndBuild(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	t.Run("default empty search adds UNDELETED", func(t *testing.T) {
		var s *SearchConfig
		if !s.IsEmpty() {
			t.Fatal("nil SearchConfig should be empty")
		}
		c, err := s.BuildCriteria(now)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(c.WithoutFlags, imap.DeletedFlag) {
			t.Fatalf("expected WithoutFlags to contain \\Deleted, got %v", c.WithoutFlags)
		}
	})

	t.Run("rich criteria build", func(t *testing.T) {
		s := &SearchConfig{
			Unseen:       true,
			Flagged:      true,
			From:         "bot@github.com",
			To:           "dev@example.com",
			Subject:      "Alert",
			Header:       map[string]string{"X-Env": "prod"},
			Body:         []string{"urgent"},
			Larger:       128,
			Smaller:      1048576,
			SinceAge:     "24h",
			Before:       "2026-11-27",
			WithoutFlags: []string{"\\Draft"},
		}
		if s.IsEmpty() {
			t.Fatal("populated SearchConfig should not be empty")
		}
		c, err := s.BuildCriteria(now)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(c.WithoutFlags, imap.SeenFlag) || !slices.Contains(c.WithoutFlags, imap.DraftFlag) {
			t.Fatalf("WithoutFlags=%v", c.WithoutFlags)
		}
		if !slices.Contains(c.WithFlags, imap.FlaggedFlag) {
			t.Fatalf("WithFlags=%v", c.WithFlags)
		}
		if c.Header.Get("From") != "bot@github.com" || c.Header.Get("X-Env") != "prod" {
			t.Fatalf("Header=%v", c.Header)
		}
		if c.Larger != 128 || c.Smaller != 1048576 {
			t.Fatalf("size bounds: %d..%d", c.Larger, c.Smaller)
		}
		wantSince := now.Add(-24 * time.Hour)
		if !c.Since.Equal(wantSince) {
			t.Fatalf("Since=%v want %v", c.Since, wantSince)
		}
	})

	t.Run("conflicting flags rejected", func(t *testing.T) {
		cases := []*SearchConfig{
			{Unseen: true, Seen: true},
			{Flagged: true, Unflagged: true},
			{Answered: true, Unanswered: true},
			{Larger: 500, Smaller: 100},
			{Since: "2026-01-01", SinceAge: "24h"},
			{Since: "not-a-date"},
			{SinceAge: "-5h"},
		}
		for i, tc := range cases {
			if err := tc.Validate(); err == nil {
				t.Fatalf("case %d expected validation error", i)
			}
		}
	})
}

func TestDecodeMIMEHeaderUTF8AndGBK(t *testing.T) {
	utf8Raw := "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte("【账单】11月电子发票")) + "?="
	if got := DecodeMIMEHeader(utf8Raw); got != "【账单】11月电子发票" {
		t.Fatalf("UTF-8 decode got %q", got)
	}

	gbkBytes, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("系统告警通知"))
	if err != nil {
		t.Fatal(err)
	}
	gbkRaw := "=?GBK?B?" + base64.StdEncoding.EncodeToString(gbkBytes) + "?="
	if got := DecodeMIMEHeader(gbkRaw); got != "系统告警通知" {
		t.Fatalf("GBK decode got %q", got)
	}
}

func TestFilterEngineEvaluation(t *testing.T) {
	cfg := &FilterConfig{
		DefaultAction: "skip",
		Rules: []RuleConfig{
			{
				Name: "drop-spam",
				Match: MatchConfig{
					Any: []MatchConfig{
						{Headers: map[string]string{"X-Spam-Flag": "YES"}},
						{SubjectRegex: `(?i)\[spam\]`},
					},
				},
				Action: "delete",
			},
			{
				Name: "archive-large-newsletter",
				Match: MatchConfig{
					Headers: map[string]string{"List-Unsubscribe": ""},
					Larger:  1024,
				},
				Action:         "archive",
				ArchiveMailbox: "Filtered",
			},
			{
				Name: "route-bills",
				Match: MatchConfig{
					Subject: "电子发票",
					Not:     &MatchConfig{From: "ignore@example.com"},
				},
				Action:        "forward",
				TargetMailbox: "Finance/Bills",
			},
			{
				Name: "forward-vip-recipient",
				Match: MatchConfig{
					Recipient: "oncall@example.com",
				},
				Action: "forward",
			},
		},
	}

	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("spam rule deletes", func(t *testing.T) {
		meta := ParseMessageMeta(1, 200, nil, []byte("From: bad@example.com\r\nX-Spam-Flag: YES\r\nSubject: Offer\r\n\r\n"))
		dec := engine.Evaluate(meta)
		if dec.Action != ActionDelete || dec.RuleName != "drop-spam" {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("header existence and size archives", func(t *testing.T) {
		meta := ParseMessageMeta(2, 4096, nil, []byte("From: news@example.com\r\nList-Unsubscribe: <mailto:u@example.com>\r\nSubject: Weekly\r\n\r\n"))
		dec := engine.Evaluate(meta)
		if dec.Action != ActionArchive || dec.ArchiveMailbox != "Filtered" {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("RFC2047 Chinese subject routes to custom TargetMailbox", func(t *testing.T) {
		encodedSubj := "=?UTF-8?B?" + base64.StdEncoding.EncodeToString([]byte("您的 11 月电子发票已出炉")) + "?="
		raw := "From: billing@vendor.cn\r\nTo: me@example.com\r\nSubject: " + encodedSubj + "\r\n\r\n"
		meta := ParseMessageMeta(3, 512, nil, []byte(raw))
		dec := engine.Evaluate(meta)
		if dec.Action != ActionForward || dec.TargetMailbox != "Finance/Bills" {
			t.Fatalf("got %+v", dec)
		}
	})

	t.Run("Not condition prevents matching excluded sender", func(t *testing.T) {
		raw := "From: ignore@example.com\r\nSubject: 电子发票\r\n\r\n"
		meta := ParseMessageMeta(4, 512, nil, []byte(raw))
		dec := engine.Evaluate(meta)
		if dec.Action != ActionSkip || dec.RuleName != "default" {
			t.Fatalf("expected fallback skip, got %+v", dec)
		}
	})

	t.Run("Delivered-To matches Recipient", func(t *testing.T) {
		raw := "From: monitor@example.com\r\nDelivered-To: Oncall@Example.com\r\nSubject: Ping\r\n\r\n"
		meta := ParseMessageMeta(5, 300, nil, []byte(raw))
		dec := engine.Evaluate(meta)
		if dec.Action != ActionForward || dec.RuleName != "forward-vip-recipient" {
			t.Fatalf("got %+v", dec)
		}
	})
}

func TestFilterEngineRejectsInvalidConfig(t *testing.T) {
	cases := []*FilterConfig{
		{DefaultAction: "bogus"},
		{DefaultSourceAction: "bogus"},
		{DefaultForwardTo: []string{"not-an-email"}},
		{Rules: []RuleConfig{{Name: "empty"}}},
		{Rules: []RuleConfig{{Name: "bad-re", Match: MatchConfig{SubjectRegex: "("}}}},
		{Rules: []RuleConfig{{Name: "bad-act", Match: MatchConfig{From: "a"}, Action: "explode"}}},
		{Rules: []RuleConfig{{Name: "bad-rcpt", Match: MatchConfig{From: "a"}, Action: "forward", ForwardTo: []string{"bad-addr"}}}},
		{Rules: []RuleConfig{{Name: "crlf-rcpt", Match: MatchConfig{From: "a"}, Action: "forward", ForwardTo: []string{"a@b.com\r\nBcc: c@d.com"}}}},
		{Rules: []RuleConfig{{Name: "forwardto-on-skip", Match: MatchConfig{From: "a"}, Action: "skip", ForwardTo: []string{"a@b.com"}}}},
		{Rules: []RuleConfig{{Name: "sourceaction-on-delete", Match: MatchConfig{From: "a"}, Action: "delete", SourceAction: "keep"}}},
		{Rules: []RuleConfig{{Name: "bad-sourceaction", Match: MatchConfig{From: "a"}, Action: "forward", SourceAction: "vanish"}}},
	}
	for i, tc := range cases {
		if _, err := NewEngine(tc); err == nil {
			t.Fatalf("case %d expected compile error", i)
		}
	}
}

func TestFilterEngineSMTPForwardToAndSourceAction(t *testing.T) {
	cfg := &FilterConfig{
		DefaultAction:       "skip",
		DefaultForwardTo:    []string{"Default Dest <default@example.com>", "DEFAULT@example.com"},
		DefaultSourceAction: "keep",
		Rules: []RuleConfig{
			{
				Name:         "custom-smtp",
				Match:        MatchConfig{Subject: "Alert"},
				Action:       "forward",
				ForwardTo:    []string{"Oncall <oncall@example.com>", "backup@example.com", "ONCALL@example.com"},
				SourceAction: "archive",
			},
			{
				Name:   "inherit-default-smtp",
				Match:  MatchConfig{Subject: "Code"},
				Action: "forward",
			},
			{
				Name:          "explicit-imap-only",
				Match:         MatchConfig{Subject: "Invoice"},
				Action:        "forward",
				TargetMailbox: "Bills",
				SourceAction:  "delete",
			},
		},
	}

	engine, err := NewEngine(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !engine.NeedsSMTP() {
		t.Fatal("expected NeedsSMTP true")
	}
	if !engine.NeedsTargetIMAP() {
		t.Fatal("expected NeedsTargetIMAP true due to explicit-imap-only rule")
	}

	decAlert := engine.Evaluate(ParseMessageMeta(1, 100, nil, []byte("Subject: Prod Alert\r\n\r\n")))
	if !slices.Equal(decAlert.ForwardTo, []string{"oncall@example.com", "backup@example.com"}) {
		t.Fatalf("ForwardTo=%v", decAlert.ForwardTo)
	}
	if decAlert.SourceAction != SourceActionArchive || decAlert.TargetMailbox != "" {
		t.Fatalf("decAlert=%+v", decAlert)
	}

	decCode := engine.Evaluate(ParseMessageMeta(2, 100, nil, []byte("Subject: Login Code\r\n\r\n")))
	if !slices.Equal(decCode.ForwardTo, []string{"default@example.com"}) || decCode.SourceAction != SourceActionKeep {
		t.Fatalf("decCode=%+v", decCode)
	}

	decInvoice := engine.Evaluate(ParseMessageMeta(3, 100, nil, []byte("Subject: Invoice 99\r\n\r\n")))
	if len(decInvoice.ForwardTo) != 0 || decInvoice.TargetMailbox != "Bills" || decInvoice.SourceAction != SourceActionDelete {
		t.Fatalf("decInvoice=%+v", decInvoice)
	}

	// Pure SMTP engine does not require Target.IMAP
	pureSMTP, err := NewEngine(&FilterConfig{
		DefaultAction: "skip",
		Rules: []RuleConfig{
			{
				Name:      "smtp-only",
				Match:     MatchConfig{Subject: "OTP"},
				Action:    "forward",
				ForwardTo: []string{"dest@example.com"},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !pureSMTP.NeedsSMTP() || pureSMTP.NeedsTargetIMAP() {
		t.Fatalf("pureSMTP NeedsSMTP=%v NeedsTargetIMAP=%v", pureSMTP.NeedsSMTP(), pureSMTP.NeedsTargetIMAP())
	}
}

func TestSkippedTrackerValidityAndPruning(t *testing.T) {
	tr := NewSkippedTracker()
	tr.SyncValidity(100)
	tr.MarkSkipped(1, 3, 5)

	got := tr.FilterUnseen([]uint32{1, 2, 3, 4}, true)
	if !slices.Equal(got, []uint32{2, 4}) {
		t.Fatalf("got=%v want [2 4]", got)
	}
	// UID 5 was not in candidates and pruneMissing=true -> pruned
	if tr.Len() != 2 {
		t.Fatalf("tracker len=%d want 2", tr.Len())
	}

	// UIDVALIDITY change resets tracker
	tr.SyncValidity(101)
	if tr.Len() != 0 {
		t.Fatalf("expected reset on UIDVALIDITY change, len=%d", tr.Len())
	}
	gotAfterReset := tr.FilterUnseen([]uint32{1, 3}, false)
	if !slices.Equal(gotAfterReset, []uint32{1, 3}) {
		t.Fatalf("gotAfterReset=%v", gotAfterReset)
	}
}
