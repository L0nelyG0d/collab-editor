package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
)

func TestLimitsFromEnv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		env     map[string]string
		want    limits
		wantErr bool
	}{
		{"defaults", nil, limits{100, 50, 200 << 20, 1000}, false},
		{"all set", map[string]string{"MAX_DOCUMENTS_PER_USER": "7", "MAX_VERSIONS_PER_DOCUMENT": "8", "MAX_STORAGE_MB_PER_USER": "9", "MAX_MEMBERSHIPS_PER_USER": "10"}, limits{7, 8, 9 << 20, 10}, false},
		{"memberships zero", map[string]string{"MAX_MEMBERSHIPS_PER_USER": "0"}, limits{}, true},
		{"zero", map[string]string{"MAX_DOCUMENTS_PER_USER": "0"}, limits{}, true},
		{"negative", map[string]string{"MAX_STORAGE_MB_PER_USER": "-1"}, limits{}, true},
		{"not a number", map[string]string{"MAX_VERSIONS_PER_DOCUMENT": "many"}, limits{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := limitsFromEnv(func(k string) string { return tt.env[k] })
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && got != tt.want {
				t.Fatalf("limits = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func expectLimit(t *testing.T, r response, text string) {
	t.Helper()
	msg, _ := r.Body["error"].(string)
	if r.Code != http.StatusUnprocessableEntity || !strings.Contains(msg, text) {
		t.Fatalf("got %d %s, want 422 with %q", r.Code, r.Raw, text)
	}
}

func TestDocumentLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.DocumentsPerUser = 2
	c, _ := env.registered()
	id := c.createDoc("One")["id"].(string)
	c.createDoc("Two")
	create := func() response { return c.do("POST", "/api/documents", map[string]string{"title": "More"}) }
	expectLimit(t, create(), "limit of 2 documents")
	expectLimit(t, c.do("POST", "/api/documents/"+id+"/duplicate", nil), "limit of 2 documents")

	// The trash still counts; deleting for good makes room.
	c.do("DELETE", "/api/documents/"+id, nil)
	expectLimit(t, create(), "limit of 2 documents")
	c.do("DELETE", "/api/documents/"+id+"?permanent=1", nil)
	if r := create(); r.Code != http.StatusCreated {
		t.Fatalf("after making room = %d %s", r.Code, r.Raw)
	}
}

// Requests at the same moment cannot pass a limit together.
func TestLimitsHoldUnderConcurrency(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.DocumentsPerUser = 3
	env.srv.Limits.VersionsPerDocument = 2
	c, _ := env.registered()
	id := c.createDoc("Source")["id"].(string)
	tests := []struct {
		name, path string
		body       any
		want       int32
	}{
		{"versions", "/versions", map[string]string{"name": "v", "state": b64("state")}, 2},
		{"duplicates", "/duplicate", nil, 2}, // plus the source
	}
	for _, tt := range tests {
		var created atomic.Int32
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				switch r := c.do("POST", "/api/documents/"+id+tt.path, tt.body); r.Code {
				case http.StatusCreated:
					created.Add(1)
				case http.StatusUnprocessableEntity:
				default:
					t.Errorf("%s: %d %s", tt.name, r.Code, r.Raw)
				}
			})
		}
		wg.Wait()
		if created.Load() != tt.want {
			t.Errorf("%s: %d created, want %d", tt.name, created.Load(), tt.want)
		}
	}
}

func TestVersionLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.VersionsPerDocument = 1
	s := env.sharedDoc()
	s.owner.saveVersion(s.id, "First", "state")
	body := map[string]string{"name": "Second", "state": b64("state")}
	expectLimit(t, s.editor.do("POST", "/api/documents/"+s.id+"/versions", body), "limit of 1 saved versions")
	expectLimit(t, s.editor.do("POST", "/api/documents/"+s.id+"/versions", body), "delete a version or make a copy")
	// Someone without the right to save learns nothing about the limit.
	if r := s.viewer.do("POST", "/api/documents/"+s.id+"/versions", body); r.Code != http.StatusForbidden {
		t.Fatalf("viewer = %d, want 403", r.Code)
	}
}

func TestStorageLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	s := env.sharedDoc()
	w, _, _ := env.join(s.editor, s.id)
	w.write(1, strings.Repeat("a", 600))

	// Another document of the same owner shares the limit, and so do
	// versions and copies.
	other := s.owner.createDoc("Other")["id"].(string)
	expectLimit(t, s.owner.do("POST", "/api/documents/"+other+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("b", 401))}), "storage")
	expectLimit(t, s.owner.do("POST", "/api/documents/"+s.id+"/duplicate", nil), "storage")
	// The copy counts for whoever makes it.
	if r := s.viewer.do("POST", "/api/documents/"+s.id+"/duplicate", nil); r.Code != http.StatusCreated {
		t.Fatalf("copy by the viewer = %d %s", r.Code, r.Raw)
	}

	// A live update over the limit is refused and not stored; others stay.
	owner, _, _ := env.join(s.owner, s.id)
	w.send(updateFrame(2, strings.Repeat("c", 401)))
	w.expectClose(closeStorageFull)
	if n, last := storedUpdates(t, s.id); n != 1 || last != 1 {
		t.Fatalf("stored %d updates, last %d; want 1, 1", n, last)
	}
	owner.write(1, strings.Repeat("d", 400)) // exactly full
}

// A COMPACT cannot be used to store more than the limit allows.
func TestStorageLimitCompaction(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	env.srv.hub.compactAfter = 1
	s := env.sharedDoc()
	w, _, _ := env.join(s.owner, s.id)
	w.write(1, "one")
	w.write(2, "two")
	w.expectCompactRequest(2)
	w.send(compactFrame(2, strings.Repeat("x", 2000)))
	w.write(3, "three")
	if d := loadStored(t, s.id); d.snapshotSeq != 0 || d.rows != "1:one 2:two 3:three " {
		t.Fatalf("oversized snapshot was stored: %+v", d)
	}
}

func TestTransferRespectsNewOwnersLimits(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.DocumentsPerUser = 1
	s := env.sharedDoc()
	s.editor.createDoc("Their own")
	name := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	expectLimit(t, s.owner.do("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": name}), "new owner has no room")
	if r := s.owner.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != roleOwner {
		t.Fatalf("after the refusal the role is %v", r.Body["role"])
	}
}

// Rooms of the same owner share the byte limit: each write is checked
// against what all of the owner's documents store (#33).
func TestStorageLimitAcrossRooms(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	c, _ := env.registered()
	a := c.createDoc("A")["id"].(string)
	b := c.createDoc("B")["id"].(string)
	wa, _, _ := env.join(c, a)
	wb, _, _ := env.join(c, b)
	wa.write(1, "x") // both rooms have looked at the owner's storage
	wb.write(1, "y")
	wa.write(2, strings.Repeat("a", 600))
	wb.send(updateFrame(2, strings.Repeat("b", 600)))
	wb.expectClose(closeStorageFull)
	if n, _ := storedUpdates(t, b); n != 1 {
		t.Fatalf("room B stored %d updates, want 1", n)
	}
}

// Writes in several rooms at the same moment cannot pass the limit together.
func TestStorageLimitConcurrentRooms(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	c, _ := env.registered()
	var writers []*wsClient
	for i := range 5 {
		id := c.createDoc(fmt.Sprint("Doc ", i))["id"].(string)
		w, _, _ := env.join(c, id)
		w.write(1, "x")
		writers = append(writers, w)
	}
	for _, w := range writers {
		w.send(updateFrame(2, strings.Repeat("z", 300)))
	}
	stored := 0
	for _, w := range writers {
		if ackedOrFull(w) {
			stored++
		}
	}
	// 5 bytes are already stored, so 3 updates of 300 fit and a fourth does not.
	if stored != 3 {
		t.Fatalf("%d updates of 300 bytes stored, want 3", stored)
	}
}

