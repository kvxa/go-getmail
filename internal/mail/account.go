package mail

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	idle "github.com/emersion/go-imap-idle"
	client "github.com/emersion/go-imap/client"
	log "github.com/sirupsen/logrus"

	"github.com/kvxa/go-getmail/internal/config"
	"github.com/kvxa/go-getmail/internal/filter"
	"github.com/kvxa/go-getmail/internal/notify"
	"github.com/kvxa/go-getmail/internal/oauth"
)

// State represents the runtime lifecycle state of an Account worker.
type State int32

const (
	InitialState    State = 0
	ConnectingState State = 1 << 0
	ConnectedState  State = 1 << 1
	WatchingState   State = 1 << 2
	HandlingState   State = 1 << 3
	ShutdownState   State = 1 << 4
)

// AllStates lists every lifecycle state exposed in Prometheus state_info metrics.
var AllStates = []State{
	InitialState,
	ConnectingState,
	ConnectedState,
	WatchingState,
	HandlingState,
	ShutdownState,
}

// StateName returns the human-readable label for a State.
func StateName(state State) string {
	switch state {
	case InitialState:
		return "initial"
	case ConnectingState:
		return "connecting"
	case ConnectedState:
		return "connected"
	case WatchingState:
		return "watching"
	case HandlingState:
		return "handling"
	case ShutdownState:
		return "shutdown"
	default:
		return "unknown"
	}
}

// ShouldHandleBootstrap reports whether the initial mailbox snapshot on connect
// warrants running a message handling pass.
func ShouldHandleBootstrap(messages uint32) bool {
	return messages > 0
}

// DialFunc dials and authenticates an IMAP client connection.
type DialFunc func(ctx context.Context, srv *ServerConn) (*client.Client, error)

// Account manages the IDLE watch, filtering, forwarding, and alerting loop for a single mail account.
type Account struct {
	Name                 string
	DeleteSource         bool
	ArchiveMailbox       string
	ReconnectDelay       int
	HandleDelay          int
	PreserveInternalDate bool

	Source fetchSource
	SMTP   SMTPConn
	Target fetchTarget

	searchCfg    *filter.SearchConfig
	filterEngine *filter.Engine
	skipped      *filter.SkippedTracker

	state         atomic.Int32
	messagesTotal atomic.Uint64
	forwardTotal  atomic.Uint64
	skipTotal     atomic.Uint64
	archiveTotal  atomic.Uint64
	deleteTotal   atomic.Uint64

	ctx               context.Context
	notifier          *notify.Notifier
	failureCount      int
	alerting          bool
	lastConnectWarn   time.Time
	lastHandleWarn    time.Time
	tokenMu           sync.Mutex
	tokenSources      map[string]*oauth.ManagedTokenSource
	dialFn            DialFunc
	smtpDialFn        SMTPDialFunc
	idleLogoutTimeout time.Duration
}

type messageHandlingError struct {
	err error
}

func (e messageHandlingError) Error() string {
	return e.err.Error()
}

func (e messageHandlingError) Unwrap() error {
	return e.err
}

// NewAccount constructs an Account worker from a resolved AccountConfig.
func NewAccount(
	ctx context.Context,
	cfg *config.AccountConfig,
	notifier *notify.Notifier,
) *Account {
	smtpCfg := cfg.EffectiveSMTP
	if smtpCfg.Server == "" && strings.TrimSpace(cfg.Source.SMTP.Server) != "" {
		if resolved, err := config.ResolveSMTPConfig(cfg.Source.IMAP, cfg.Source.SMTP); err == nil {
			smtpCfg = resolved
		} else {
			smtpCfg = cfg.Source.SMTP
		}
	}

	acc := &Account{
		Name:                 cfg.Name,
		DeleteSource:         cfg.EffectiveDeleteSource,
		ArchiveMailbox:       cfg.EffectiveArchiveMailbox,
		ReconnectDelay:       cfg.EffectiveReconnectDelay,
		HandleDelay:          cfg.EffectiveHandleDelay,
		PreserveInternalDate: cfg.EffectivePreserveInternalDate,
		Source: fetchSource{
			ServerConn: ServerConn{
				Server:   cfg.Source.IMAP.Server,
				Username: cfg.Source.IMAP.Username,
				Password: cfg.Source.IMAP.Password,
				Provider: cfg.Source.IMAP.Provider,
				OAuth:    cfg.Source.IMAP.OAuthParams(),
				Mailbox:  cfg.Source.IMAP.Mailbox,
			},
		},
		SMTP: SMTPConn{
			Server:      smtpCfg.Server,
			Username:    smtpCfg.Username,
			Password:    smtpCfg.Password,
			Provider:    smtpCfg.Provider,
			OAuth:       smtpCfg.OAuthParams(),
			From:        smtpCfg.From,
			TLSMode:     smtpCfg.TLSMode,
			RewriteFrom: smtpCfg.RewriteFrom,
		},
		Target: fetchTarget{
			ServerConn: ServerConn{
				Server:   cfg.Target.IMAP.Server,
				Username: cfg.Target.IMAP.Username,
				Password: cfg.Target.IMAP.Password,
				Provider: cfg.Target.IMAP.Provider,
				OAuth:    cfg.Target.IMAP.OAuthParams(),
				Mailbox:  cfg.Target.IMAP.Mailbox,
			},
		},
		searchCfg:    cfg.EffectiveSearch,
		filterEngine: cfg.CompiledFilter,
		skipped:      filter.NewSkippedTracker(),
		ctx:          ctx,
		notifier:     notifier,
		tokenSources: make(map[string]*oauth.ManagedTokenSource),
		dialFn:       defaultDialAndAuth,
		smtpDialFn:   defaultDialAndAuthSMTP,
	}
	acc.Source.account = acc
	acc.SMTP.account = acc
	acc.Target.account = acc
	return acc
}

