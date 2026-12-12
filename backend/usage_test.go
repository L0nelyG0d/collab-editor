package main

import (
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
