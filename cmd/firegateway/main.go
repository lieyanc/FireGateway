package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/lieyanc/FireGateway/internal/api"
	"github.com/lieyanc/FireGateway/internal/auth"
	"github.com/lieyanc/FireGateway/internal/config"
	"github.com/lieyanc/FireGateway/internal/events"
	"github.com/lieyanc/FireGateway/internal/gateway"
	"github.com/lieyanc/FireGateway/internal/gost"
	"github.com/lieyanc/FireGateway/internal/ha"
	"github.com/lieyanc/FireGateway/internal/logx"
	"github.com/lieyanc/FireGateway/internal/metrics"
	"github.com/lieyanc/FireGateway/internal/quota"
	"github.com/lieyanc/FireGateway/internal/updater"
	"github.com/lieyanc/FireGateway/internal/version"
	"github.com/lieyanc/FireGateway/web"
)

const (
	summaryInterval     = 5 * time.Minute
	startupProbeTimeout = 3 * time.Second
	confirmHealthyDelay = 3 * time.Second
)

// environmentError marks host-side startup failures (for example, a listen
// address already bound by another process) that must not trigger OTA rollback.
type environmentError struct{ err error }

func (e environmentError) Error() string { return e.err.Error() }
func (e environmentError) Unwrap() error { return e.err }

