package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Tests for the live write path (#180): per-owner usage counters kept by
// triggers, and the writer's role re-checked inside the write.

// A write by a user whose editing role was removed after they joined is
// refused with 4403 and not stored, even when this server was never told of
// the change (it was made on another server, or straight in the database).
func TestSyncWriteAfterRoleRemovedIsRefused(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	owner, _ := env.registered()
	editor, eu := env.registered()
	id := owner.createDoc("Shared")["id"].(string)
	addMember(t, id, eu.ID, roleEditor)
	w, _, _ := env.join(editor, id)
	w.write(1, "kept")

	if _, err := testDB(t).Exec(context.Background(),
		"DELETE FROM doc_members WHERE doc_id = $1::uuid AND user_id = $2", id, eu.ID); err != nil {
		t.Fatal(err)
	}
	w.send(updateFrame(2, "refused"))
	w.expectClose(closeForbidden)
	if n, seq := storedUpdates(t, id); n != 1 || seq != 1 {
		t.Errorf("%d updates stored up to seq %d, want 1 at seq 1", n, seq)
	}
}

// The same for a link editor whose link access was lowered to viewer.
func TestSyncWriteAfterLinkRoleLoweredIsRefused(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	owner, _ := env.registered()
	visitor, _ := env.registered()
	id := owner.createDoc("Open")["id"].(string)
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, "UPDATE documents SET link_role = 'editor' WHERE id = $1::uuid", id); err != nil {
		t.Fatal(err)
	}
	w, _, _ := env.join(visitor, id)
	w.write(1, "kept")
	if _, err := db.Exec(ctx, "UPDATE documents SET link_role = 'viewer' WHERE id = $1::uuid", id); err != nil {
		t.Fatal(err)
	}
	w.send(updateFrame(2, "refused"))
	w.expectClose(closeForbidden)
	if n, seq := storedUpdates(t, id); n != 1 || seq != 1 {
		t.Errorf("%d updates stored up to seq %d, want 1 at seq 1", n, seq)
	}
}

// usageUser is one account of the random mix below.
type usageUser struct {
	c *client
	u userJSON
}

// checkUsageCounters compares each user's counters with a full recount
// (usageSQL, the query the counters replace).
func checkUsageCounters(t *testing.T, step string, users []usageUser) {
	t.Helper()
	db := testDB(t)
	for _, u := range users {
		var docs, wantDocs int
		var bytes, wantBytes int64
		if err := db.QueryRow(context.Background(),
			"SELECT docs_count, stored_bytes FROM user_usage WHERE user_id = $1", u.u.ID).Scan(&docs, &bytes); err != nil {
			t.Fatalf("%s: counters of %s: %v", step, u.u.Username, err)
		}
		if err := db.QueryRow(context.Background(), usageSQL, u.u.ID).Scan(&wantDocs, &wantBytes); err != nil {
			t.Fatal(err)
		}
		if docs != wantDocs || bytes != wantBytes {
			t.Fatalf("%s: %s has counters %d documents, %d bytes; a recount gives %d, %d",
				step, u.u.Username, docs, bytes, wantDocs, wantBytes)
		}
	}
}

// writeAndCompact joins document id as c, writes n updates of random size
// and answers the last COMPACT_REQUEST it gets with a random state, then
// writes once more so the room has handled the COMPACT before it returns.
func writeAndCompact(env *testEnv, rng *rand.Rand, c *client, id string, n int) {
	env.t.Helper()
	w, _, _ := env.join(c, id)
	defer w.conn.CloseNow() //nolint:errcheck // done with this connection
	var compactAt uint64
	write := func(msgID uint32) {
		w.send(updateFrame(msgID, strings.Repeat("u", 1+rng.IntN(300))))
		for {
			f := w.read()
			switch {
			case f[0] == msgCompactRequest:
				compactAt = binary.BigEndian.Uint64(f[1:9])
			case f[0] == msgAck && binary.BigEndian.Uint32(f[1:5]) == msgID:
				return
			default:
				env.t.Fatalf("unexpected frame %x", f)
			}
		}
	}
	for i := range n {
		write(uint32(i + 1))
	}
	if compactAt > 0 && rng.IntN(2) == 0 {
		w.send(compactFrame(compactAt, strings.Repeat("s", 1+rng.IntN(400))))
	}
	write(uint32(n + 1))
}

