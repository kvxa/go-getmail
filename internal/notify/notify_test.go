package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestNewNotifierNilWithoutChannels(t *testing.T) {
	if New(nil) != nil {
		t.Fatal("nil config")
	}
	if New(&Config{}) != nil {
		t.Fatal("empty notify")
	}
}

func TestNotifierDefaults(t *testing.T) {
	n := &Notifier{config: &Config{}}
	if n.FailureThreshold() != 3 {
		t.Fatalf("threshold=%d", n.FailureThreshold())
	}
	if n.Cooldown() != 30*time.Minute {
		t.Fatalf("cooldown=%s", n.Cooldown())
	}
	n.config.FailureThreshold = 5
	n.config.CooldownSeconds = 10
	if n.FailureThreshold() != 5 || n.Cooldown() != 10*time.Second {
		t.Fatal("custom values")
	}
}

func TestNotifyDingTalkAndTelegram(t *testing.T) {
	var dingBody map[string]any
	var tgBody map[string]any
	var dingQuery url.Values

	ding := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dingQuery = r.URL.Query()
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &dingBody)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer ding.Close()

	tg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/botTOKEN/sendMessage") {
			t.Fatalf("path=%s", r.URL.Path)
		}
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &tgBody)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer tg.Close()

	n := New(&Config{
		DingTalk: &DingTalkConfig{
			WebhookUrl: ding.URL + "/robot",
			Secret:     "secret",
		},
		Telegram: &TelegramConfig{
			BotToken:    "TOKEN",
			ChatId:      "42",
			ApiEndpoint: tg.URL,
		},
	})
	if n == nil {
		t.Fatal("notifier nil")
	}
	n.SetHTTPClient(&http.Client{Timeout: 3 * time.Second})

	if err := n.Notify(context.Background(), "subj", "body"); err != nil {
		t.Fatal(err)
	}
	if dingBody["msgtype"] != "text" {
		t.Fatalf("ding body=%v", dingBody)
	}
	if dingQuery.Get("timestamp") == "" || dingQuery.Get("sign") == "" {
		t.Fatalf("ding query missing sign: %v", dingQuery)
	}
	if tgBody["chat_id"] != "42" {
		t.Fatalf("tg body=%v", tgBody)
	}
	text, _ := tgBody["text"].(string)
	if !strings.Contains(text, "subj") || !strings.Contains(text, "body") {
		t.Fatalf("tg text=%q", text)
	}
}

func TestNotifyPartialSuccess(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer okSrv.Close()

	n := New(&Config{
		DingTalk: &DingTalkConfig{WebhookUrl: "http://127.0.0.1:1/fail"},
		Telegram: &TelegramConfig{
			BotToken:    "TOKEN",
			ChatId:      "1",
			ApiEndpoint: okSrv.URL,
		},
	})
	n.SetHTTPClient(&http.Client{Timeout: time.Second})
	if err := n.Notify(context.Background(), "s", "m"); err != nil {
		t.Fatalf("partial success should return nil: %v", err)
	}
}

func TestSingleLineError(t *testing.T) {
	if SingleLineError(nil) != "" {
		t.Fatal("nil")
	}
	err := errors.New("line1\n  line2\tline3")
	if got := SingleLineError(err); got != "line1 line2 line3" {
		t.Fatalf("got=%q", got)
	}
}
