package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func cleanupRateLimitRows(t *testing.T, l *limiter) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := l.db.Exec(context.Background(), "DELETE FROM rate_limits WHERE starts_with(key, $1)", l.prefix); err != nil {
			t.Error(err)
		}
	})
}

// Fill a bucket through cheap register requests from distinct IPv6 /64s,
// then race across two pods for the final slot. Keep this serial so other
// fixtures cannot add rows to the bucket while it is being counted.
func TestRegisterLimiterBoundsRowsAcrossPods(t *testing.T) {
	a, b := sharedEnvs(t)
	db, prefix := a.srv.DB, a.srv.limiter.prefix
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), "DELETE FROM rate_limits WHERE starts_with(key, $1)", prefix)
	})
	const capacity = 256
	var bucket, existing int
	if err := db.QueryRow(t.Context(), "SELECT b, count(key) FROM generate_series(0,255) b LEFT JOIN rate_limits ON (hashtext(key) & 255) = b AND reset_at > now() GROUP BY b ORDER BY count(key), b LIMIT 1").Scan(&bucket, &existing); err != nil {
		t.Fatal(err)
	}
	fill := capacity - existing - 1
	if fill < 1 {
		t.Fatalf("test database has at least %d rows in every bucket; want space for fixture keys", existing)
	}
	addresses := registerAddressesInBucket(t, a.srv.limiter, bucket, fill+8)

	attempt := func(h http.Handler, addr string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/register", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = net.JoinHostPort(addr+"1", "1234")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	ha, hb := a.srv.Handler(), b.srv.Handler()
	for _, addr := range addresses[:fill] {
		if rec := attempt(ha, addr); rec.Code != http.StatusBadRequest {
			t.Fatalf("register below capacity: status %d, want 400", rec.Code)
		}
	}
	admitted := concurrently(8, func(i int) bool {
		h := ha
		if i%2 == 0 {
			h = hb
		}
		rec := attempt(h, addresses[fill+i])
		if rec.Code != http.StatusBadRequest && (rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "") {
			t.Errorf("register at capacity: status %d, want 400 or 429 with Retry-After", rec.Code)
		}
		return rec.Code == http.StatusBadRequest
	})
	var count int
	if err := db.QueryRow(t.Context(), "SELECT count(*) FROM rate_limits WHERE (hashtext(key) & 255) = $1 AND reset_at > now()", bucket).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if admitted != 1 || count != capacity {
		t.Errorf("admitted %d of 8, stored %d rows; want 1 and %d", admitted, count, capacity)
	}
	if rec := attempt(hb, addresses[0]); rec.Code != http.StatusBadRequest {
		t.Errorf("an existing key in a full bucket got %d, want 400", rec.Code)
	}
}

// Rows whose window is over wait for the hourly purge; they must not keep a
// bucket full. Attacker-chosen keys (login-user|<name>) can be aimed at one
// bucket, so expired rows counting as capacity would refuse every new key in
// it until the purge (#222 red-team). Serial: it fills a shared bucket.
func TestExpiredRowsDoNotHoldBucketCapacity(t *testing.T) {
	a, _ := sharedEnvs(t)
	db, prefix := a.srv.DB, a.srv.limiter.prefix
	t.Cleanup(func() {
		_, _ = db.Exec(context.Background(), "DELETE FROM rate_limits WHERE starts_with(key, $1)", prefix)
	})
	addr := registerAddressesInBucket(t, a.srv.limiter, 0, 1)[0]
	var bucket int
	if err := db.QueryRow(t.Context(), "SELECT hashtext($1 || 'register|' || $2 || '/64') & 255", prefix, addr).Scan(&bucket); err != nil {
		t.Fatal(err)
	}
	// A full bucket of keys whose windows ended a minute ago.
	tag, err := db.Exec(t.Context(), `INSERT INTO rate_limits (key, count, "limit", reset_at)
		SELECT k, 1, 10, now() - interval '1 minute'
		FROM (SELECT $1 || 'expired|' || i AS k FROM generate_series(1, 200000) i) c
		WHERE (hashtext(k) & 255) = $2 LIMIT $3`, prefix, bucket, rateLimitBucketRows)
	if err != nil || tag.RowsAffected() != rateLimitBucketRows {
		t.Fatalf("expired fixture rows: %d, err=%v", tag.RowsAffected(), err)
	}

	req := httptest.NewRequest("POST", "/api/register", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = net.JoinHostPort(addr+"1", "1234")
	rec := httptest.NewRecorder()
	a.srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("register with only expired rows in its bucket: status %d, want 400 (admitted, then the empty body is rejected)", rec.Code)
	}
}

func registerAddressesInBucket(t *testing.T, l *limiter, bucket, size int) []string {
	t.Helper()
	rows, err := l.db.Query(t.Context(), "SELECT addr FROM (SELECT '2001:db8:' || to_hex(i / 65535 + 1) || ':' || to_hex(i % 65535 + 1) || '::' AS addr FROM generate_series(1,262144) i) candidates WHERE (hashtext($1 || 'register|' || addr || '/64') & 255) = $2 LIMIT $3", l.prefix, bucket, size)
	if err != nil {
		t.Fatal(err)
	}
	addresses, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(addresses) != size {
		t.Fatalf("colliding addresses: got %d, err=%v", len(addresses), err)
	}
	return addresses
}

// A CHECK constraint makes even a transient insertion of an unneeded key
// fail. Checking only the final row count would miss inserts later deleted.
// The constraint affects the shared table, so this test runs serially.
func TestRefusedLoginDoesNotWriteUnneededKeys(t *testing.T) {
	env := newTestEnv(t)
	cleanupRateLimitRows(t, env.srv.limiter)
	env.srv.RateLimits.LoginPerIP = 1
	env.srv.RateLimits.LoginPerUser = 1
	h, db := env.srv.Handler(), env.srv.DB
	const fullIP = "198.51.100.209:1234"
	for _, tc := range []struct{ address, name string }{
		{fullIP, "ip-capacity-probe"},
		{"198.51.100.208:1234", "user-capacity-probe"},
	} {
		if rec := loginAs(h, tc.address, tc.name, "wrong-password"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("seeding full key: status %d, want 401", rec.Code)
		}
	}
	if _, err := db.Exec(t.Context(), "ALTER TABLE rate_limits ADD CONSTRAINT test_no_unneeded_key CHECK (key NOT LIKE '%|no-write-probe' AND key NOT LIKE '%|198.51.100.210%') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec(context.Background(), "ALTER TABLE rate_limits DROP CONSTRAINT test_no_unneeded_key"); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct{ address, name string }{
		{fullIP, "no-write-probe"},
		{"198.51.100.210:1234", "user-capacity-probe"},
	} {
		if rec := loginAs(h, tc.address, tc.name, "wrong-password"); rec.Code != http.StatusTooManyRequests {
			t.Errorf("%s at %s returned %d, want 429 without writing a new key", tc.name, tc.address, rec.Code)
		}
	}
}
