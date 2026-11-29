/*
	go-getmail - Retrieve, filter, and forward e-mails between IMAP servers.
	Copyright (C) 2019  Marc Hoersken <info@marc-hoersken.de>
	Copyright (C) 2026  Konveksa

	This combined work is distributed under the terms of the GNU Affero General
	Public License as published by the Free Software Foundation, either version 3
	of the License, or (at your option) any later version, pursuant to Section 13
	of the GNU General Public License version 3.

	This program is distributed in the hope that it will be useful,
	but WITHOUT ANY WARRANTY; without even the implied warranty of
	MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
	GNU Affero General Public License for more details.

	You should have received a copy of the GNU Affero General Public License
	along with this program.  If not, see <https://www.gnu.org/licenses/>.
*/

package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/heroku/rollrus"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rollbar/rollbar-go"
	rollbarerr "github.com/rollbar/rollbar-go/errors"
	log "github.com/sirupsen/logrus"

	"github.com/kvxa/go-getmail/internal/config"
	"github.com/kvxa/go-getmail/internal/mail"
	"github.com/kvxa/go-getmail/internal/notify"
	"github.com/kvxa/go-getmail/internal/observability"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "auth", "authorize", "-authorize", "--authorize":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			err := runAuth(ctx, os.Args[2:], os.Stdin, os.Stdout, os.Stderr)
			stop()
			if err != nil {
				log.Fatal(err)
			}
			return
		case "help", "-h", "--help":
			printMainUsage(os.Stdout)
			return
		}
	}

	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	if cfg.Logging != nil && cfg.Logging.Level != "" {
		l, err := log.ParseLevel(cfg.Logging.Level)
		if err != nil {
			log.Fatal(err)
		}
		log.SetLevel(l)
	}

	if cfg.Rollbar != nil && cfg.Rollbar.AccessToken != "" {
		rollbar.SetStackTracer(rollbarerr.StackTracer)
		rollrus.SetupLogging(cfg.Rollbar.AccessToken, cfg.Rollbar.Environment)
		defer rollrus.ReportPanic(cfg.Rollbar.AccessToken, cfg.Rollbar.Environment)
		log.Warn("Errors will be reported to rollbar.com!")
	}

	runtime.GC()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	notifier := notify.New(cfg.Notify)
	accounts := make([]*mail.Account, 0, len(cfg.Accounts))
	for _, accCfg := range cfg.Accounts {
		accounts = append(accounts, mail.NewAccount(ctx, accCfg, notifier))
	}

	var httpServer *http.Server
	if cfg.Metrics != nil && cfg.Metrics.ListenAddress != "" {
		mux := observability.NewHealthMux(ctx, accounts)
		prometheus.MustRegister(observability.NewCollector(accounts))
		mux.Handle("/metrics", promhttp.Handler())

		httpServer = &http.Server{
			Addr:              cfg.Metrics.ListenAddress,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			log.Infof("HTTP metrics/health listening on %s", cfg.Metrics.ListenAddress)
			if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Errorf("HTTP server stopped: %v", err)
			}
		}()
	}

	var wg sync.WaitGroup
	for _, acc := range accounts {
		acc.LogSummary()
		wg.Add(1)
		go func(acc *mail.Account) {
			defer wg.Done()
			if err := acc.Run(); err != nil && ctx.Err() == nil {
				log.WithField("name", acc.Name).Error(err)
			}
		}(acc)
	}

	<-ctx.Done()
	log.Info("Shutdown signal received, waiting for accounts to stop")
	stop()

	if httpServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Warnf("HTTP server shutdown error: %v", err)
		}
		cancel()
	}

	wg.Wait()
	log.Info("Shutdown complete")
}
