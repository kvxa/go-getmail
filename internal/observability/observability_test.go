package observability

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kvxa/go-getmail/internal/config"
	"github.com/kvxa/go-getmail/internal/mail"
)

func newTestAccount(name string, state mail.State, total uint64) *mail.Account {
	acc := mail.NewAccount(context.Background(), &config.AccountConfig{Name: name}, nil, nil, nil)
	acc.SetState(state)
	acc.AddMessagesTotal(total)
	return acc
}

func TestCollectorMetrics(t *testing.T) {
	acc := newTestAccount("acc", mail.WatchingState, 9)
	reg := prometheus.NewRegistry()
	if err := reg.Register(NewCollector([]*mail.Account{acc})); err != nil {
		t.Fatal(err)
	}

	expected := `
# HELP mail_account_filter_actions_total Number of messages handled per filter action.
# TYPE mail_account_filter_actions_total counter
mail_account_filter_actions_total{action="archive",name="acc"} 0
mail_account_filter_actions_total{action="delete",name="acc"} 0
mail_account_filter_actions_total{action="forward",name="acc"} 0
mail_account_filter_actions_total{action="skip",name="acc"} 0
# HELP mail_account_messages_total Number of processed messages.
# TYPE mail_account_messages_total counter
mail_account_messages_total{name="acc"} 9
# HELP mail_account_state State of mail accounts as numeric value.
# TYPE mail_account_state gauge
mail_account_state{name="acc"} 4
# HELP mail_account_state_info State of mail accounts labeled by state name.
# TYPE mail_account_state_info gauge
mail_account_state_info{name="acc",state="connected"} 0
mail_account_state_info{name="acc",state="connecting"} 0
mail_account_state_info{name="acc",state="handling"} 0
mail_account_state_info{name="acc",state="initial"} 0
mail_account_state_info{name="acc",state="shutdown"} 0
mail_account_state_info{name="acc",state="watching"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(expected),
		"mail_account_messages_total",
		"mail_account_state",
		"mail_account_state_info",
		"mail_account_filter_actions_total",
	); err != nil {
		t.Fatal(err)
	}
}

func TestHealthEndpointsAndConcurrency(t *testing.T) {
	accounts := []*mail.Account{
		newTestAccount("a", mail.WatchingState, 3),
		newTestAccount("b", mail.HandlingState, 1),
	}
	mux := NewHealthMux(context.Background(), accounts)

	t.Run("healthz ok", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("readyz ok when all ready", func(t *testing.T) {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
		var body HealthResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if !body.Ready || body.Status != "ok" || len(body.Accounts) != 2 {
			t.Fatalf("body=%+v", body)
		}
	})

	t.Run("readyz degraded", func(t *testing.T) {
		accounts[1].SetState(mail.ConnectingState)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
		}
	})

	t.Run("concurrent atomic state updates and scrapes", func(t *testing.T) {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				accounts[0].SetState(mail.WatchingState)
				accounts[0].AddMessagesTotal(1)
				accounts[0].SetState(mail.HandlingState)
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = BuildHealth(accounts)
			}
		}()
		wg.Wait()
	})
}

func TestHealthzShuttingDownAndNoAccounts(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	mux := NewHealthMux(ctx, []*mail.Account{newTestAccount("a", mail.WatchingState, 0)})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body.String())
	}

	empty := BuildHealth(nil)
	if empty.Ready || empty.Status != "no_accounts" {
		t.Fatalf("empty=%+v", empty)
	}
}