// usageMix runs random operations on the documents of a few users.
type usageMix struct {
	env   *testEnv
	rng   *rand.Rand
	users []usageUser
	ids   []int64
}

// mixDoc is a random document of the mix's users.
type mixDoc struct {
	id      string
	owner   usageUser
	trashed bool
}

// pick returns a random document of the users, false when they have none.
func (m *usageMix) pick() (mixDoc, bool) {
	var d mixDoc
	var owner int64
	err := testDB(m.env.t).QueryRow(context.Background(), `SELECT id::text, owner_id, trashed_at IS NOT NULL FROM documents
		WHERE owner_id = ANY($1) ORDER BY id
		OFFSET $2 % GREATEST((SELECT count(*) FROM documents WHERE owner_id = ANY($1)), 1) LIMIT 1`,
		m.ids, m.rng.IntN(1000)).Scan(&d.id, &owner, &d.trashed)
	if err != nil {
		return d, false
	}
	for _, u := range m.users {
		if u.u.ID == owner {
			d.owner = u
		}
	}
	return d, true
}

// share makes u an editor of d unless u owns it.
func (m *usageMix) share(d mixDoc, u usageUser) {
	if u.u.ID != d.owner.u.ID {
		d.owner.c.expect("PUT", "/api/documents/"+d.id+"/members/"+u.u.Username, map[string]string{"role": roleEditor}, http.StatusOK)
	}
}

// ops are the operations of the mix; each returns false when it does not
// apply to d.
func (m *usageMix) ops() map[string]func(d mixDoc, u usageUser) bool {
	t := m.env.t
	ctx := context.Background()
	db := testDB(t)
	return map[string]func(d mixDoc, u usageUser) bool{
		"write": func(d mixDoc, u usageUser) bool { // by an editor: the bytes count for the owner
			if d.trashed {
				return false
			}
			m.share(d, u)
			writeAndCompact(m.env, m.rng, u.c, d.id, 1+m.rng.IntN(5))
			return true
		},
		"version": func(d mixDoc, _ usageUser) bool {
			if !d.trashed {
				d.owner.c.saveVersion(d.id, "v", strings.Repeat("v", 1+m.rng.IntN(500)))
			}
			return !d.trashed
		},
		"delete version": func(d mixDoc, _ usageUser) bool {
			var v int64
			if d.trashed || db.QueryRow(ctx, "SELECT id FROM doc_versions WHERE doc_id = $1::uuid LIMIT 1", d.id).Scan(&v) != nil {
				return false
			}
			d.owner.c.expect("DELETE", "/api/documents/"+d.id+"/versions/"+strconv.FormatInt(v, 10), nil, http.StatusNoContent)
			return true
		},
		"trash": func(d mixDoc, _ usageUser) bool {
			if !d.trashed {
				d.owner.c.expect("DELETE", "/api/documents/"+d.id, nil, http.StatusNoContent)
			}
			return !d.trashed
		},
		"restore": func(d mixDoc, _ usageUser) bool {
			if d.trashed {
				d.owner.c.expect("POST", "/api/documents/"+d.id+"/restore", nil, http.StatusOK)
			}
			return d.trashed
		},
		"delete": func(d mixDoc, _ usageUser) bool {
			d.owner.c.expect("DELETE", "/api/documents/"+d.id+"?permanent=1", nil, http.StatusNoContent)
			return true
		},
		"purge": func(d mixDoc, _ usageUser) bool {
			if !d.trashed {
				d.owner.c.expect("DELETE", "/api/documents/"+d.id, nil, http.StatusNoContent)
			}
			if _, err := db.Exec(ctx, "UPDATE documents SET trashed_at = now() - interval '31 days' WHERE id = $1::uuid", d.id); err != nil {
				t.Fatal(err)
			}
			if _, err := purgeTrash(ctx, db); err != nil {
				t.Fatal(err)
			}
			return true
		},
		"transfer": func(d mixDoc, u usageUser) bool {
			if d.trashed || u.u.ID == d.owner.u.ID {
				return false
			}
			m.share(d, u)
			d.owner.c.expect("POST", "/api/documents/"+d.id+"/transfer", map[string]string{"username": u.u.Username}, http.StatusOK)
			return true
		},
		"duplicate": func(d mixDoc, _ usageUser) bool {
			if !d.trashed {
				d.owner.c.expect("POST", "/api/documents/"+d.id+"/duplicate", nil, http.StatusCreated)
			}
			return !d.trashed
		},
	}
}

