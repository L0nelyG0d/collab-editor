package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Regression tests for who the storage usage query (usageSQL) counts bytes
// for (#93). The rules come from plan.md: "200 MB per owner (snapshots,
// update log and versions). The trash counts until a document is deleted for
// good."

// A version counts for the document's owner, whoever saved it: an editor's
// version on the owner's document fills the owner's storage, on the live and
// the REST path, and not the editor's own (#93).
func TestStorageLimitCountsVersionsForTheOwner(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	s := env.sharedDoc()
	s.editor.saveVersion(s.id, "By the editor", strings.Repeat("v", 900))

	// The editor's own storage holds none of it.
	own := s.editor.createDoc("Their own")["id"].(string)
	e, _, _ := env.join(s.editor, own)
	e.send(updateFrame(1, strings.Repeat("e", 600)))
	if !ackedOrFull(e) {
		t.Errorf("a live update of 600 bytes in the editor's own document was refused for the version the editor saved on the owner's document")
	}

	// The owner's storage holds all of it.
	refusedForStorage(t, "editor's version of 101 bytes on the owner's document", s.editor.do("POST", "/api/documents/"+s.id+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 101))}))
	b := s.owner.createDoc("B")["id"].(string)
	w, _, _ := env.join(s.owner, b)
	w.send(updateFrame(1, strings.Repeat("u", 101)))
	if ackedOrFull(w) {
		t.Errorf("the owner's live update of 101 bytes was stored next to the editor's 900-byte version")
	}
	if n, _ := storedUpdates(t, b); n != 0 {
		t.Errorf("room B stored %d updates, want 0", n)
	}
	refusedForStorage(t, "owner's version of 101 bytes", s.owner.do("POST", "/api/documents/"+b+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", 101))}))

	w, _, _ = env.join(s.owner, b)
	w.write(1, strings.Repeat("u", 100)) // exactly full
}

// A trashed document's snapshot, update log and versions still count for its
// owner, on the live and the REST path, until it is deleted for good (#93).
func TestStorageLimitCountsTheTrash(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// store puts about 900 bytes into c's new document a, all in the
		// part under test, and returns the bytes a now stores.
		store func(t *testing.T, env *testEnv, c *client, a string) int
	}{
		{"snapshot", func(t *testing.T, env *testEnv, c *client, a string) int {
			env.srv.hub.compactAfter = 1
			storeSnapshot(t, env, c, a, strings.Repeat("s", 900))
			return 901 // the snapshot and one update of 1 byte
		}},
		{"update log", func(t *testing.T, env *testEnv, c *client, a string) int {
			w, _, _ := env.join(c, a)
			w.write(1, strings.Repeat("l", 900))
			return 900
		}},
		{"versions", func(t *testing.T, env *testEnv, c *client, a string) int {
			c.saveVersion(a, "Big", strings.Repeat("v", 900))
			return 900
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			env.srv.Limits.StoragePerUser = 1000
			c, _ := env.registered()
			a := c.createDoc("A")["id"].(string)
			free := 1000 - tt.store(t, env, c, a)
			c.expect("DELETE", "/api/documents/"+a, nil, 204) // to the trash
			b := c.createDoc("B")["id"].(string)

			w, _, _ := env.join(c, b)
			w.send(updateFrame(1, strings.Repeat("u", free+1)))
			if ackedOrFull(w) {
				t.Errorf("a live update of %d bytes was stored while the trash holds %d", free+1, 1000-free)
			}
			if n, _ := storedUpdates(t, b); n != 0 {
				t.Errorf("room B stored %d updates, want 0", n)
			}
			refusedForStorage(t, "version next to the trash", c.do("POST", "/api/documents/"+b+"/versions", map[string]string{"name": "v", "state": b64(strings.Repeat("v", free+1))}))

			w, _, _ = env.join(c, b)
			w.write(1, strings.Repeat("u", free)) // exactly full

			// Deleting for good makes room.
			c.expect("DELETE", "/api/documents/"+a+"?permanent=1", nil, 204)
			c.saveVersion(b, "After", strings.Repeat("v", 500))
		})
	}
}

