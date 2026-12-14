// Command backend is the collab-editor API and sync server.
//
// Configuration comes from the environment:
//
//	PORT          listen port (default 8080)
//	DATABASE_URL  PostgreSQL connection string (required)
//	JWT_SECRET    session signing key, at least 32 bytes (required)
//	APP_ENV       "development" drops the Secure attribute of the session
//	              cookie (plain-HTTP localhost); any other value keeps it
//	MAX_DOCUMENTS_PER_USER, MAX_VERSIONS_PER_DOCUMENT,
//	MAX_STORAGE_MB_PER_USER, MAX_MEMBERSHIPS_PER_USER  storage and
//	              membership limits (defaults in limits.go)
//	DB_MAX_CONNS, DB_MIN_CONNS, DB_MAX_CONN_LIFETIME, DB_MAX_CONN_IDLE_TIME
//	              database pool of each pod (defaults 10, 1, 30m, 5m in
//	              pool.go); a variable that is set wins over the matching
//	              pool_* parameter of DATABASE_URL
//	SYNC_MAX_JOINS, SYNC_MAX_JOIN_MB, SYNC_MAX_QUEUED_MB, SYNC_CLOSE_WINDOW
//	              sync memory of each pod: joins in progress, their opening
//	              state in flight, live frames queued per client, and the
//	              window over which shutdown closes the sockets (defaults 32,
//	              64, 8, 5s in synclimits.go)
//	STATIC_DIR    directory of the built frontend to serve (optional; the
//	              container image sets it)
//	TRUSTED_PROXIES  comma-separated CIDRs of the reverse proxies in front
//	              (IPv4 /8 or narrower, IPv6 /16 or narrower apart from
//	              fc00::/7 and fd00::/8, IPv4-mapped /96 or narrower);
//	              only they may name the client in X-Forwarded-For (optional)
//	RATE_LIMIT_WINDOW, LOGIN_LIMIT_PER_USER_IP, LOGIN_LIMIT_PER_IP,
//	LOGIN_LIMIT_PER_USER, REGISTER_LIMIT_PER_IP  login and register limits
//	              shared by every pod (defaults 15m, 5, 30, 10, 10 in
//	              ratelimit.go)
//
// "server healthcheck" exits 0 when GET /healthz on PORT answers 200; the
// container image has no shell or curl, so its health check runs this.
//
// "server migrate" applies db/schema.sql to DATABASE_URL and exits 0, for a
// job that runs before a rollout; when the database already records this
// schema version and hash, or a newer version, it changes nothing (#178,
// #204). A server start does the same check, so a start against a current
// schema takes no table locks.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const minJWTSecret = 32

type config struct {
	Port         string
	DatabaseURL  string
	JWTSecret    string
	CookieSecure bool
	StaticDir    string
	// TrustedProxies: see Server.TrustedProxies.
	TrustedProxies []netip.Prefix
	// DBPool: the DB_* variables, see pool.go.
	DBPool poolSettings
	// RateLimits: the login and register limits, see ratelimit.go.
	RateLimits rateLimits
}

func configFromEnv(getenv func(string) string) (config, error) {
	c := config{
		Port:         getenv("PORT"),
		DatabaseURL:  getenv("DATABASE_URL"),
		JWTSecret:    getenv("JWT_SECRET"),
		CookieSecure: getenv("APP_ENV") != "development",
		StaticDir:    getenv("STATIC_DIR"),
	}
	if c.Port == "" {
		c.Port = "8080"
	}
	if c.DatabaseURL == "" {
		return c, errors.New("DATABASE_URL is required")
	}
	if len(c.JWTSecret) < minJWTSecret {
		return c, fmt.Errorf("JWT_SECRET is required and must be at least %d bytes", minJWTSecret)
	}
	var err error
	if c.TrustedProxies, err = parseTrustedProxies(getenv("TRUSTED_PROXIES")); err != nil {
		return c, err
	}
	if c.DBPool, err = poolSettingsFromEnv(getenv); err != nil {
		return c, err
	}
	if c.RateLimits, err = rateLimitsFromEnv(getenv); err != nil {
		return c, err
	}
	return c, nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		port := os.Getenv("PORT")
		if port == "" {
			port = "8080"
		}
		if err := healthcheck("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	slog.SetDefault(newLogger(os.Stdout))
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := migrate(os.Getenv); err != nil {
			slog.Error("migrate failed", slog.Any("error", err))
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		slog.Error("server stopped", slog.Any("error", err))
		os.Exit(1)
	}
}

// healthcheck returns nil when url answers 200 within five seconds.
func healthcheck(url string) error {
	client := &http.Client{Timeout: 5 * time.Second}
	res, err := client.Get(url)
	if err != nil {
		return err
	}
	defer res.Body.Close() //nolint:errcheck // only the status code matters
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: %s answered %d", url, res.StatusCode)
	}
	return nil
}

// migrateTimeout bounds the migrate command, which may wait for the advisory
// lock and retries a schema change while its tables are busy; the waits of one
// attempt for table locks are at most schemaLockTimeout together, so readers are
// never queued longer (#205, #215). It exits non-zero if the tables stay busy for the whole budget.
const migrateTimeout = 5 * time.Minute

// migrate applies the schema to DATABASE_URL unless it is current.
func migrate(getenv func(string) string) error {
	url := getenv("DATABASE_URL")
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, migrateTimeout)
	defer cancel()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return fmt.Errorf("database config: %w", err)
	}
	defer pool.Close()
	applied, err := ensureSchema(ctx, pool)
	if err != nil {
		return err
	}
	slog.Info("schema", slog.Bool("applied", applied), slog.String("hash", schemaHash(schemaSQL)))
	return nil
}

func run() error {
	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	storageLimits, err := limitsFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	syncLim, err := syncLimitsFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.StaticDir != "" {
		if err := checkStaticDir(cfg.StaticDir); err != nil {
			return fmt.Errorf("STATIC_DIR: %w", err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	poolCfg, err := poolConfig(cfg.DatabaseURL, cfg.DBPool)
	if err != nil {
		return fmt.Errorf("database config: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return fmt.Errorf("database config: %w", err)
	}
	defer pool.Close()

	schemaCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	_, err = ensureSchema(schemaCtx, pool)
	cancel()
	if err != nil {
		return err
	}

	// Trashed documents older than 30 days and expired rate-limit rows:
	// purged now and every hour, by one pod of the cluster per hour.
	go purgeTrashLoop(ctx, pool)

	srv := NewServer(pool, []byte(cfg.JWTSecret), cfg.CookieSecure)
	srv.Limits = storageLimits
	srv.StaticDir = cfg.StaticDir
	srv.TrustedProxies = cfg.TrustedProxies
	srv.hub.setLimits(syncLim)
	srv.RateLimits = cfg.RateLimits
	httpSrv := &http.Server{
		Addr:              net.JoinHostPort("", cfg.Port),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	// The sync sockets are hijacked, so httpSrv.Shutdown does not wait for
	// them; run waits for their staggered close below.
	hubDone := make(chan struct{})
	httpSrv.RegisterOnShutdown(func() {
		defer close(hubDone)
		srv.Shutdown()
	})
	errc := make(chan error, 1)
	go func() {
		slog.Info("listening", slog.String("addr", httpSrv.Addr))
		errc <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout(syncLim.CloseWindow))
	defer cancel()
	err = httpSrv.Shutdown(shutdownCtx)
	select {
	case <-hubDone:
	case <-shutdownCtx.Done():
	}
	return err
}