// After a random mix of everything that changes what an owner stores, every
// user's counters equal a full recount.
func TestUsageCountersMatchARecount(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.hub.compactAfter = 3
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	m := &usageMix{env: env, rng: rand.New(rand.NewPCG(seed, 180))}
	for range 3 {
		c, u := env.registered()
		m.users = append(m.users, usageUser{c, u})
		m.ids = append(m.ids, u.ID)
		c.createDoc("First")
	}
	ops := m.ops()
	names := []string{"create", "write", "write", "version", "delete version", "trash", "restore", "delete", "purge", "transfer", "duplicate"}
	done := map[string]int{}
	for step := range 100 {
		op := names[m.rng.IntN(len(names))]
		u := m.users[m.rng.IntN(len(m.users))]
		if op == "create" {
			u.c.createDoc("Doc")
		} else if d, ok := m.pick(); !ok || !ops[op](d, u) {
			continue
		}
		checkUsageCounters(t, "step "+strconv.Itoa(step)+" "+op, m.users)
		done[op]++
	}
	t.Logf("operations checked: %v", done)
}

// The schema backfills missing counters once: a user without a user_usage
// row and documents whose version_bytes is still NULL, as before #180.
// Not parallel: it drops NOT NULL for a moment, which the schema contract
// test would see.
func TestUsageCountersBackfill(t *testing.T) {
	env := newTestEnv(t)
	c, u := env.registered()
	id := c.createDoc("Backfilled")["id"].(string)
	c.saveVersion(id, "v", "seven b")
	w, _, _ := env.join(c, id)
	w.write(1, "four")
	db := testDB(t)
	ctx := context.Background()
	for _, q := range []string{
		"ALTER TABLE documents ALTER COLUMN version_bytes DROP NOT NULL",
		"UPDATE documents SET version_bytes = NULL WHERE id = '" + id + "'",
		"DELETE FROM user_usage WHERE user_id = " + strconv.FormatInt(u.ID, 10),
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for run := range 2 {
		if err := applySchema(ctx, db); err != nil {
			t.Fatal(err)
		}
		var versionBytes int64
		if err := db.QueryRow(ctx, "SELECT version_bytes FROM documents WHERE id = $1::uuid", id).Scan(&versionBytes); err != nil || versionBytes != 7 {
			t.Fatalf("run %d: version_bytes = %d (%v), want 7", run, versionBytes, err)
		}
		checkUsageCounters(t, "backfill run "+strconv.Itoa(run), []usageUser{{c, u}})
	}
}

// writeN writes n updates to w and returns the first problem, if any. Safe in
// a goroutine: it never fails the test itself.
func writeN(w *wsClient, n int) error {
	for i := range n {
		msgID := uint32(i + 1)
		ctx, cancel := context.WithTimeout(context.Background(), wsTimeout)
		err := w.conn.Write(ctx, websocket.MessageBinary, updateFrame(msgID, strings.Repeat("w", 1+i%50)))
		if err == nil {
			var f []byte
			_, f, err = w.conn.Read(ctx)
			if err == nil && (f[0] != msgAck || binary.BigEndian.Uint32(f[1:5]) != msgID) {
				err = fmt.Errorf("frame %x instead of ACK %d", f, msgID)
			}
		}
		cancel()
		if err != nil {
			return fmt.Errorf("write %d: %w", i+1, err)
		}
	}
	return nil
}

// moveBackAndForth transfers document x n times between a and b, starting
// with a as the owner.
func moveBackAndForth(a, b *client, au, bu userJSON, x string, n int) error {
	from, to := a, bu.Username
	for i := range n {
		if r := from.do("POST", "/api/documents/"+x+"/transfer", map[string]string{"username": to}); r.Code != http.StatusOK {
			return fmt.Errorf("transfer %d: %d %s", i, r.Code, r.Raw)
		}
		if from == a {
			from, to = b, au.Username
		} else {
			from, to = a, bu.Username
		}
	}
	return nil
}

// versionsComeAndGo saves and deletes a version of document id n times.
func versionsComeAndGo(c *client, id string, n int) error {
	for i := range n {
		r := c.do("POST", "/api/documents/"+id+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 100))})
		if r.Code != http.StatusCreated {
			return fmt.Errorf("save version %d: %d %s", i, r.Code, r.Raw)
		}
		if r := c.do("DELETE", fmt.Sprintf("/api/documents/%s/versions/%v", id, r.Body["id"]), nil); r.Code != http.StatusNoContent {
			return fmt.Errorf("delete version %d: %d %s", i, r.Code, r.Raw)
		}
	}
	return nil
}