// A shared document's snapshot, log and versions each contribute their bytes
// once, even when several rows join to the document or have equal sizes (#150).
func TestStorageUsageCountsEachByteOnce(t *testing.T) {
	t.Parallel()
	const storageLimit = 1000
	tests := []struct {
		name  string
		check func(t *testing.T, env *testEnv, s sharedDoc, used int)
	}{
		{"exact usage", func(t *testing.T, _ *testEnv, s sharedDoc, used int) {
			if got := storedFor(t, s.ownerUser.ID); got != int64(used) {
				t.Errorf("owner storage usage = %d bytes, want %d", got, used)
			}
		}},
		{"live limit", func(t *testing.T, env *testEnv, s sharedDoc, used int) {
			free := storageLimit - used
			target := s.owner.createDoc("Live target")["id"].(string)
			w, _, _ := env.join(s.owner, target)
			w.send(updateFrame(1, strings.Repeat("u", free+1)))
			w.expectClose(closeStorageFull)
			if n, _ := storedUpdates(t, target); n != 0 {
				t.Fatalf("over-limit write stored %d updates, want 0", n)
			}
			w, _, _ = env.join(s.owner, target)
			w.write(1, strings.Repeat("u", free))
		}},
		{"REST limit", func(t *testing.T, _ *testEnv, s sharedDoc, used int) {
			free := storageLimit - used
			target := s.owner.createDoc("REST target")["id"].(string)
			refusedForStorage(t, "version one byte over the owner's limit", s.owner.do("POST", "/api/documents/"+target+"/versions",
				map[string]string{"name": "Too large", "state": b64(strings.Repeat("v", free+1))}))
			s.owner.saveVersion(target, "Exactly full", strings.Repeat("v", free))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			env.srv.Limits.StoragePerUser = storageLimit
			s := env.sharedDoc()

			used := 0
			for i, state := range []string{strings.Repeat("a", 100), strings.Repeat("b", 100), strings.Repeat("c", 70)} {
				s.editor.saveVersion(s.id, fmt.Sprintf("Version %d", i+1), state)
				used += len(state)
			}

			snapshot := []byte(strings.Repeat("s", 400))
			updates := [][]byte{[]byte(strings.Repeat("u", 30)), []byte(strings.Repeat("v", 50)), []byte(strings.Repeat("w", 60))}
			db, ctx := testDB(t), context.Background()
			if _, err := db.Exec(ctx, "UPDATE documents SET snapshot = $2, snapshot_seq = 1, last_seq = $3 WHERE id = $1::uuid",
				s.id, snapshot, 1+len(updates)); err != nil {
				t.Fatal(err)
			}
			used += len(snapshot)
			for i, data := range updates {
				if _, err := db.Exec(ctx, "INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, $2, $3)",
					s.id, i+2, data); err != nil {
					t.Fatal(err)
				}
				used += len(data)
			}
			tt.check(t, env, s, used)
		})
	}
}

// A snapshot on a shared document uses only its owner's storage (#151).
func TestStorageUsageCountsSnapshotsOnlyForTheOwner(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	owner, ownerUser := env.registered()
	shared := owner.createDoc("Shared snapshot")["id"].(string)

	members := []struct {
		role   string
		client *client
		userID int64
	}{
		{role: roleEditor},
		{role: roleViewer},
	}
	for i := range members {
		c, user := env.registered()
		members[i].client, members[i].userID = c, user.ID
		addMember(t, shared, user.ID, members[i].role)
	}

	snapshot := []byte(strings.Repeat("s", 900))
	if _, err := testDB(t).Exec(context.Background(),
		"UPDATE documents SET snapshot = $2, snapshot_seq = 1, last_seq = 1 WHERE id = $1::uuid",
		shared, snapshot); err != nil {
		t.Fatal(err)
	}
	if got := storedFor(t, ownerUser.ID); got != 900 {
		t.Errorf("owner usage = %d bytes, want 900", got)
	}

	for _, member := range members {
		t.Run(member.role, func(t *testing.T) {
			if got := storedFor(t, member.userID); got != 0 {
				t.Errorf("member usage before own writes = %d bytes, want 0", got)
			}

			own := member.client.createDoc("Member's own document")["id"].(string)
			w, _, _ := env.join(member.client, own)
			w.send(updateFrame(1, strings.Repeat("u", 600)))
			if !ackedOrFull(w) {
				t.Errorf("600-byte update in member's own document closed with %d, want ACK", closeStorageFull)
			}
			r := member.client.do("POST", "/api/documents/"+own+"/versions",
				map[string]string{"name": "Own version", "state": b64(strings.Repeat("v", 300))})
			if r.Code != http.StatusCreated {
				t.Errorf("300-byte version in member's own document = HTTP %d, want %d", r.Code, http.StatusCreated)
			}
			if got := storedFor(t, member.userID); got != 900 {
				t.Errorf("member usage after 600-byte update and 300-byte version = %d bytes, want 900", got)
			}
		})
	}
}
