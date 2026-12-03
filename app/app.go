package app

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"charm.land/ssh"
	"charm.land/wish/v2"
	"charm.land/wish/v2/bubbletea"
	"charm.land/wish/v2/logging"
	"github.com/deemkeen/stegodon/activitypub"
	"github.com/deemkeen/stegodon/db"
	"github.com/deemkeen/stegodon/middleware"
	"github.com/deemkeen/stegodon/util"
	"github.com/deemkeen/stegodon/web"
)

// headToGetWrapper wraps an http.Handler to convert HEAD requests to GET.
// This is needed because Gin's router matches routes BEFORE middleware runs,
// so a middleware-based approach doesn't work for HEAD support.
// Go's http package automatically strips the body for HEAD responses.
func headToGetWrapper(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			r.Method = "GET"
		}
		h.ServeHTTP(w, r)
	})
}

// HTTP server timeouts. Without them a client can hold connections open forever
// (slowloris) by sending headers or bodies byte by byte.
const (
	httpReadHeaderTimeout = 10 * time.Second
	httpReadTimeout       = 30 * time.Second // whole request incl. avatar uploads
	httpWriteTimeout      = 60 * time.Second
	httpIdleTimeout       = 120 * time.Second
	httpMaxHeaderBytes    = 64 << 10
)

// listenAddr joins host and port. An empty host and 0.0.0.0 listen on all
// interfaces, IPv4 and IPv6 (0.0.0.0 alone would drop IPv6, e.g. "localhost"
// resolving to ::1 inside containers).
func listenAddr(host string, port int) string {
	if host == "0.0.0.0" {
		host = ""
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		WriteTimeout:      httpWriteTimeout,
		IdleTimeout:       httpIdleTimeout,
		MaxHeaderBytes:    httpMaxHeaderBytes,
	}
}

// App represents the main application with all its servers and dependencies
type App struct {
	config             *util.AppConfig
	sshServer          *ssh.Server
	httpServer         *http.Server
	done               chan os.Signal
	stopDeliveryWorker func() // Stop function for ActivityPub delivery worker
	stopRetention      func() // Stop function for the retention worker
}

// retentionInterval is how often old relay posts and log activities are purged.
const retentionInterval = 6 * time.Hour

func (a *App) retentionPolicy() db.RetentionPolicy {
	return db.RetentionPolicy{
		RelayDays:       a.config.Conf.RelayRetentionDays,
		ActivityLogDays: a.config.Conf.ActivityRetentionDays,
	}
}

// startRetentionWorker purges expired activities every retentionInterval until
// the returned function is called.
func startRetentionWorker(policy db.RetentionPolicy, interval time.Duration) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				db.GetDB().RunRetention(policy)
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}

// New creates a new App instance with the given configuration
func New(conf *util.AppConfig) (*App, error) {
	return &App{
		config: conf,
		done:   make(chan os.Signal, 1),
	}, nil
}

// Initialize sets up the database, runs migrations, and initializes servers
func (a *App) Initialize() error {
	// Bring the database schema up to date (data migrations run only once)
	database := db.GetDB()
	database.RunStartupMigrations()

	// Remove expired relay posts and log activities before serving, then make
	// sure the freed space can be returned to the file system.
	policy := a.retentionPolicy()
	slog.Info("Retention policy", "relay_days", policy.RelayDays, "activity_log_days", policy.ActivityLogDays)
	database.RunRetention(policy)
	database.EnableIncrementalVacuum()

	// Initialize SSH server
	sshKeyPath := util.ResolveFilePathWithSubdir(".ssh", "stegodonhostkey")
	slog.Info("Using SSH host key", "path", sshKeyPath)

	sshServer, err := wish.NewServer(
		wish.WithAddress(listenAddr(a.config.Conf.Host, a.config.Conf.SshPort)),
		wish.WithHostKeyPath(sshKeyPath),
		wish.WithPublicKeyAuth(func(ssh.Context, ssh.PublicKey) bool { return true }),
		wish.WithMiddleware(
			bubbletea.Middleware(middleware.TeaHandler),
			middleware.MainTui(),
			middleware.AuthMiddleware(a.config),
			logging.MiddlewareWithLogger(log.Default()),
		),
	)
	if err != nil {
		return fmt.Errorf("failed to create SSH server: %w", err)
	}
	sshServer.IdleTimeout = time.Duration(a.config.Conf.IdleTimeout) * time.Minute
	a.sshServer = sshServer

	// Initialize HTTP router and server
	router, err := web.Router(a.config)
	if err != nil {
		return fmt.Errorf("failed to initialize HTTP router: %w", err)
	}

	// Bind to the configured host like the SSH server does (it used to listen on
	// all interfaces regardless of STEGODON_HOST)
	a.httpServer = newHTTPServer(listenAddr(a.config.Conf.Host, a.config.Conf.HttpPort), headToGetWrapper(router))

	return nil
}

// Start starts all servers and blocks until a shutdown signal is received
func (a *App) Start() error {
	// Start ActivityPub delivery worker if enabled
	if a.config.Conf.WithAp {
		a.stopDeliveryWorker = activitypub.StartDeliveryWorker(a.config)
	}

	if policy := a.retentionPolicy(); policy.Enabled() {
		a.stopRetention = startRetentionWorker(policy, retentionInterval)
	}

	// Setup signal handling
	signal.Notify(a.done, os.Interrupt, syscall.SIGINT, syscall.SIGTERM)

	// Start SSH server
	slog.Info("Starting SSH server", "host", a.config.Conf.Host, "port", a.config.Conf.SshPort)
	go func() {
		if err := a.sshServer.ListenAndServe(); err != nil && err != ssh.ErrServerClosed {
			log.Fatalf("SSH server error: %v", err)
		}
	}()

	// Start HTTP server
	slog.Info("Starting HTTP server", "host", a.config.Conf.Host, "port", a.config.Conf.HttpPort)
	go func() {
		if err := a.httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP server error: %v", err)
		}
	}()

	// Wait for shutdown signal
	<-a.done
	slog.Info("Shutdown signal received")

	return a.Shutdown()
}

// Shutdown gracefully stops all servers with a 30 second timeout
func (a *App) Shutdown() error {
	slog.Info("Initiating graceful shutdown")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var shutdownErr error

	// Stop ActivityPub delivery worker first
	if a.stopDeliveryWorker != nil {
		slog.Info("Stopping ActivityPub delivery worker")
		a.stopDeliveryWorker()
	}

	if a.stopRetention != nil {
		a.stopRetention()
	}

	// Shutdown HTTP server (stop accepting new requests)
	slog.Info("Stopping HTTP server")
	if err := a.httpServer.Shutdown(ctx); err != nil {
		slog.Error("HTTP server shutdown error", "error", err)
		shutdownErr = err
	} else {
		slog.Info("HTTP server stopped gracefully")
	}

	// Shutdown SSH server
	slog.Info("Stopping SSH server")
	if err := a.sshServer.Shutdown(ctx); err != nil {
		slog.Error("SSH server shutdown error", "error", err)
		if shutdownErr == nil {
			shutdownErr = err
		}
	} else {
		slog.Info("SSH server stopped gracefully")
	}

	slog.Info("All servers stopped")
	return shutdownErr
}
