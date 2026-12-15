package main

import (
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Database pool defaults (#177). pgxpool's own default of max(4, CPUs)
// connections made every request of a pod queue on 4 connections.
const (
	defaultDBMaxConns        = 10
	defaultDBMinConns        = 1
	defaultDBMaxConnLifetime = 30 * time.Minute
	defaultDBMaxConnIdleTime = 5 * time.Minute
	maxDBConns               = 1000
)

// poolSettings holds the DB_* variables; nil means the variable is not set.
// Each setting comes from its variable when set, else from the matching
// pool_* parameter of DATABASE_URL, else from the default above.
type poolSettings struct {
	MaxConns        *int32         // DB_MAX_CONNS, pool_max_conns
	MinConns        *int32         // DB_MIN_CONNS, pool_min_conns
	MaxConnLifetime *time.Duration // DB_MAX_CONN_LIFETIME, pool_max_conn_lifetime
	MaxConnIdleTime *time.Duration // DB_MAX_CONN_IDLE_TIME, pool_max_conn_idle_time
}

// poolSettingsFromEnv reads the DB_* variables. Every error names its variable.
func poolSettingsFromEnv(getenv func(string) string) (poolSettings, error) {
	var s poolSettings
	for _, c := range []struct {
		name string
		min  int
		dst  **int32
	}{
		{"DB_MAX_CONNS", 1, &s.MaxConns},
		{"DB_MIN_CONNS", 0, &s.MinConns},
	} {
		v := getenv(c.name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < c.min || n > maxDBConns {
			return s, fmt.Errorf("%s must be a whole number from %d to %d", c.name, c.min, maxDBConns)
		}
		n32 := int32(n) //nolint:gosec // bounded by maxDBConns above
		*c.dst = &n32
	}
	for _, c := range []struct {
		name string
		dst  **time.Duration
	}{
		{"DB_MAX_CONN_LIFETIME", &s.MaxConnLifetime},
		{"DB_MAX_CONN_IDLE_TIME", &s.MaxConnIdleTime},
	} {
		v := getenv(c.name)
		if v == "" {
			continue
		}
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return s, fmt.Errorf("%s must be a positive duration such as 30m", c.name)
		}
		*c.dst = &d
	}
	// Both variables set: refuse here, naming both. Otherwise the maximum
	// in effect may come from DATABASE_URL, which poolConfig checks (#203).
	if s.MinConns != nil && s.MaxConns != nil && *s.MinConns > *s.MaxConns {
		return s, fmt.Errorf("DB_MIN_CONNS (%d) must not exceed DB_MAX_CONNS (%d)", *s.MinConns, *s.MaxConns)
	}
	return s, nil
}

// settingSource names where a pool setting in effect comes from.
func settingSource(variable string, set bool, param string, inURL map[string]string) string {
	if set {
		return variable
	}
	if _, ok := inURL[param]; ok {
		return param + " in DATABASE_URL"
	}
	return "the default"
}

// poolConfig builds the pool configuration for databaseURL with s applied.
// The connection lifetime gets a jitter of a tenth of it, so the pool's
// connections are not all replaced at the same moment, unless DATABASE_URL
// sets pool_max_conn_lifetime_jitter.
func poolConfig(databaseURL string, s poolSettings) (*pgxpool.Config, error) {
	// pgxpool.ParseConfig removes the pool_* parameters it reads, so read
	// which of them the URL sets from a plain parse first.
	conn, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	inURL := conn.RuntimeParams
	pc, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, err
	}
	pick32 := func(param string, env *int32, def int32, dst *int32) {
		if env != nil {
			*dst = *env
		} else if _, ok := inURL[param]; !ok {
			*dst = def
		}
	}
	pickDur := func(param string, env *time.Duration, def time.Duration, dst *time.Duration) {
		if env != nil {
			*dst = *env
		} else if _, ok := inURL[param]; !ok {
			*dst = def
		}
	}
	pick32("pool_max_conns", s.MaxConns, defaultDBMaxConns, &pc.MaxConns)
	pick32("pool_min_conns", s.MinConns, defaultDBMinConns, &pc.MinConns)
	pickDur("pool_max_conn_lifetime", s.MaxConnLifetime, defaultDBMaxConnLifetime, &pc.MaxConnLifetime)
	pickDur("pool_max_conn_idle_time", s.MaxConnIdleTime, defaultDBMaxConnIdleTime, &pc.MaxConnIdleTime)
	if _, ok := inURL["pool_max_conn_lifetime_jitter"]; !ok {
		pc.MaxConnLifetimeJitter = pc.MaxConnLifetime / 10
	}
	if pc.MinConns > pc.MaxConns {
		return nil, fmt.Errorf("pool minimum %d (%s) must not exceed the maximum %d (%s); set DB_MIN_CONNS or DB_MAX_CONNS",
			pc.MinConns, settingSource("DB_MIN_CONNS", s.MinConns != nil, "pool_min_conns", inURL),
			pc.MaxConns, settingSource("DB_MAX_CONNS", s.MaxConns != nil, "pool_max_conns", inURL))
	}
	return pc, nil
}