func (a *Account) hasTargetIMAP() bool {
	return strings.TrimSpace(a.Target.Server) != ""
}

func (a *Account) hasSourceSMTP() bool {
	return strings.TrimSpace(a.SMTP.Server) != ""
}

func (a *Account) sharedTokenSource(ctx context.Context, p oauth.Params) (*oauth.ManagedTokenSource, error) {
	a.tokenMu.Lock()
	defer a.tokenMu.Unlock()
	if a.tokenSources == nil {
		a.tokenSources = make(map[string]*oauth.ManagedTokenSource)
	}
	key := p.CacheKey()
	if ts, ok := a.tokenSources[key]; ok {
		return ts, nil
	}
	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = ctx
	}
	ts, err := oauth.NewManagedTokenSource(baseCtx, p)
	if err != nil {
		return nil, err
	}
	a.tokenSources[key] = ts
	return ts, nil
}

// State returns the current lifecycle state atomically.
func (a *Account) State() State {
	return State(a.state.Load())
}

// SetState updates the lifecycle state atomically (also usable in tests).
func (a *Account) SetState(s State) {
	a.state.Store(int32(s))
}

// MessagesTotal returns the total number of forwarded messages atomically.
func (a *Account) MessagesTotal() uint64 {
	return a.messagesTotal.Load()
}

// AddMessagesTotal increments the forwarded message counter (also usable in tests).
func (a *Account) AddMessagesTotal(n uint64) {
	a.messagesTotal.Add(n)
}

// ActionTotal returns the cumulative count of messages processed under a filter Action.
func (a *Account) ActionTotal(action filter.Action) uint64 {
	switch action {
	case filter.ActionForward:
		return a.forwardTotal.Load()
	case filter.ActionSkip:
		return a.skipTotal.Load()
	case filter.ActionArchive:
		return a.archiveTotal.Load()
	case filter.ActionDelete:
		return a.deleteTotal.Load()
	default:
		return 0
	}
}

func (a *Account) addActionCount(action filter.Action, n uint64) {
	if n == 0 {
		return
	}
	switch action {
	case filter.ActionForward:
		a.forwardTotal.Add(n)
	case filter.ActionSkip:
		a.skipTotal.Add(n)
	case filter.ActionArchive:
		a.archiveTotal.Add(n)
	case filter.ActionDelete:
		a.deleteTotal.Add(n)
	}
}

// LogSummary emits the startup mapping log entry for this account.
func (a *Account) LogSummary() {
	switch {
	case a.hasTargetIMAP() && a.hasSourceSMTP():
		a.log().Infof("%s --> %s (smtp via %s)", a.Source.Server, a.Target.Server, a.SMTP.Server)
	case a.hasSourceSMTP():
		a.log().Infof("%s --> smtp:%s", a.Source.Server, a.SMTP.Server)
	default:
		a.log().Infof("%s --> %s", a.Source.Server, a.Target.Server)
	}
}

// Run executes the persistent connect, IDLE watch, and reconnect loop until ctx is canceled.
func (a *Account) Run() error {
	defer a.close()

	for {
		select {
		case <-a.ctx.Done():
			a.log().Info("Account stopped")
			return a.ctx.Err()
		default:
		}

		err := a.init()
		if err != nil {
			if a.ctx.Err() != nil {
				return a.ctx.Err()
			}
			a.log().Error(err)
			a.notifyConnectionFailure(err)
			_ = a.close()
			a.waitReconnect()
			continue
		}
		a.notifyConnectionRecovered()

		err = a.watch()
		if err != nil {
			if a.ctx.Err() != nil {
				return a.ctx.Err()
			}
			var handlingErr messageHandlingError
			if errors.As(err, &handlingErr) {
				a.log().Error(err)
				a.notifyMessageHandlingFailure(handlingErr.err)
			}
		}
		_ = a.close()
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		a.waitReconnect()
	}
}

