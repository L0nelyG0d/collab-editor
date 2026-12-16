package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// doJSON performs a request against h and decodes the JSON body into a map.
func doJSON(t *testing.T, h http.Handler, method, path string) (int, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%s %s: body %q is not JSON: %v", method, path, rec.Body.String(), err)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("%s %s: Content-Type = %q, want application/json", method, path, ct)
	}
	return rec.Code, body
}

func TestHealthzOK(t *testing.T) {
	s := &Server{DB: testDB(t)}
	code, body := doJSON(t, s.Handler(), "GET", "/healthz")
	if code != http.StatusOK || body["status"] != "ok" {
		t.Fatalf("GET /healthz = %d %v, want 200 {status: ok}", code, body)
	}
}

func TestHealthzDatabaseDown(t *testing.T) {
	t.Parallel()
	// Port 1 on localhost has no PostgreSQL listening.
	pool, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	s := &Server{DB: pool}
	code, body := doJSON(t, s.Handler(), "GET", "/healthz")
	if code != http.StatusServiceUnavailable || body["error"] == nil {
		t.Fatalf("GET /healthz = %d %v, want 503 with error", code, body)
	}
}

func TestUnknownAPIPathIsJSON404(t *testing.T) {
	t.Parallel()
	s := &Server{}
	code, body := doJSON(t, s.Handler(), "GET", "/api/nope")
	if code != http.StatusNotFound || body["error"] != "not found" {
		t.Fatalf("GET /api/nope = %d %v, want 404 not found", code, body)
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Parallel()
	const secret32 = "0123456789abcdef0123456789abcdef"
	tests := []struct {
		name    string
		env     map[string]string
		want    config
		wantErr bool
	}{
		{"defaults", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true}, false},
		{"custom port, development", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "PORT": "9000", "APP_ENV": "development"},
			config{Port: "9000", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: false}, false},
		{"production keeps Secure", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "APP_ENV": "production"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true}, false},
		// #294: dev is public on HTTPS with APP_ENV=development; once
		// COOKIE_SECURE is set it alone decides.
		{"COOKIE_SECURE=true wins over APP_ENV=development (#294)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "APP_ENV": "development", "COOKIE_SECURE": "true"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true}, false},
		{"COOKIE_SECURE=false (#294)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "APP_ENV": "production", "COOKIE_SECURE": "false"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: false}, false},
		{"invalid COOKIE_SECURE is refused (#294)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "COOKIE_SECURE": "yes please"}, config{}, true},
		{"trusted proxies", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "10.42.0.0/16, fd00::/8"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true,
				TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16"), netip.MustParsePrefix("fd00::/8")}}, false},
		{"trusted proxy without a prefix length", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "10.42.0.1"}, config{}, true},
		{"trusting everyone is refused", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "0.0.0.0/0"}, config{}, true},
		{"trusting everyone in two IPv4 halves is refused (#86)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "0.0.0.0/1,128.0.0.0/1"}, config{}, true},
		{"trusting everyone in two IPv6 halves is refused (#86)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "::/1,8000::/1"}, config{}, true},
		{"IPv4 prefix wider than /8 is refused (#86)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "10.0.0.0/7"}, config{}, true},
		{"IPv4-mapped trust-everyone is refused (#86)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "::ffff:0.0.0.0/96"}, config{}, true},
		{"IPv4-mapped prefix is unmapped (#86)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "::ffff:10.42.0.0/112, 10.0.0.0/8"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true,
				TrustedProxies: []netip.Prefix{netip.MustParsePrefix("10.42.0.0/16"), netip.MustParsePrefix("10.0.0.0/8")}}, false},
		{"IPv6 prefix wider than /16 is refused (#133)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "2a00::/8"}, config{}, true},
		{"IPv6 /15 is refused (#133)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "2001:db8::/15"}, config{}, true},
		{"IPv6 /16 and the private fc00::/7 are accepted (#133)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "2a00::/16, fc00::/7, fd00::/8"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true,
				TrustedProxies: []netip.Prefix{netip.MustParsePrefix("2a00::/16"), netip.MustParsePrefix("fc00::/7"), netip.MustParsePrefix("fd00::/8")}}, false},
		{"IPv4-mapped prefix shorter than /96 is refused (#134)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "::ffff:0.0.0.0/95"}, config{}, true},
		{"IPv6 prefix that spans the IPv4-mapped range is refused (#134)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "TRUSTED_PROXIES": "::fffe:0:0/95"}, config{}, true},
		{"rate limits (#183)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "REGISTER_LIMIT_PER_IP": "5000", "RATE_LIMIT_WINDOW": "1m"},
			config{Port: "8080", DatabaseURL: "postgres://x", JWTSecret: secret32, CookieSecure: true,
				RateLimits: rateLimits{Window: time.Minute, LoginPerUserIP: 5, LoginPerIP: 30, LoginPerUser: 10, RegisterPerIP: 5000}}, false},
		{"invalid rate limit is refused (#183)", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32, "LOGIN_LIMIT_PER_IP": "0"}, config{}, true},
		{"database url required", map[string]string{"JWT_SECRET": secret32}, config{}, true},
		{"jwt secret required", map[string]string{"DATABASE_URL": "postgres://x"}, config{}, true},
		{"jwt secret too short", map[string]string{"DATABASE_URL": "postgres://x", "JWT_SECRET": secret32[:31]}, config{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := configFromEnv(func(k string) string { return tt.env[k] })
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			want := tt.want
			if want.RateLimits == (rateLimits{}) {
				want.RateLimits = defaultRateLimits // unset variables keep the defaults
			}
			if want.Tracing.SampleRatio == 0 {
				want.Tracing = tracingConfig{SampleRatio: defaultTraceSampleRatio} // tracing off (#117)
			}
			if want.Fanout == (fanoutSettings{}) {
				// Fan-out off, listening on DATABASE_URL (#184).
				want.Fanout = fanoutSettings{Flush: defaultFanoutFlush, ListenURL: want.DatabaseURL}
			}
			if !tt.wantErr && !reflect.DeepEqual(got, want) {
				t.Fatalf("config = %+v, want %+v", got, want)
			}
		})
	}
}

func TestKnownSkipsListsDatabaseTests(t *testing.T) {
	t.Parallel()
	if !knownSkip(t, "TestHealthzOK") {
		t.Fatal("TestHealthzOK should be listed in known-skips.txt")
	}
	if knownSkip(t, "TestConfigFromEnv") {
		t.Fatal("TestConfigFromEnv is not a database test")
	}
}
