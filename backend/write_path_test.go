package main

import (
	"context"
	"encoding/binary"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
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
		w.send(compactFrame(compactAt, strings.Repeat("s", rng.IntN(400))))
	}
	write(uint32(n + 1))
}

// After a random mix of everything that changes what an owner stores, every
// user's counters equal a full recount.
func TestUsageCountersMatchARecount(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.hub.compactAfter = 3
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	rng := rand.New(rand.NewPCG(seed, 180))
	db := testDB(t)
	ctx := context.Background()
	var users []usageUser
	var ids []int64
	for range 3 {
		c, u := env.registered()
		users = append(users, usageUser{c, u})
		ids = append(ids, u.ID)
		c.createDoc("First")
	}
	byID := func(id int64) usageUser {
		for _, u := range users {
			if u.u.ID == id {
				return u
			}
		}
		t.Fatalf("no user %d", id)
		return usageUser{}
	}
	// pick returns a random document of the users: id, owner, trashed.
	pick := func() (string, usageUser, bool, bool) {
		var id string
		var owner int64
		var trashed bool
		err := db.QueryRow(ctx, `SELECT id::text, owner_id, trashed_at IS NOT NULL FROM documents
			WHERE owner_id = ANY($1) ORDER BY id OFFSET $2 LIMIT 1`, ids, rng.IntN(8)).Scan(&id, &owner, &trashed)
		if err != nil {
			return "", usageUser{}, false, false // fewer documents than the offset
		}
		return id, byID(owner), trashed, true
	}
	ops := []string{"create", "write", "write", "version", "delete version", "trash", "restore", "delete", "purge", "transfer", "duplicate"}
	for step := range 60 {
		op := ops[rng.IntN(len(ops))]
		u := users[rng.IntN(len(users))]
		id, owner, trashed, found := pick()
		switch {
		case op == "create":
			u.c.createDoc("Doc")
		case !found:
			continue
		case op == "write" && !trashed:
			// An editor writes, so the bytes count for the owner.
			if u.u.ID != owner.u.ID {
				owner.c.expect("PUT", "/api/documents/"+id+"/members/"+u.u.Username, map[string]string{"role": roleEditor}, http.StatusOK)
			}
			writeAndCompact(env, rng, u.c, id, 1+rng.IntN(5))
		case op == "version" && !trashed:
			owner.c.saveVersion(id, "v", strings.Repeat("v", rng.IntN(500)))
		case op == "delete version":
			var v int64
			if db.QueryRow(ctx, "SELECT id FROM doc_versions WHERE doc_id = $1::uuid LIMIT 1", id).Scan(&v) == nil && !trashed {
				owner.c.expect("DELETE", "/api/documents/"+id+"/versions/"+strconv.FormatInt(v, 10), nil, http.StatusNoContent)
			}
		case op == "trash" && !trashed:
			owner.c.expect("DELETE", "/api/documents/"+id, nil, http.StatusNoContent)
		case op == "restore" && trashed:
			owner.c.expect("POST", "/api/documents/"+id+"/restore", nil, http.StatusOK)
		case op == "delete":
			owner.c.expect("DELETE", "/api/documents/"+id+"?permanent=1", nil, http.StatusNoContent)
		case op == "purge" && trashed:
			if _, err := db.Exec(ctx, "UPDATE documents SET trashed_at = now() - interval '31 days' WHERE id = $1::uuid", id); err != nil {
				t.Fatal(err)
			}
			if _, err := purgeTrash(ctx, db); err != nil {
				t.Fatal(err)
			}
		case op == "transfer" && !trashed && u.u.ID != owner.u.ID:
			owner.c.expect("PUT", "/api/documents/"+id+"/members/"+u.u.Username, map[string]string{"role": roleEditor}, http.StatusOK)
			owner.c.expect("POST", "/api/documents/"+id+"/transfer", map[string]string{"username": u.u.Username}, http.StatusOK)
		case op == "duplicate" && !trashed:
			owner.c.expect("POST", "/api/documents/"+id+"/duplicate", nil, http.StatusCreated)
		default:
			continue
		}
		checkUsageCounters(t, "step "+strconv.Itoa(step)+" "+op, users)
	}
}
