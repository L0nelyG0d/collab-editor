package main

import (
	"strings"
	"testing"
	"time"
)

// The DB_* variables and DATABASE_URL make the pool configuration (#177).
// These tests look at the configuration only and never open a connection.

const poolTestURL = "postgres://app@db.internal:5432/collab?sslmode=disable"

func TestPoolSettingsFromEnvRejects(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		env      map[string]string
		variable string
	}{
		{"max zero", map[string]string{"DB_MAX_CONNS": "0"}, "DB_MAX_CONNS"},
		{"max negative", map[string]string{"DB_MAX_CONNS": "-3"}, "DB_MAX_CONNS"},
		{"max text", map[string]string{"DB_MAX_CONNS": "ten"}, "DB_MAX_CONNS"},
		{"max too large", map[string]string{"DB_MAX_CONNS": "1001"}, "DB_MAX_CONNS"},
		{"min negative", map[string]string{"DB_MIN_CONNS": "-1"}, "DB_MIN_CONNS"},
		{"min text", map[string]string{"DB_MIN_CONNS": "one"}, "DB_MIN_CONNS"},
		{"min above max", map[string]string{"DB_MAX_CONNS": "5", "DB_MIN_CONNS": "6"}, "DB_MIN_CONNS"},
		{"lifetime text", map[string]string{"DB_MAX_CONN_LIFETIME": "half an hour"}, "DB_MAX_CONN_LIFETIME"},
		{"lifetime without unit", map[string]string{"DB_MAX_CONN_LIFETIME": "30"}, "DB_MAX_CONN_LIFETIME"},
		{"lifetime zero", map[string]string{"DB_MAX_CONN_LIFETIME": "0s"}, "DB_MAX_CONN_LIFETIME"},
		{"idle negative", map[string]string{"DB_MAX_CONN_IDLE_TIME": "-5m"}, "DB_MAX_CONN_IDLE_TIME"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{"DATABASE_URL": poolTestURL, "JWT_SECRET": strings.Repeat("s", minJWTSecret)}
			for k, v := range tt.env {
				env[k] = v
			}
			_, err := configFromEnv(func(k string) string { return env[k] })
			if err == nil || !strings.Contains(err.Error(), tt.variable) {
				t.Fatalf("err = %v, want an error naming %s", err, tt.variable)
			}
		})
	}
}

func TestPoolConfig(t *testing.T) {
	t.Parallel()
	type want struct {
		max, min       int32
		lifetime, idle time.Duration
		jitter         time.Duration
	}
	tests := []struct {
		name string
		url  string
		env  map[string]string
		want want
	}{
		{"defaults", poolTestURL, nil, want{10, 1, 30 * time.Minute, 5 * time.Minute, 3 * time.Minute}},
		{"variables", poolTestURL,
			map[string]string{"DB_MAX_CONNS": "25", "DB_MIN_CONNS": "0", "DB_MAX_CONN_LIFETIME": "1h", "DB_MAX_CONN_IDLE_TIME": "90s"},
			want{25, 0, time.Hour, 90 * time.Second, 6 * time.Minute}},
		{"URL parameters stay without variables",
			poolTestURL + "&pool_max_conns=20&pool_min_conns=2&pool_max_conn_lifetime=10m&pool_max_conn_idle_time=1m",
			nil, want{20, 2, 10 * time.Minute, time.Minute, time.Minute}},
		{"variables win over URL parameters",
			poolTestURL + "&pool_max_conns=20&pool_min_conns=2&pool_max_conn_lifetime=10m&pool_max_conn_idle_time=1m",
			map[string]string{"DB_MAX_CONNS": "8", "DB_MIN_CONNS": "3", "DB_MAX_CONN_LIFETIME": "20m", "DB_MAX_CONN_IDLE_TIME": "2m"},
			want{8, 3, 20 * time.Minute, 2 * time.Minute, 2 * time.Minute}},
		{"URL jitter stays", poolTestURL + "&pool_max_conn_lifetime_jitter=7s", nil,
			want{10, 1, 30 * time.Minute, 5 * time.Minute, 7 * time.Second}},
		// #203: the minimum is judged against the maximum in effect, here
		// the URL's, not against the default of 10.
		{"variable min within the URL max", poolTestURL + "&pool_max_conns=50", map[string]string{"DB_MIN_CONNS": "20"},
			want{50, 20, 30 * time.Minute, 5 * time.Minute, 3 * time.Minute}},
		{"keyword/value DSN", "host=db.internal user=app dbname=collab pool_max_conns=12", nil,
			want{12, 1, 30 * time.Minute, 5 * time.Minute, 3 * time.Minute}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, err := poolSettingsFromEnv(func(k string) string { return tt.env[k] })
			if err != nil {
				t.Fatal(err)
			}
			pc, err := poolConfig(tt.url, s)
			if err != nil {
				t.Fatal(err)
			}
			got := want{pc.MaxConns, pc.MinConns, pc.MaxConnLifetime, pc.MaxConnIdleTime, pc.MaxConnLifetimeJitter}
			if got != tt.want {
				t.Fatalf("pool = %+v, want %+v", got, tt.want)
			}
			// The pool_* parameters are pool settings, never sent to the server.
			for k := range pc.ConnConfig.RuntimeParams {
				if strings.HasPrefix(k, "pool_") {
					t.Fatalf("runtime parameter %s would be sent to PostgreSQL", k)
				}
			}
		})
	}
}

