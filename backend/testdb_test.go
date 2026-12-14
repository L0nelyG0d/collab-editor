package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// knownSkipsFile lists, one per line, the top-level tests that may skip when
// TEST_DATABASE_URL is not set. A database test that is not listed fails
// instead of skipping, so a missing database never hides a test silently.
const knownSkipsFile = "known-skips.txt"

var (
	sharedPoolOnce sync.Once
	sharedPool     *pgxpool.Pool
	sharedPoolErr  error
)

func TestMain(m *testing.M) {
	bcryptCost = bcrypt.MinCost // hashing speed is not under test
	// Every Server gets its own rate-limit keys on the shared test database,
	// as it had its own counters when they lived in memory; a test that wants
	// two servers to share them copies one prefix to the other.
	newLimiterPrefix = func() string {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		return "test-" + hex.EncodeToString(b) + "|"
	}
	code := m.Run()
	if sharedPool != nil {
		sharedPool.Close()
	}
	os.Exit(code)
}

// testDB returns a pool on the throwaway test database with the schema applied.
func testDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		top, _, _ := strings.Cut(t.Name(), "/")
		if knownSkip(t, top) {
			t.Skipf("TEST_DATABASE_URL is not set; database test %s skipped (listed in %s)", top, knownSkipsFile)
		}
		t.Fatalf("TEST_DATABASE_URL is not set and %s is not listed in %s", top, knownSkipsFile)
	}
	sharedPoolOnce.Do(func() {
		sharedPool, sharedPoolErr = pgxpool.New(context.Background(), url)
		if sharedPoolErr == nil {
			_, sharedPoolErr = ensureSchema(context.Background(), sharedPool)
		}
	})
	if sharedPoolErr != nil {
		t.Fatalf("test database: %v", sharedPoolErr)
	}
	return sharedPool
}

func knownSkip(t *testing.T, name string) bool {
	t.Helper()
	f, err := os.Open(knownSkipsFile)
	if err != nil {
		t.Fatalf("open %s: %v", knownSkipsFile, err)
	}
	defer f.Close() //nolint:errcheck // read-only file
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line != "" && !strings.HasPrefix(line, "#") && line == name {
			return true
		}
	}
	return false
}
