package observability

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/mail"
)

// HealthAccount represents per-account health and message counters in JSON probes.
type HealthAccount struct {
	Name          string `json:"name"`
	State         int    `json:"state"`
	StateName     string `json:"state_name"`
	Messages      uint64 `json:"messages_total"`
	SkippedTotal  uint64 `json:"skipped_total"`
	ArchivedTotal uint64 `json:"archived_total"`
	DeletedTotal  uint64 `json:"deleted_total"`
	Ready         bool   `json:"ready"`
}

// HealthResponse represents the aggregate readiness and status payload.
type HealthResponse struct {
	Status   string          `json:"status"`
	Ready    bool            `json:"ready"`
	Accounts []HealthAccount `json:"accounts"`
}

// AccountReady reports whether a mail.State is considered healthy/ready.
func AccountReady(state mail.State) bool {
	return state == mail.WatchingState || state == mail.HandlingState || state == mail.ConnectedState
}

// BuildHealth snapshots all account states atomically into a HealthResponse.
func BuildHealth(accounts []*mail.Account) HealthResponse {
	items := make([]HealthAccount, 0, len(accounts))
	readyCount := 0
	for _, acc := range accounts {
		st := acc.State()
		ready := AccountReady(st)
		if ready {
			readyCount++
		}
		items = append(items, HealthAccount{
			Name:          acc.Name,
			State:         int(st),
			StateName:     mail.StateName(st),
			Messages:      acc.MessagesTotal(),
			SkippedTotal:  acc.ActionTotal(filter.ActionSkip),
			ArchivedTotal: acc.ActionTotal(filter.ActionArchive),
			DeletedTotal:  acc.ActionTotal(filter.ActionDelete),
			Ready:         ready,
		})
	}

	allReady := len(accounts) > 0 && readyCount == len(accounts)
	status := "ok"
	if !allReady {
		status = "degraded"
	}
	if len(accounts) == 0 {
		status = "no_accounts"
	}

	return HealthResponse{
		Status:   status,
		Ready:    allReady,
		Accounts: items,
	}
}

func writeJSON(w http.ResponseWriter, statusCode int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_ = json.NewEncoder(w).Encode(body)
}

// NewHealthMux creates an HTTP ServeMux exposing /healthz, /readyz, and /health.
func NewHealthMux(ctx context.Context, accounts []*mail.Account) *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if ctx.Err() != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "shutting_down",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if ctx.Err() != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "shutting_down",
			})
			return
		}
		health := BuildHealth(accounts)
		if !health.Ready {
			writeJSON(w, http.StatusServiceUnavailable, health)
			return
		}
		writeJSON(w, http.StatusOK, health)
	})

	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if ctx.Err() != nil {
			health := BuildHealth(accounts)
			health.Status = "shutting_down"
			health.Ready = false
			writeJSON(w, http.StatusServiceUnavailable, health)
			return
		}
		health := BuildHealth(accounts)
		statusCode := http.StatusOK
		if !health.Ready {
			statusCode = http.StatusServiceUnavailable
		}
		writeJSON(w, statusCode, health)
	})

	return mux
}
