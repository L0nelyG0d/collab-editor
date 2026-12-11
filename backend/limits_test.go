package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/coder/websocket"
)

func TestLimitsFromEnv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		env     map[string]string
		want    limits
		wantErr bool
	}{
		{"defaults", nil, limits{100, 50, 200 << 20}, false},
		{"all set", map[string]string{"MAX_DOCUMENTS_PER_USER": "7", "MAX_VERSIONS_PER_DOCUMENT": "8", "MAX_STORAGE_MB_PER_USER": "9"}, limits{7, 8, 9 << 20}, false},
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
