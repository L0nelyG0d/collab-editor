// Command backend is the collab-editor API and sync server.
//
// Configuration comes from the environment:
//
//	PORT          listen port (default 8080)
//	DATABASE_URL  PostgreSQL connection string (required)
//	JWT_SECRET    session signing key, at least 32 bytes (required)
//	APP_ENV       "development" drops the Secure attribute of the session
//	              cookie (plain-HTTP localhost); any other value keeps it
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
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
}

func configFromEnv(getenv func(string) string) (config, error) {
	c := config{
		Port:         getenv("PORT"),
		DatabaseURL:  getenv("DATABASE_URL"),
		JWTSecret:    getenv("JWT_SECRET"),
		CookieSecure: getenv("APP_ENV") != "development",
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
	return c, nil
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	cfg, err := configFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database config: %w", err)
	}
	defer pool.Close()

	schemaCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = applySchema(schemaCtx, pool)
	cancel()
	if err != nil {
		return err
	}

	srv := NewServer(pool, []byte(cfg.JWTSecret), cfg.CookieSecure)
	httpSrv := &http.Server{
		Addr:              net.JoinHostPort("", cfg.Port),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	httpSrv.RegisterOnShutdown(srv.Shutdown)
	errc := make(chan error, 1)
	go func() {
		log.Printf("listening on %s", httpSrv.Addr)
		errc <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Print("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return httpSrv.Shutdown(shutdownCtx)
}