// ackedOrFull reads the answer to an update: true for its ACK, false when the
// connection closes because the owner's storage is full.
func ackedOrFull(w *wsClient) bool {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
	defer cancel()
	_, f, err := w.conn.Read(ctx)
	if err == nil {
		if f[0] != msgAck {
			w.t.Fatalf("want ACK, got %x", f)
		}
		return true
	}
	if got := websocket.CloseStatus(err); got != closeStorageFull {
		w.t.Fatalf("closed with %d (%v), want %d", got, err, closeStorageFull)
	}
	return false
}

// A transfer the new owner has room for by count but not by bytes is refused,
// and nothing about the document changes (#68).
func TestTransferRespectsNewOwnersStorage(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	s := env.sharedDoc()
	w, _, _ := env.join(s.owner, s.id)
	w.write(1, strings.Repeat("a", 600))
	own := s.editor.createDoc("Their own")["id"].(string)
	e, _, _ := env.join(s.editor, own)
	e.write(1, strings.Repeat("b", 500))

	name := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	expectLimit(t, s.owner.do("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": name}), "new owner has no room")
	if r := s.owner.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != roleOwner {
		t.Fatalf("after the refusal the owner's role is %v", r.Body["role"])
	}
	if r := s.editor.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != roleEditor {
		t.Fatalf("after the refusal the editor's role is %v", r.Body["role"])
	}
	if got := membersOf(t, s.owner, s.id); !strings.Contains(got, name+":editor") {
		t.Fatalf("members after the refusal: %s", got)
	}
}

// storeSnapshot makes c's new, empty document docID hold state as its
// snapshot through the real compaction flow (the hub needs compactAfter = 1).
// One update of 1 byte follows the snapshot.
func storeSnapshot(t *testing.T, env *testEnv, c *client, docID, state string) {
	t.Helper()
	w, _, _ := env.join(c, docID)
	w.write(1, "a")
	w.write(2, "b")
	w.expectCompactRequest(2)
	w.send(compactFrame(2, state))
	w.write(3, "c") // the room handles it after the COMPACT
	if d := loadStored(t, docID); d.snapshot != state || d.rows != "3:c " {
		t.Fatalf("snapshot not stored: seq %d, rows %q", d.snapshotSeq, d.rows)
	}
}

// refusedForStorage reports a REST write that was not refused for storage.
func refusedForStorage(t *testing.T, what string, r response) {
	t.Helper()
	if msg, _ := r.Body["error"].(string); r.Code != http.StatusUnprocessableEntity || !strings.Contains(msg, "storage") {
		t.Errorf("%s = %d %s, want 422 for storage", what, r.Code, r.Raw)
	}
}

// Bytes stored in a snapshot count toward the owner's limit for REST writes
// and live updates alike (#67).
func TestStorageLimitCountsSnapshots(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	env.srv.hub.compactAfter = 1
	c, _ := env.registered()
	a := c.createDoc("A")["id"].(string)
	storeSnapshot(t, env, c, a, strings.Repeat("s", 900)) // 901 bytes stored
	b := c.createDoc("B")["id"].(string)

	w, _, _ := env.join(c, b)
	w.send(updateFrame(1, strings.Repeat("u", 100)))
	if ackedOrFull(w) {
		t.Errorf("a live update of 100 bytes was stored next to a 900-byte snapshot")
	}
	if n, _ := storedUpdates(t, b); n != 0 {
		t.Errorf("room B stored %d updates, want 0", n)
	}
	refusedForStorage(t, "version of 100 bytes", c.do("POST", "/api/documents/"+b+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 100))}))
	refusedForStorage(t, "copy of the 901-byte document", c.do("POST", "/api/documents/"+a+"/duplicate", nil))

	w, _, _ = env.join(c, b)
	w.write(1, strings.Repeat("u", 99)) // exactly full
}