func (a *Account) init() error {
	a.Source.account = a
	a.SMTP.account = a
	a.Target.account = a
	a.SetState(ConnectingState)

	if err := a.Source.openIMAP(); err != nil {
		return err
	}
	if err := a.Source.closeIMAP(); err != nil {
		return err
	}
	if a.hasTargetIMAP() {
		if err := a.Target.openIMAP(); err != nil {
			return err
		}
		if err := a.Target.closeIMAP(); err != nil {
			return err
		}
	}
	if a.hasSourceSMTP() {
		if err := a.SMTP.probe(); err != nil {
			return err
		}
	}
	if err := a.Source.openIDLE(); err != nil {
		return err
	}
	if err := a.Source.initIDLE(); err != nil {
		return err
	}
	a.SetState(ConnectedState)
	return nil
}

func (a *Account) close() error {
	a.SetState(ShutdownState)
	var firstErr error
	if err := a.Source.closeIDLE(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := a.Source.closeIMAP(); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := a.Target.closeIMAP(); err != nil && firstErr == nil {
		firstErr = err
	}
	a.SetState(InitialState)
	return firstErr
}

func (a *Account) watch() error {
	prev := a.State()
	defer a.SetState(prev)
	a.SetState(WatchingState)

	a.log().Info("Begin idling")

	ctx, cancel := context.WithCancel(a.ctx)
	defer cancel()

	idleErrors := make(chan error, 1)
	go func() {
		idleErrors <- a.Source.idle.IdleWithFallback(ctx.Done(), 0)
	}()

	stopIdle := func() {
		cancel()
		if a.Source.idleconn == nil {
			<-idleErrors
			return
		}
		waitTimer := time.NewTimer(5 * time.Second)
		defer waitTimer.Stop()
		select {
		case <-idleErrors:
		case <-waitTimer.C:
			_ = a.Source.idleconn.Terminate()
			<-idleErrors
		}
	}

	var timer *time.Timer
	var timerC <-chan time.Time
	stopTimer := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timerC = nil
	}
	defer stopTimer()

	scheduleHandle := func() {
		delay := time.Duration(a.HandleDelay) * time.Second
		if timer == nil {
			a.log().Infof("Waiting %s before handling", delay)
			timer = time.NewTimer(delay)
			timerC = timer.C
			return
		}
		a.log().Infof("Resetting handle delay to %s", delay)
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(delay)
	}

	bootstrap := true
	pending := false
	handling := false

	runHandle := func() error {
		for {
			handling = true
			err := a.handle()
			handling = false
			if err != nil {
				return err
			}
			if !pending {
				return nil
			}
			pending = false
			a.log().Info("Pending mailbox update after handle")
			if a.HandleDelay > 0 {
				scheduleHandle()
				return nil
			}
		}
	}

	for {
		select {
		case <-ctx.Done():
			a.log().Info("Shutdown requested, stopping idle watch")
			stopIdle()
			return ctx.Err()
		case update := <-a.Source.updates:
			a.log().Infof("New update: %#v", update)
			mailboxUpdate, ok := update.(*client.MailboxUpdate)
			if !ok {
				continue
			}
			if bootstrap {
				bootstrap = false
				var messages uint32
				if mailboxUpdate.Mailbox != nil {
					messages = mailboxUpdate.Mailbox.Messages
				}
				if !ShouldHandleBootstrap(messages) {
					a.log().Info("Skipping bootstrap handle for empty mailbox")
					continue
				}
				a.log().Infof("Bootstrap mailbox has %d messages, scheduling handle", messages)
			}
			if handling {
				pending = true
				a.log().Info("Mailbox update during handle, marked pending")
				continue
			}
			if a.HandleDelay <= 0 {
				if err := runHandle(); err != nil {
					stopIdle()
					return messageHandlingError{err: err}
				}
				continue
			}
			scheduleHandle()
		case <-timerC:
			stopTimer()
			if handling {
				pending = true
				continue
			}
			if err := runHandle(); err != nil {
				stopIdle()
				return messageHandlingError{err: err}
			}
		case err := <-idleErrors:
			a.log().Warnf("Not idling anymore: %v", err)
			return err
		}
	}
}

func (a *Account) waitReconnect() {
	delay := time.Duration(a.ReconnectDelay) * time.Second
	if delay < time.Second {
		delay = time.Second
	}
	a.log().Infof("Reconnecting in %s", delay)

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-a.ctx.Done():
	case <-timer.C:
	}
}

func (a *Account) reconnectDelayText() string {
	delay := time.Duration(a.ReconnectDelay) * time.Second
	if delay < time.Second {
		delay = time.Second
	}
	return delay.String()
}

func (a *Account) log() *log.Entry {
	state := a.State()
	return log.WithFields(log.Fields{
		"name":       a.Name,
		"state":      int(state),
		"state_name": StateName(state),
	})
}

// Keep idle import referenced on fetchSource in account lifecycle.
var _ *idle.Client