func main() {
	if err := run(); err != nil {
		var envErr environmentError
		if !errors.As(err, &envErr) {
			if attempted, rollbackErr := updater.TryRollbackFailedStartup(); attempted {
				slog.Error("startup failed after update; rollback failed", "err", err, "rollbackErr", rollbackErr)
				os.Exit(1)
			} else if rollbackErr != nil {
				slog.Warn("failed to inspect update rollback state", "err", rollbackErr)
			}
		}
		slog.Error("fatal startup error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfgPath := flag.String("c", "config.json", "path to config file (created or completed from the default template)")
	showVersion := flag.Bool("v", false, "print version and exit")
	resetAuth := flag.Bool("reset-auth", false, "enable account recovery on this node, then exit; the next start prints a setup token that can create or reset an administrator")
	flag.Parse()
	if *showVersion {
		fmt.Printf("FireGateway %s (commit %s, built %s)\n", version.Version, version.Commit, version.BuildTime)
		return nil
	}

	start := time.Now()
	store, state, err := config.Open(*cfgPath)
	if err != nil {
		slog.Error("configuration error", "configPath", *cfgPath, "err", err,
			"suggestion", "fix the file, or remove it to start with defaults")
		return fmt.Errorf("configuration error: %w", err)
	}
	if *resetAuth {
		if _, err := store.Update(func(c *config.Config) error { c.Auth.Recovery = true; return nil }); err != nil {
			fmt.Fprintln(os.Stderr, "reset failed:", err)
			return environmentError{err}
		}
		fmt.Println("Account recovery enabled. Restart FireGateway, open the web UI and enter the setup token it logs to create or reset an administrator.")
		return nil
	}
	cfg := store.Get()
	logCloser, err := logx.Setup(cfg.Logging)
	if err != nil {
		return fmt.Errorf("failed to set up logging: %w", err)
	}
	switch state {
	case config.Created:
		slog.Info("no config file found, created one from the default template", "configPath", *cfgPath)
	case config.Completed:
		slog.Info("config file was missing fields, filled them in with defaults", "configPath", *cfgPath)
	}
	slog.Info("configuration loaded", "version", version.Version, "configPath", *cfgPath, "rules", len(cfg.Forward))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	broker := events.NewBroker()
	mgr := gateway.New(store, broker)
	usage := quota.New(store, cfg.DataDir)
	// Tenants already over quota stay down from the start.
	mgr.SetSuspended(usage.Over())
	mgr.Start()
	gostMgr, err := gost.NewManager(cfg.DataDir, gostConflictAdapter{store: store}, func() (string, string) {
		u := store.Get().Update
		return u.Source, u.ProxyBaseURL
	})
	if err != nil {
		slog.Error("failed to initialize GOST ingress manager", "err", err)
	} else {
		gostMgr.StartBackground(ctx)
	}
	var cluster *ha.Controller
	clusterDone := make(chan struct{})
	if cfg.Cluster != nil {
		// Active mode leaves the router alone.
		var upstream ha.Upstream
		if cfg.Cluster.Failover() {
			client, err := ha.NewClient(*cfg.Cluster)
			if err != nil {
				mgr.Stop()
				if gostMgr != nil {
					gostMgr.Shutdown()
				}
				return fmt.Errorf("cluster configuration error: %w", err)
			}
			upstream = client
		}
		peer, peerErr := ha.NewPeerClient(*cfg.Cluster, cfg.Node.ID)
		if peerErr != nil {
			mgr.Stop()
			if gostMgr != nil {
				gostMgr.Shutdown()
			}
			return fmt.Errorf("peer configuration error: %w", peerErr)
		}
		cluster, err = ha.NewController(store, mgr, upstream, peer)
		if err != nil {
			mgr.Stop()
			if gostMgr != nil {
				gostMgr.Shutdown()
			}
			return fmt.Errorf("cluster recovery failed: %w", err)
		}
		cluster.SetUsage(usage)
		if err = cluster.Listen(); err != nil {
			mgr.Stop()
			if gostMgr != nil {
				gostMgr.Shutdown()
			}
			if errors.Is(err, syscall.EADDRINUSE) {
				return environmentError{fmt.Errorf("cluster node link failed: %w", err)}
			}
			return fmt.Errorf("cluster node link failed: %w", err)
		}
		go func() { defer close(clusterDone); cluster.Run(ctx) }()
	} else {
		close(clusterDone)
	}
	sampler := metrics.New(mgr, store, broker)
	sampler.Usage = usage.Add
	go sampler.Run(ctx)
	go usage.Run(ctx, mgr.SetSuspended)
	authSvc := auth.New(store)
	// Every node migrates its own administrator of older releases into the
	// shared accounts; a cluster merges them with the peer's.
	if migrated, err := authSvc.Migrate(); err != nil {
		slog.Error("failed to migrate the admin account", "err", err)
	} else if migrated {
		slog.Info("admin account migrated to multi-user accounts")
	}
	if err := authSvc.DropLegacy(); err != nil {
		slog.Error("failed to remove the migrated admin account from the node config", "err", err)
	}

	var srv *api.Server
	var once sync.Once
	// shutdown releases sockets and flushes state; shared by exit, restart
	// and self-update.
	shutdown := func() {
		once.Do(func() {
			cancel()
			<-clusterDone
			if srv != nil {
				srv.Close()
			}
			if gostMgr != nil {
				gostMgr.Shutdown()
			}
			mgr.Stop()
			if err := sampler.Save(); err != nil {
				slog.Warn("failed to save metrics history", "err", err)
			}
			if err := usage.Save(); err != nil {
				slog.Warn("failed to save tenant usage", "err", err)
			}
			slog.Info("shutdown complete")
			logCloser.Close()
		})
	}
	beforeExec := func() error { shutdown(); return nil }

	upd := updater.New(func() updater.Config {
		u := store.Get().Update
		return updater.Config{Enabled: u.Enabled, Channel: u.Channel, CheckInterval: u.CheckInterval,
			Source: u.Source, ProxyBaseURL: u.ProxyBaseURL, Repo: u.Repo}
	}, func() string { return store.Get().DataDir }, slog.Default(), updater.RestartHooks{
		BeforeExec: func(string) error { return beforeExec() },
		// Resources are already released; let the supervisor restart us.
		OnExecFailure: func(err error) { slog.Error("restart after update failed", "err", err); os.Exit(1) },
		// Give live connections a chance to finish before an update restart.
		IsBusy: func() bool {
			for _, rn := range mgr.Runners() {
				if rn.Snapshot().Active > 0 {
					return true
				}
			}
			return false
		},
	})
	upd.StartBackground(ctx)

	if cfg.API.Enabled {
		srv, err = api.Start(api.Deps{
			Store: store, Manager: mgr, Gost: gostMgr, Cluster: cluster, Sampler: sampler, Broker: broker, Auth: authSvc, Quota: usage, Updater: upd,
			Started: start, Web: web.FS(),
			Restart: func() error {
				err := updater.Restart(beforeExec)
				// Only reached if exec failed after resources were released.
				slog.Error("restart failed", "err", err)
				os.Exit(1)
				return err
			},
		})
		if err != nil {
			if updater.HasPendingRollback() {
				shutdown()
				if errors.Is(err, syscall.EADDRINUSE) {
					return environmentError{fmt.Errorf("failed to start web UI / API server: %w", err)}
				}
				return fmt.Errorf("failed to start web UI / API server: %w", err)
			}
			slog.Error("failed to start web UI / API server", "err", err)
		} else {
			probeCtx, probeCancel := context.WithTimeout(ctx, startupProbeTimeout)
			probeErr := waitForHTTPReady(probeCtx, srv.Addr())
			probeCancel()
			if probeErr != nil {
				shutdown()
				return fmt.Errorf("startup HTTP health probe failed: %w", probeErr)
			}
			if tok := authSvc.SetupToken(); tok != "" {
				url := "http://" + net.JoinHostPort(cfg.API.Host, strconv.Itoa(cfg.API.Port))
				if store.Local().Auth.Recovery {
					slog.Warn("account recovery enabled: open the web UI and enter this setup token to create or reset an administrator", "url", url, "setupToken", tok)
				} else {
					slog.Warn("admin account not set up yet: open the web UI and enter this setup token", "url", url, "setupToken", tok)
				}
			}
		}
	}

	// Confirm the updated binary is healthy only after startup probes pass and
	// the process remains stable for confirmHealthyDelay (3s).
	go func() {
		timer := time.NewTimer(confirmHealthyDelay)
		defer timer.Stop()
		select {
		case <-timer.C:
			upd.ConfirmHealthy()
		case <-ctx.Done():
		}
	}()

	ticker := time.NewTicker(summaryInterval)
	defer ticker.Stop()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	for {
		select {
		case <-ticker.C:
			var t metrics.Counters
			for _, rn := range mgr.Runners() {
				t.Add(metrics.CountersOf(rn.Snapshot(), 0, 0))
			}
			slog.Info("performance summary", "uptime", api.FormatUptime(int64(time.Since(start).Seconds())),
				"rules", len(mgr.Runners()), "totalConnections", t.TotalConnections,
				"activeConnections", t.ActiveConnections, "errors", t.Errors, "rejected", t.Rejected,
				"bytesUpstream", t.BytesUp, "bytesDownstream", t.BytesDown)
		case s := <-sig:
			if s == syscall.SIGHUP {
				if _, c, err := mgr.Reload(); err != nil {
					slog.Error("reload failed", "err", err)
				} else if l, ok := logx.ParseLevel(c.Logging.Level); ok {
					logx.Level.Set(l)
				}
				continue
			}
			slog.Info("shutting down", "signal", s.String())
			shutdown()
			return nil
		}
	}
}

func probeURL(addr net.Addr) string {
	host := addr.String()
	if tcpAddr, ok := addr.(*net.TCPAddr); ok && tcpAddr.IP.IsUnspecified() {
		loopback := "127.0.0.1"
		if tcpAddr.IP.To4() == nil {
			loopback = "::1"
		}
		host = net.JoinHostPort(loopback, strconv.Itoa(tcpAddr.Port))
	}
	return "http://" + host + "/api/version"
}

func waitForHTTPReady(ctx context.Context, addr net.Addr) error {
	if addr == nil {
		return errors.New("API listener address is nil")
	}
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	target := probeURL(addr)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("probe %s returned HTTP %d", target, resp.StatusCode)
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), lastErr)
		case <-ticker.C:
		}
	}
}

type gostConflictAdapter struct {
	store *config.Store
}

func (a gostConflictAdapter) Rules() []config.Rule {
	return a.store.Get().Forward
}

func (a gostConflictAdapter) APIPort() int {
	c := a.store.Get()
	if !c.API.Enabled {
		return 0
	}
	return c.API.Port
}