// Bytes stored in saved versions count toward the owner's limit for REST
// writes and live updates alike (#67).
func TestStorageLimitCountsVersions(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	c, _ := env.registered()
	a := c.createDoc("A")["id"].(string)
	c.saveVersion(a, "Big", strings.Repeat("v", 900))
	b := c.createDoc("B")["id"].(string)

	w, _, _ := env.join(c, b)
	w.send(updateFrame(1, strings.Repeat("u", 101)))
	if ackedOrFull(w) {
		t.Errorf("a live update of 101 bytes was stored next to a 900-byte version")
	}
	if n, _ := storedUpdates(t, b); n != 0 {
		t.Errorf("room B stored %d updates, want 0", n)
	}
	refusedForStorage(t, "version of 101 bytes", c.do("POST", "/api/documents/"+b+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 101))}))

	w, _, _ = env.join(c, b)
	w.write(1, strings.Repeat("u", 100)) // exactly full
}

// Snapshots and versions of another owner's documents do not count toward
// this owner's limit, on either write path (#67).
func TestStorageLimitIgnoresOtherOwners(t *testing.T) {
	t.Parallel()
	// The other owner's bytes are stored through a server with the default
	// limit, so that a query counting every owner cannot stop this setup.
	setup := newTestEnv(t)
	setup.srv.hub.compactAfter = 1
	other, _ := setup.registered()
	x := other.createDoc("Theirs")["id"].(string)
	storeSnapshot(t, setup, other, x, strings.Repeat("s", 450))
	other.saveVersion(x, "Theirs", strings.Repeat("v", 450)) // 901 bytes stored

	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000

	rest, _ := env.registered()
	d := rest.createDoc("Mine")["id"].(string)
	if r := rest.do("POST", "/api/documents/"+d+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 600))}); r.Code != http.StatusCreated {
		t.Errorf("version of 600 bytes = %d %s, want 201", r.Code, r.Raw)
	}

	live, _ := env.registered()
	e := live.createDoc("Mine")["id"].(string)
	w, _, _ := env.join(live, e)
	w.send(updateFrame(1, strings.Repeat("u", 600)))
	if !ackedOrFull(w) {
		t.Errorf("a live update of 600 bytes was refused for another owner's storage")
	}
}

// A version saved while the document changes owner is checked against the
// owner who ends up storing it (#33): the save waits for the transfer.
func TestVersionSaveDuringTransfer(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	owner, _ := env.registered()
	next, nu := env.registered()
	id := owner.createDoc("Shared")["id"].(string)
	addMember(t, id, nu.ID, roleEditor)
	next.saveVersion(next.createDoc("Their own")["id"].(string), "Big", strings.Repeat("n", 600))

	// A transfer to next is in progress.
	tx, pid := holdTransfer(t, id)
	saved := make(chan response, 1)
	go func() {
		saved <- next.do("POST", "/api/documents/"+id+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 500))})
	}()
	waitUntilBlockedBy(t, pid)
	commitTransfer(t, tx, id, nu.ID)
	// next stores 600 bytes already; 500 more do not fit.
	expectLimit(t, <-saved, "storage")
}

// waitUntilBlockedBy waits until some query waits for a lock that the
// database session pid holds.
func waitUntilBlockedBy(t *testing.T, pid int32) {
	t.Helper()
	waitUntilBlockedOr(t, pid, nil)
}

