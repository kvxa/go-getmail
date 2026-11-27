package observability

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/mail"
)

var (
	labels               = []string{"name"}
	stateLabels          = []string{"name", "state"}
	actionLabels         = []string{"name", "action"}
	accountState         = prometheus.NewDesc("mail_account_state", "State of mail accounts as numeric value.", labels, nil)
	accountStateInfo     = prometheus.NewDesc("mail_account_state_info", "State of mail accounts labeled by state name.", stateLabels, nil)
	accountMessagesTotal = prometheus.NewDesc("mail_account_messages_total", "Number of processed messages.", labels, nil)
	accountFilterTotal   = prometheus.NewDesc("mail_account_filter_actions_total", "Number of messages handled per filter action.", actionLabels, nil)
)

var trackedActions = []filter.Action{
	filter.ActionForward,
	filter.ActionSkip,
	filter.ActionArchive,
	filter.ActionDelete,
}

// Collector implements prometheus.Collector for mail Account workers.
type Collector struct {
	accounts []*mail.Account
}

// NewCollector creates a Prometheus Collector reading atomically from accounts.
func NewCollector(accounts []*mail.Account) *Collector {
	return &Collector{accounts: accounts}
}

// Describe implements prometheus.Collector.
func (cc *Collector) Describe(ch chan<- *prometheus.Desc) {
	prometheus.DescribeByCollect(cc, ch)
}

// Collect implements prometheus.Collector.
func (cc *Collector) Collect(ch chan<- prometheus.Metric) {
	for _, acc := range cc.accounts {
		currentState := acc.State()
		ch <- prometheus.MustNewConstMetric(
			accountState,
			prometheus.GaugeValue,
			float64(currentState),
			acc.Name,
		)
		for _, s := range mail.AllStates {
			value := 0.0
			if currentState == s {
				value = 1.0
			}
			ch <- prometheus.MustNewConstMetric(
				accountStateInfo,
				prometheus.GaugeValue,
				value,
				acc.Name,
				mail.StateName(s),
			)
		}
		ch <- prometheus.MustNewConstMetric(
			accountMessagesTotal,
			prometheus.CounterValue,
			float64(acc.MessagesTotal()),
			acc.Name,
		)
		for _, action := range trackedActions {
			ch <- prometheus.MustNewConstMetric(
				accountFilterTotal,
				prometheus.CounterValue,
				float64(acc.ActionTotal(action)),
				acc.Name,
				string(action),
			)
		}
	}
}