// A minimum from one source above a maximum from another stops the start.
func TestPoolConfigRejectsMinAboveMax(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		url  string
		env  map[string]string
		// sources: where the message must say each value came from.
		sources []string
	}{
		{"variable min above URL max", poolTestURL + "&pool_max_conns=4", map[string]string{"DB_MIN_CONNS": "5"},
			[]string{"5 (DB_MIN_CONNS)", "4 (pool_max_conns in DATABASE_URL)"}},
		{"URL min above variable max", poolTestURL + "&pool_min_conns=9", map[string]string{"DB_MAX_CONNS": "8"},
			[]string{"9 (pool_min_conns in DATABASE_URL)", "8 (DB_MAX_CONNS)"}},
		{"URL min above the default max", poolTestURL + "&pool_min_conns=11", nil,
			[]string{"11 (pool_min_conns in DATABASE_URL)", "10 (the default)"}},
		{"variable min above the default max", poolTestURL, map[string]string{"DB_MIN_CONNS": "11"},
			[]string{"11 (DB_MIN_CONNS)", "10 (the default)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, err := poolSettingsFromEnv(func(k string) string { return tt.env[k] })
			if err != nil {
				t.Fatal(err)
			}
			_, err = poolConfig(tt.url, s)
			if err == nil || !strings.Contains(err.Error(), "DB_MIN_CONNS") {
				t.Fatalf("err = %v, want an error naming DB_MIN_CONNS", err)
			}
			for _, src := range tt.sources {
				if !strings.Contains(err.Error(), src) {
					t.Fatalf("err = %v, want it to name %q", err, src)
				}
			}
		})
	}
}

// An invalid DB_* variable stops run before it connects, with an error that
// names the variable. It sets environment variables, so it is not parallel.
func TestRunStopsOnInvalidPoolVariable(t *testing.T) {
	t.Setenv("DATABASE_URL", poolTestURL)
	t.Setenv("JWT_SECRET", strings.Repeat("s", minJWTSecret))
	t.Setenv("STATIC_DIR", "")
	t.Setenv("TRUSTED_PROXIES", "")
	for _, v := range []string{"DB_MIN_CONNS", "DB_MAX_CONN_LIFETIME", "DB_MAX_CONN_IDLE_TIME"} {
		t.Setenv(v, "")
	}
	t.Setenv("DB_MAX_CONNS", "0")
	if err := run(); err == nil || !strings.Contains(err.Error(), "DB_MAX_CONNS") {
		t.Fatalf("run = %v, want an error naming DB_MAX_CONNS", err)
	}
}