// waitUntilBlockedOr is waitUntilBlockedBy, but returns early with true and
// the response when one arrives on early first. It polls on a connection of
// its own, so it never waits for the shared pool.
func waitUntilBlockedOr(t *testing.T, pid int32, early <-chan response) (response, bool) {
	t.Helper()
	conn := ownConn(t)
	deadline := time.Now().Add(wsTimeout)
	for time.Now().Before(deadline) {
		var n int
		err := conn.QueryRow(context.Background(),
			"SELECT count(*) FROM pg_stat_activity WHERE $1::int = ANY(pg_blocking_pids(pid))", pid).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return response{}, false
		}
		select {
		case r := <-early:
			return r, true
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("nothing waited for session %d", pid)
	return response{}, false
}

// holdTransfer begins a transaction that holds document id's row lock, as
// transfer does, and returns it with its database session's pid. It runs on
// a connection of its own: tests that hold locks in parallel must not take
// the shared pool's connections from the server they wait for.
func holdTransfer(t *testing.T, id string) (pgx.Tx, int32) {
	t.Helper()
	tx, pid := beginOwn(t)
	if _, err := tx.Exec(context.Background(), "SELECT 1 FROM documents WHERE id = $1::uuid FOR UPDATE", id); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// holdUpdate begins a transaction that writes a live update of data to
// document id exactly as storeUpdate writes one, and leaves it uncommitted.
// Like storeUpdate it takes no FOR UPDATE: its UPDATE of non-key columns
// holds the row only FOR NO KEY UPDATE, the lock a real update (and a
// COMPACT) holds while it is in progress.
func holdUpdate(t *testing.T, id string, data []byte) (pgx.Tx, int32) {
	t.Helper()
	tx, pid := beginOwn(t)
	ctx := context.Background()
	var seq int64
	if err := tx.QueryRow(ctx,
		"UPDATE documents SET last_seq = last_seq + 1, updated_at = now() WHERE id = $1::uuid AND trashed_at IS NULL RETURNING last_seq",
		id).Scan(&seq); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, $2, $3)", id, seq, data); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// beginOwn begins a transaction on a connection of its own (see
// holdTransfer), rolled back when the test ends, and returns it with its
// database session's pid.
func beginOwn(t *testing.T) (pgx.Tx, int32) {
	t.Helper()
	conn := ownConn(t)
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback(ctx) }) //nolint:errcheck // a no-op after Commit
	var pid int32
	if err := tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return tx, pid
}

// ownConn opens a connection to the test database, outside the shared pool,
// that is closed when the test ends.
func ownConn(t *testing.T) *pgx.Conn {
	t.Helper()
	testDB(t) // skips or fails without a database; applies the schema
	conn, err := pgx.Connect(context.Background(), os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) }) //nolint:errcheck // test teardown
	return conn
}

// commitTransfer moves document id to owner to in tx and commits.
func commitTransfer(t *testing.T, tx pgx.Tx, id string, to int64) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, "UPDATE documents SET owner_id = $2 WHERE id = $1::uuid", id, to); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// editorWith600 returns a document owned by a new user, with another new
// user as its editor who stores 600 bytes elsewhere.
func editorWith600(env *testEnv) (s sharedDoc, editor *client, eu userJSON) {
	env.t.Helper()
	s.owner, s.ownerUser = env.registered()
	editor, eu = env.registered()
	s.id = s.owner.createDoc("Shared")["id"].(string)
	addMember(env.t, s.id, eu.ID, roleEditor)
	editor.saveVersion(editor.createDoc("Their own")["id"].(string), "Big", strings.Repeat("n", 600))
	return s, editor, eu
}

// storedFor is what userID stores in all, as the limit counts it.
func storedFor(t *testing.T, userID int64) int64 {
	t.Helper()
	var documents int
	var bytes int64
	if err := testDB(t).QueryRow(context.Background(), usageSQL, userID).Scan(&documents, &bytes); err != nil {
		t.Fatal(err)
	}
	return bytes
}

// A live update that waits behind a transfer is checked against the new
// owner (#91): storeUpdate retries when the owner its UPDATE returns is not
// the one it locked, and the new owner has no room.
func TestUpdateDuringTransfer(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	s, next, nu := editorWith600(env)
	w, _, _ := env.join(next, s.id)

	tx, pid := holdTransfer(t, s.id)
	w.send(updateFrame(1, strings.Repeat("u", 500)))
	waitUntilBlockedBy(t, pid)
	commitTransfer(t, tx, s.id, nu.ID)

	if ackedOrFull(w) {
		t.Errorf("an update of 500 bytes was stored for a new owner who stores 600 of 1000")
	}
	if n, _ := storedUpdates(t, s.id); n != 0 {
		t.Errorf("%d updates stored, want 0", n)
	}
	if got := storedFor(t, nu.ID); got != 600 {
		t.Errorf("the new owner stores %d bytes, want 600", got)
	}
}

