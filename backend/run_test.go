package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestRunLimitsEachClientBehindTrustedProxy starts the real server the way the
// container does (run, configured from the environment) and talks to it as a
// trusted reverse proxy on 127.0.0.1 would: every request comes from the
// proxy's address, and X-Forwarded-For names the client (#30).
//
// It must not run in parallel: it sets environment variables and stops run
// with SIGTERM, as Kubernetes does.
func TestRunLimitsEachClientBehindTrustedProxy(t *testing.T) {
	testDB(t) // skips or fails as every database test does
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(ln.Addr().(*net.TCPAddr).Port)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", os.Getenv("TEST_DATABASE_URL"))
	t.Setenv("JWT_SECRET", string(testSecret))
	t.Setenv("PORT", port)
	t.Setenv("APP_ENV", "development")
	t.Setenv("STATIC_DIR", "")
	t.Setenv("TRUSTED_PROXIES", "127.0.0.0/8, ::1/128")

	// A SIGTERM that arrives after run has stopped listening for it must not
	// kill the test binary.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM)
	stopped := make(chan struct{})
	var runErr error
	go func() {
		runErr = run()
		close(stopped)
	}()
	t.Cleanup(func() {
		defer signal.Stop(sig)
		select {
		case <-stopped:
			return
		default:
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Errorf("SIGTERM: %v", err)
			return
		}
		select {
		case <-stopped:
			if runErr != nil {
				t.Errorf("run: %v", runErr)
			}
		case <-time.After(15 * time.Second):
			t.Error("run did not stop after SIGTERM")
		}
	})

	base := "http://127.0.0.1:" + port
	waitHealthy(t, base, stopped, &runErr)

	// An invalid body still counts as an attempt and creates no account.
	attempt := func(xff string) int {
		t.Helper()
		req, err := http.NewRequest("POST", base+"/api/register", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", xff)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	// Client A uses up its register attempts, with a fresh spoofed entry on
	// the left every time.
	for i := range registerPerIP {
		if code := attempt(fmt.Sprintf("198.51.100.%d, 192.0.2.7", i)); code != http.StatusBadRequest {
			t.Fatalf("client A attempt %d = %d, want 400", i+1, code)
		}
	}
	if code := attempt("198.51.100.200, 192.0.2.7"); code != http.StatusTooManyRequests {
		t.Fatalf("client A over the limit = %d, want 429", code)
	}
	// Client B behind the same proxy has its own limit.
	if code := attempt("192.0.2.8"); code != http.StatusBadRequest {
		t.Fatalf("client B after client A used up its limit = %d, want 400 (all clients behind the proxy share one limit)", code)
	}
}

// waitHealthy waits until GET /healthz on base answers 200, failing early when
// run returns.
func waitHealthy(t *testing.T, base string, stopped <-chan struct{}, runErr *error) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-stopped:
			t.Fatalf("run stopped before it served: %v", *runErr)
		default:
		}
		if healthcheck(base+"/healthz") == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("server did not become healthy")
}
