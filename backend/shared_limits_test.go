package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Shared login and register limits and one purge per cluster (#183).

// sharedEnvs returns two servers on the test database that count against the
// same rate-limit keys. They share the application clock for auth tests;
// PostgreSQL supplies the time for the limiter itself.
func sharedEnvs(t *testing.T) (*testEnv, *testEnv) {
	t.Helper()
	a, b := newTestEnv(t), newTestEnv(t)
	b.srv.limiter.prefix = a.srv.limiter.prefix
	b.srv.Now = a.clock.Now
	return a, b
}

func TestLoginLimitSharedAcrossServers(t *testing.T) {
	t.Parallel()
	a, b := sharedEnvs(t)
	_, u := a.registered()
	ha, hb := a.srv.Handler(), b.srv.Handler()
	const ip = "192.0.2.50:1000"
	// 5 failures for one (IP, username), split across both servers.
	for i := range loginPerUserIP {
		h := ha
		if i%2 == 1 {
			h = hb
		}
		if rec := loginAs(h, ip, u.Username, "wrong-password"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d, want 401", i+1, rec.Code)
		}
	}
	// The sixth is refused on either server, even with the right password.
	for name, h := range map[string]http.Handler{"server A": ha, "server B": hb} {
		rec := loginAs(h, ip, u.Username, "password123")
		if rec.Code != http.StatusTooManyRequests {
			t.Fatalf("%s: sixth attempt = %d, want 429 (limits are per pod)", name, rec.Code)
		}
		if rec.Header().Get("Retry-After") == "" {
			t.Fatalf("%s: 429 without Retry-After", name)
		}
	}
	// Another address is not blocked; the window passes for both.
	if rec := loginAs(hb, "192.0.2.51:1000", u.Username, "password123"); rec.Code != http.StatusOK {
		t.Fatalf("another address = %d, want 200", rec.Code)
	}
	a.expireRateLimits()
	if rec := loginAs(hb, ip, u.Username, "password123"); rec.Code != http.StatusOK {
		t.Fatalf("after the window = %d, want 200", rec.Code)
	}
}

func TestRegisterLimitSharedAcrossServers(t *testing.T) {
	t.Parallel()
	a, b := sharedEnvs(t)
	attempt := func(h http.Handler) int {
		// An invalid body still counts as an attempt and creates no account.
		req, _ := http.NewRequest("POST", "/api/register", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "192.0.2.60:1000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	ha, hb := a.srv.Handler(), b.srv.Handler()
	for i := range registerPerIP {
		h := ha
		if i%2 == 1 {
			h = hb
		}
		if code := attempt(h); code != http.StatusBadRequest {
			t.Fatalf("attempt %d = %d, want 400", i+1, code)
		}
	}
	if code := attempt(ha); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit on A = %d, want 429", code)
	}
	if code := attempt(hb); code != http.StatusTooManyRequests {
		t.Fatalf("over the limit on B = %d, want 429", code)
	}
}

// concurrently runs attempt(0..n-1) in n goroutines released at once and
// returns how many reported true.
func concurrently(n int, attempt func(i int) bool) int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted := 0
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			if attempt(i) {
				mu.Lock()
				admitted++
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	return admitted
}

// storedCount reads the count of a limiter key of env's server.
func storedCount(t *testing.T, env *testEnv, key string) int {
	t.Helper()
	var count int
	if err := env.srv.DB.QueryRow(t.Context(), "SELECT count FROM rate_limits WHERE key = $1", env.srv.limiter.prefix+key).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// 50 concurrent attempts on one key with a limit of 5, from two servers, let
// exactly 5 through.
func TestLimiterConcurrentAttempts(t *testing.T) {
	t.Parallel()
	const n, limit = 50, 5
	a, b := sharedEnvs(t)
	got := concurrently(n, func(i int) bool {
		l := a.srv.limiter
		if i%2 == 1 {
			l = b.srv.limiter
		}
		wait, err := l.take(t.Context(), []string{"burst"}, []int{limit})
		if err != nil {
			t.Errorf("take: %v", err)
		}
		return err == nil && wait == 0
	})
	if got != limit {
		t.Fatalf("%d attempts admitted at once, want %d", got, limit)
	}
	if c := storedCount(t, a, "burst"); c != limit {
		t.Fatalf("stored count = %d, want %d", c, limit)
	}
}

// 50 concurrent failed logins for one (IP, username) across two servers:
// exactly 5 reach the password check, and the refused ones give back what
// they counted on the per-IP and per-user keys.
func TestLoginConcurrentAttemptsAcrossServers(t *testing.T) {
	t.Parallel()
	const n = 50
	a, b := sharedEnvs(t)
	_, u := a.registered()
	ha, hb := a.srv.Handler(), b.srv.Handler()
	codes := make([]int, n)
	concurrently(n, func(i int) bool {
		h := ha
		if i%2 == 1 {
			h = hb
		}
		codes[i] = loginAs(h, "192.0.2.70:1000", u.Username, "wrong-password").Code
		return false
	})
	tally := map[int]int{}
	for _, c := range codes {
		tally[c]++
	}
	if tally[http.StatusUnauthorized] != loginPerUserIP || tally[http.StatusTooManyRequests] != n-loginPerUserIP {
		t.Fatalf("answers %v, want %d x 401 and %d x 429", tally, loginPerUserIP, n-loginPerUserIP)
	}
	for _, k := range []string{"login-ip|192.0.2.70", "login-user|" + u.Username} {
		if c := storedCount(t, a, k); c != loginPerUserIP {
			t.Fatalf("%s count = %d, want %d", k, c, loginPerUserIP)
		}
	}
}

// With the limiter's database unreachable, login and register answer 503 and
// stop before any password work: the right password does not log in, and no
// account is created.
func TestLimiterFailsClosedWhenDatabaseDown(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, u := env.registered()
	env.srv.limiter.db = closedDB(t) // the users table still answers
	h := env.srv.Handler()

	rec := loginAs(h, "192.0.2.80:1000", u.Username, "password123")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("login with the limiter down = %d, want 503", rec.Code)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie && c.Value != "" {
			t.Fatal("a session was issued although the attempt was not counted")
		}
	}

	name := uniqueName(t)
	cleanupUser(t, name)
	req, _ := http.NewRequest("POST", "/api/register", strings.NewReader(fmt.Sprintf(`{"username":%q,"password":"password123"}`, name)))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "192.0.2.80:1000"
	reg := httptest.NewRecorder()
	h.ServeHTTP(reg, req)
	if reg.Code != http.StatusServiceUnavailable {
		t.Fatalf("register with the limiter down = %d, want 503", reg.Code)
	}
	if _, err := userIDByName(t.Context(), env.srv.DB, name); err != errNotFound {
		t.Fatalf("account created although the limiter was down: %v", err)
	}

	// The whole database down: still 503, not 500 or 401.
	down := NewServer(closedDB(t), testSecret, false)
	if rec := loginAs(down.Handler(), "192.0.2.81:1000", u.Username, "password123"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("login with the database down = %d, want 503", rec.Code)
	}
}

func TestRateLimitsFromEnv(t *testing.T) {
	t.Parallel()
	got, err := rateLimitsFromEnv(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	// Literal values: the defaults are today's production limits.
	want := rateLimits{Window: 15 * time.Minute, LoginPerUserIP: 5, LoginPerIP: 30, LoginPerUser: 10, RegisterPerIP: 10}
	if got != want {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	env := map[string]string{
		"RATE_LIMIT_WINDOW": "1h", "LOGIN_LIMIT_PER_USER_IP": "50", "LOGIN_LIMIT_PER_IP": "100000",
		"LOGIN_LIMIT_PER_USER": "1000", "REGISTER_LIMIT_PER_IP": "1000000",
	}
	got, err = rateLimitsFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	want = rateLimits{Window: time.Hour, LoginPerUserIP: 50, LoginPerIP: 100000, LoginPerUser: 1000, RegisterPerIP: 1000000}
	if got != want {
		t.Fatalf("overrides = %+v, want %+v", got, want)
	}
	for name, bad := range map[string][]string{
		"LOGIN_LIMIT_PER_USER_IP": {"0", "-1", "abc", "1.5", "1000001"},
		"LOGIN_LIMIT_PER_IP":      {"0", "x"},
		"LOGIN_LIMIT_PER_USER":    {"0", " 10"},
		"REGISTER_LIMIT_PER_IP":   {"0", "1e3"},
		"RATE_LIMIT_WINDOW":       {"0s", "500ms", "25h", "15", "-1m", "abc"},
	} {
		for _, v := range bad {
			_, err := rateLimitsFromEnv(func(k string) string {
				if k == name {
					return v
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s=%q: err = %v, want an error naming %s", name, v, err, name)
			}
		}
	}
}

// An invalid limit variable stops run before it connects. It sets
// environment variables, so it is not parallel.
func TestRunStopsOnInvalidRateLimitVariable(t *testing.T) {
	t.Setenv("DATABASE_URL", poolTestURL)
	t.Setenv("JWT_SECRET", strings.Repeat("s", minJWTSecret))
	t.Setenv("STATIC_DIR", "")
	t.Setenv("TRUSTED_PROXIES", "")
	for _, v := range []string{"DB_MAX_CONNS", "DB_MIN_CONNS", "DB_MAX_CONN_LIFETIME", "DB_MAX_CONN_IDLE_TIME",
		"LOGIN_LIMIT_PER_USER_IP", "LOGIN_LIMIT_PER_IP", "LOGIN_LIMIT_PER_USER", "RATE_LIMIT_WINDOW"} {
		t.Setenv(v, "")
	}
	t.Setenv("REGISTER_LIMIT_PER_IP", "ten")
	if err := run(); err == nil || !strings.Contains(err.Error(), "REGISTER_LIMIT_PER_IP") {
		t.Fatalf("run = %v, want an error naming REGISTER_LIMIT_PER_IP", err)
	}
}

// Two servers (two pools, as two pods) schedule and work the purge job at the
// same tick (#183, through the job queue since #193): the purge runs once,
// and once again only when the next hour comes. It also deletes the expired
// rate-limit rows and keeps the live ones.
//
// Not parallel: it purges every expired document and limiter row.
func TestPurgeRunsOncePerClusterHour(t *testing.T) {
	env := newTestEnv(t)
	podA := env.srv.DB
	podB, err := pgxpool.New(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(podB.Close)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := podA.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	cleanupPurgeJobs(t, podA)

	var runs atomic.Int32
	queue := func(pod *pgxpool.Pool) *jobQueue {
		h := purgeJobHandler(pod)
		run := h.Run
		h.Run = func(ctx context.Context, j job) error {
			runs.Add(1)
			return run(ctx, j)
		}
		return newJobQueue(pod, map[string]jobHandler{purgeJob: h})
	}
	pods := []*pgxpool.Pool{podA, podB}
	queues := []*jobQueue{queue(podA), queue(podB)}

	c, _ := env.registered()
	prefix := env.srv.limiter.prefix
	trash := func() string {
		id := c.createDoc("Old trash")["id"].(string)
		exec("UPDATE documents SET trashed_at = now() - interval '31 days' WHERE id = $1::uuid", id)
		return id
	}
	exists := func(sql string, arg any) bool {
		t.Helper()
		var ok bool
		if err := podA.QueryRow(ctx, "SELECT EXISTS ("+sql+")", arg).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	// tick: both pods enqueue the hour's purge, then both workers look for
	// a job at once. It returns how many purges ran.
	tick := func() int32 {
		t.Helper()
		runs.Store(0)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range pods {
			wg.Go(func() {
				<-start
				if _, err := enqueuePeriodic(ctx, pods[i], purgeJob, purgeInterval); err != nil {
					t.Errorf("pod %d enqueue: %v", i, err)
				}
				if _, err := queues[i].runOnce(ctx); err != nil {
					t.Errorf("pod %d: %v", i, err)
				}
			})
		}
		close(start)
		wg.Wait()
		return runs.Load()
	}

	for hour := range 3 {
		doc := trash()
		exec(`INSERT INTO rate_limits (key, count, "limit", reset_at) VALUES ($1, 5, 5, now() - interval '1 second'), ($2, 5, 5, now() + interval '10 minutes')`,
			prefix+fmt.Sprintf("expired-%d", hour), prefix+fmt.Sprintf("live-%d", hour))
		if n := tick(); n != 1 {
			t.Fatalf("hour %d: the purge ran %d times across two pods, want 1", hour, n)
		}
		if exists("SELECT 1 FROM documents WHERE id = $1::uuid", doc) {
			t.Fatalf("hour %d: old trash not purged", hour)
		}
		if exists("SELECT 1 FROM rate_limits WHERE key = $1", prefix+fmt.Sprintf("expired-%d", hour)) {
			t.Fatalf("hour %d: expired rate-limit row kept", hour)
		}
		if !exists("SELECT 1 FROM rate_limits WHERE key = $1", prefix+fmt.Sprintf("live-%d", hour)) {
			t.Fatalf("hour %d: live rate-limit row deleted", hour)
		}
		if exists("SELECT 1 FROM jobs WHERE kind = $1 AND state <> 'done'", purgeJob) {
			t.Fatalf("hour %d: a purge job is not done", hour)
		}
		// Another tick within the same hour: nobody purges.
		if n := tick(); n != 0 {
			t.Fatalf("hour %d: the purge ran again %d times within the hour", hour, n)
		}
		// The next hour: the hour's key no longer names the current hour.
		exec("UPDATE jobs SET unique_key = unique_key || '-before-' || id WHERE kind = $1", purgeJob)
	}
}

// cleanupPurgeJobs deletes the purge jobs now and when the test ends, so the
// current hour has none.
func cleanupPurgeJobs(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	if _, err := db.Exec(t.Context(), "DELETE FROM jobs WHERE kind = $1", purgeJob); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), "DELETE FROM jobs WHERE kind = $1", purgeJob) })
}

// The purge never waits on a rate-limit row that a login or register attempt
// holds. The attempt locks its keys in key order and the purge's DELETE would
// lock expired rows in heap order, so two expired keys reached in opposite
// orders deadlock, and the loser is either the attempt (a 503) or the whole
// hour's purge. Here an attempt holds one expired row: the purge must skip it,
// delete the other expired row and commit at once.
//
// Not parallel: it purges every expired document and limiter row.
func TestPurgeSkipsLockedRateLimitRows(t *testing.T) {
	env := newTestEnv(t)
	db := env.srv.DB
	ctx := t.Context()

	prefix := env.srv.limiter.prefix
	held, free := prefix+"expired-held", prefix+"expired-free"
	if _, err := db.Exec(ctx, `INSERT INTO rate_limits (key, count, "limit", reset_at)
		VALUES ($1, 5, 5, now() - interval '1 second'), ($2, 5, 5, now() - interval '1 second')`, held, free); err != nil {
		t.Fatal(err)
	}

	// An attempt in flight: it holds the row lock until it commits.
	attempt, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Rollback(context.Background()) //nolint:errcheck // cleanup
	if _, err := attempt.Exec(ctx, "SELECT 1 FROM rate_limits WHERE key = $1 FOR UPDATE", held); err != nil {
		t.Fatal(err)
	}

	pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := purgeExpired(pctx, db); err != nil {
		t.Fatalf("purge with a held rate-limit row: %v, want it to skip the row and commit", err)
	}
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var heldLeft, freeLeft bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM rate_limits WHERE key = $1), EXISTS (SELECT 1 FROM rate_limits WHERE key = $2)",
		held, free).Scan(&heldLeft, &freeLeft); err != nil {
		t.Fatal(err)
	}
	if !heldLeft || freeLeft {
		t.Fatalf("after the purge: held row kept=%v (want true), free expired row kept=%v (want false)", heldLeft, freeLeft)
	}
	_, _ = db.Exec(context.Background(), "DELETE FROM rate_limits WHERE key = $1", held)
}

// A peer's application clock must not restart a window opened by another pod.
func TestLimiterUsesDatabaseClockAcrossPods(t *testing.T) {
	t.Parallel()
	a, b := sharedEnvs(t)
	cleanupRateLimitRows(t, a.srv.limiter)
	b.clock.Advance(2 * limitWindow)
	b.srv.Now = b.clock.Now
	key := "skew"
	if wait := takeAttempt(t, a.srv.limiter, []string{key}, []int{1}); wait != 0 {
		t.Fatalf("first attempt refused for %v", wait)
	}
	if wait := takeAttempt(t, b.srv.limiter, []string{key}, []int{1}); wait <= 0 || wait > limitWindow {
		t.Errorf("attempt on a fast pod returned wait %v, want a live database window", wait)
	}
}

// The purge and limiter must agree about whether a window is still live.
// This runs serially because purgeOnce affects the shared test database.
func TestLimiterUsesDatabaseClockForPurge(t *testing.T) {
	env := newTestEnv(t)
	cleanupRateLimitRows(t, env.srv.limiter)
	env.clock.Advance(-2 * limitWindow)
	ctx := t.Context()
	db := env.srv.DB
	key := "skew-purge"
	if wait := takeAttempt(t, env.srv.limiter, []string{key}, []int{1}); wait != 0 {
		t.Fatalf("first attempt refused for %v", wait)
	}
	if _, err := purgeExpired(ctx, db); err != nil {
		t.Fatalf("purge: %v", err)
	}
	if wait := takeAttempt(t, env.srv.limiter, []string{key}, []int{1}); wait <= 0 || wait > limitWindow {
		t.Errorf("attempt after purge on a slow pod returned wait %v, want a live database window", wait)
	}
}