// A live update that waits behind a transfer to a new owner with room is
// stored for the new owner (#145): storeUpdate retries against the new
// owner's storage rather than refusing every update an owner change meets.
func TestUpdateDuringTransferToOwnerWithRoom(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	owner, _ := env.registered()
	next, nu := env.registered() // stores nothing
	id := owner.createDoc("Shared")["id"].(string)
	addMember(t, id, nu.ID, roleEditor)
	w, _, _ := env.join(next, id)

	tx, pid := holdTransfer(t, id)
	w.send(updateFrame(1, strings.Repeat("u", 500)))
	waitUntilBlockedBy(t, pid)
	commitTransfer(t, tx, id, nu.ID)

	if !ackedOrFull(w) {
		t.Fatalf("an update of 500 bytes was refused although the new owner stores 0 of 1000")
	}
	if n, seq := storedUpdates(t, id); n != 1 || seq != 1 {
		t.Errorf("%d updates stored up to seq %d, want 1 at seq 1", n, seq)
	}
	if got := storedFor(t, nu.ID); got != 500 {
		t.Errorf("the new owner stores %d bytes, want 500", got)
	}
}

// A COMPACT that waits behind a transfer stores nothing (#91): it writes only
// while the document has the owner whose storage it checked, and its
// snapshot does not fit the new owner.
func TestCompactDuringTransfer(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	env.srv.hub.compactAfter = 1
	s, next, nu := editorWith600(env)
	w, _, _ := env.join(next, s.id)
	w.write(1, "a")
	w.write(2, "b")
	w.expectCompactRequest(2)

	tx, pid := holdTransfer(t, s.id)
	w.send(compactFrame(2, strings.Repeat("s", 500)))
	waitUntilBlockedBy(t, pid)
	commitTransfer(t, tx, s.id, nu.ID)
	w.send(updateFrame(3, "c")) // the room handles it after the COMPACT
	if !ackedOrFull(w) {
		t.Errorf("an update of 1 byte after the COMPACT was refused: the new owner is full")
	}

	if d := loadStored(t, s.id); d.snapshotSeq != 0 || d.snapshot != "" || d.rows != "1:a 2:b 3:c " {
		t.Errorf("after the COMPACT: snapshot of %d bytes at seq %d, rows %q; want none and all rows", len(d.snapshot), d.snapshotSeq, d.rows)
	}
	if got := storedFor(t, nu.ID); got > 1000 {
		t.Errorf("the new owner stores %d of 1000 bytes", got)
	}
}