// purgeRepeatedly n times gives each client a document trashed long ago and
// purges the trash.
func purgeRepeatedly(db *pgxpool.Pool, clients []*client, n int) error {
	ctx := context.Background()
	for i := range n {
		for _, c := range clients {
			r := c.do("POST", "/api/documents", map[string]string{"title": "Purged"})
			if r.Code != http.StatusCreated {
				return fmt.Errorf("create %d: %d %s", i, r.Code, r.Raw)
			}
			if _, err := db.Exec(ctx, "UPDATE documents SET trashed_at = now() - interval '31 days' WHERE id = $1::uuid", r.Body["id"]); err != nil {
				return err
			}
		}
		if _, err := purgeTrash(ctx, db); err != nil {
			return fmt.Errorf("purge %d: %w", i, err)
		}
	}
	return nil
}

// Live writes to several documents of two owners, while one document moves
// between them, versions come and go and the trash is purged, all succeed
// (no deadlock between a write that holds the owner's lock and a change that
// holds a document's row) and leave counters equal to a recount.
func TestUsageCountersUnderConcurrentChanges(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	a, au := env.registered()
	b, bu := env.registered()
	a1 := a.createDoc("A1")["id"].(string)
	a2 := a.createDoc("A2")["id"].(string)
	b1 := b.createDoc("B1")["id"].(string)
	x := a.createDoc("Moves")["id"].(string)
	a.expect("PUT", "/api/documents/"+x+"/members/"+bu.Username, map[string]string{"role": roleEditor}, http.StatusOK)
	writers := []*wsClient{}
	for _, j := range []struct {
		c  *client
		id string
	}{{a, a1}, {a, a2}, {b, b1}} {
		w, _, _ := env.join(j.c, j.id)
		writers = append(writers, w)
	}
	db := testDB(t)
	errs := make(chan error, 16)
	var wg sync.WaitGroup
	run := func(f func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := f(); err != nil {
				errs <- err
			}
		}()
	}
	for _, w := range writers {
		run(func() error { return writeN(w, 150) })
	}
	run(func() error { return moveBackAndForth(a, b, au, bu, x, 20) })
	run(func() error { return versionsComeAndGo(a, a1, 20) })
	run(func() error { return purgeRepeatedly(db, []*client{a, b}, 10) })
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	checkUsageCounters(t, "after the concurrent changes", []usageUser{{a, au}, {b, bu}})
}