// A copy waits for an update in progress to its source before it measures
// the source (#91), so it cannot copy rows that commit after its size check
// and pass the caller's limit. (Without the FOR SHARE lock, or with one weaker
// than an update's FOR NO KEY UPDATE, the copy does not wait; the size check
// and the INSERT ... SELECT then see different rows whenever an update
// commits between them.)
func TestCopyWhileSourceGrows(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	s, caller, cu := editorWith600(env)

	// An update of 500 bytes to the source is in progress, written as
	// storeUpdate writes one: it holds the source's row FOR NO KEY UPDATE
	// only, so a copy lock weaker than FOR SHARE (FOR KEY SHARE) would not
	// wait for it (#144).
	tx, pid := holdUpdate(t, s.id, []byte(strings.Repeat("u", 500)))
	ctx := context.Background()
	copied := make(chan response, 1)
	go func() { copied <- caller.do("POST", "/api/documents/"+s.id+"/duplicate", nil) }()
	if r, done := waitUntilBlockedOr(t, pid, copied); done {
		t.Fatalf("the copy did not wait for the update in progress: %d %s", r.Code, r.Raw)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	refusedForStorage(t, "copy of a source that grew to 500 bytes", <-copied)
	if got := storedFor(t, cu.ID); got != 600 {
		t.Errorf("the caller stores %d of 1000 bytes, want 600", got)
	}
}

// A COMPACT replaces only the snapshot and the rows up to its seq, so its
// growth is counted against those alone: rows written after the request do
// not make room for a larger state (#33).
func TestStorageLimitCompactionAfterNewRows(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	env.srv.hub.compactAfter = 1
	s := env.sharedDoc()
	w, _, _ := env.join(s.owner, s.id)
	w.write(1, "one")
	w.write(2, "two")
	w.expectCompactRequest(2)
	w.write(3, strings.Repeat("3", 500)) // after the request: stays in the log
	// 506 bytes are stored. Replacing the 6 bytes up to seq 2 with 600 would
	// store 1100.
	w.send(compactFrame(2, strings.Repeat("x", 600)))
	w.send(updateFrame(4, "z"))
	ackedOrFull(w) // the room has handled the COMPACT
	if d := loadStored(t, s.id); d.snapshotSeq != 0 {
		t.Fatalf("a snapshot that passes the limit was stored: snapshot_seq %d, %d bytes", d.snapshotSeq, len(d.snapshot))
	}
}

// #207: a user is a member of at most MembershipsPerUser documents, however
// they would become one (share, approved request, transfer); a role change
// at the limit still passes, and leaving a document makes room.
func TestMembershipLimit(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.MembershipsPerUser = 2
	owner, ou := env.registered()
	member, mu := env.registered()
	var ids []string
	for _, title := range []string{"A", "B", "C"} {
		ids = append(ids, owner.createDoc(title)["id"].(string))
	}
	share := func(id, role string) response {
		return owner.do("PUT", "/api/documents/"+id+"/members/"+mu.Username, map[string]string{"role": role})
	}
	for _, id := range ids[:2] {
		if r := share(id, "viewer"); r.Code != 200 {
			t.Fatalf("share = %d %s", r.Code, r.Raw)
		}
	}
	expectLimit(t, share(ids[2], "viewer"), "already a member of 2 documents")
	if r := share(ids[0], "editor"); r.Code != 200 || r.Body["role"] != "editor" {
		t.Fatalf("role change at the limit = %d %s", r.Code, r.Raw)
	}

	// An approval past the limit fails and leaves the request pending.
	requests := "/api/documents/" + ids[2] + "/access-requests"
	member.expect("POST", requests, nil, 202)
	expectLimit(t, owner.do("POST", requests+"/"+mu.Username+"/approve", map[string]string{"role": "viewer"}), "already a member of 2 documents")
	if r := owner.do("GET", requests, nil); len(r.Body["requests"].([]any)) != 1 {
		t.Fatalf("request after a refused approval: %s", r.Raw)
	}
	member.expect("DELETE", "/api/documents/"+ids[1]+"/members/"+mu.Username, nil, 204)
	owner.expect("POST", requests+"/"+mu.Username+"/approve", map[string]string{"role": "viewer"}, 200)

	// A transfer keeps the old owner as an editor, so it must fit their limit.
	own := member.createDoc("Mine")["id"].(string)
	member.expect("PUT", "/api/documents/"+own+"/members/"+ou.Username, map[string]string{"role": "editor"}, 200)
	transfer := map[string]string{"username": ou.Username}
	expectLimit(t, member.do("POST", "/api/documents/"+own+"/transfer", transfer), "you are already a member of 2 documents")
	if r := member.do("GET", "/api/documents/"+own, nil); r.Body["role"] != "owner" {
		t.Fatalf("refused transfer changed the owner: %s", r.Raw)
	}
	member.expect("DELETE", "/api/documents/"+ids[0]+"/members/"+mu.Username, nil, 204)
	member.expectBody("POST", "/api/documents/"+own+"/transfer", transfer, 200, map[string]any{"owner": ou.Username})
}
