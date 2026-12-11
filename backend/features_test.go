package main

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func titles(t *testing.T, r response) []string {
	t.Helper()
	var out []string
	for _, d := range r.Body["documents"].([]any) {
		out = append(out, d.(map[string]any)["title"].(string))
	}
	return out
}

func TestSearchDocuments(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	me, u := env.registered()
	other, _ := env.registered()
	for _, title := range []string{"Alpha report", "beta notes", "100% done", "under_score", `back\slash`, "Plain"} {
		me.createDoc(title)
	}
	shared := other.createDoc("Shared alpha")["id"].(string)
	addMember(t, shared, u.ID, roleViewer)
	other.createDoc("Alpha not shared")

	search := func(q string) response {
		return me.do("GET", "/api/documents?q="+url.QueryEscape(q), nil)
	}
	tests := []struct {
		q    string
		want []string
	}{
		{"alpha", []string{"Shared alpha", "Alpha report"}},
		{"  ALPHA  ", []string{"Shared alpha", "Alpha report"}},
		{"%", []string{"100% done"}},
		{"_", []string{"under_score"}},
		{`\`, []string{`back\slash`}},
		{"no such title", nil},
	}
	for _, tt := range tests {
		r := search(tt.q)
		if r.Code != 200 || fmt.Sprint(titles(t, r)) != fmt.Sprint(tt.want) {
			t.Errorf("q=%q = %d %v, want %v", tt.q, r.Code, titles(t, r), tt.want)
		}
	}
	if r := search("   "); len(titles(t, r)) != 7 {
		t.Errorf("blank q lists %d, want all 7", len(titles(t, r)))
	}
	if r := search(strings.Repeat("a", 101)); r.Code != 400 {
		t.Errorf("101-character q = %d, want 400", r.Code)
	}
	if r := search(strings.Repeat("é", 100)); r.Code != 200 {
		t.Errorf("100-character q = %d, want 200", r.Code)
	}
}

func TestDuplicateDocument(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	db := env.srv.DB
	ctx := context.Background()
	if _, err := db.Exec(ctx, `UPDATE documents SET snapshot = 'SNAP', snapshot_seq = 5, last_seq = 7 WHERE id = $1::uuid`, s.id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 6, 'six'), ($1::uuid, 7, 'seven')`, s.id); err != nil {
		t.Fatal(err)
	}
	if r := s.owner.do("POST", "/api/documents/"+s.id+"/versions", map[string]string{"name": "v", "state": "AQ=="}); r.Code != 201 {
		t.Fatalf("version = %d", r.Code)
	}
	setLink(t, s.owner, s.id, "viewer")
	path := "/api/documents/" + s.id + "/duplicate"

	if r := env.client().do("POST", path, nil); r.Code != 401 {
		t.Fatalf("anonymous duplicate = %d, want 401", r.Code)
	}
	if r := s.outsider.do("POST", "/api/documents/"+noSuchDoc+"/duplicate", nil); r.Code != 404 {
		t.Fatalf("unknown document = %d, want 404", r.Code)
	}

	// Any reader may duplicate, here a visitor through a viewer link.
	ou := s.outsider.do("GET", "/api/me", nil).Body["username"].(string)
	r := s.outsider.do("POST", path, nil)
	if r.Code != 201 || r.Body["title"] != "Copy of Shared doc" || r.Body["owner"] != ou || r.Body["role"] != "owner" || r.Body["linkRole"] != nil {
		t.Fatalf("duplicate = %d %s", r.Code, r.Raw)
	}
	copyID := r.Body["id"].(string)
	if copyID == s.id {
		t.Fatal("duplicate returned the original")
	}
	// Same content, same seqs.
	_, states, last := env.join(s.outsider, copyID)
	if fmt.Sprint(states) != fmt.Sprint([]seqMsg{{5, "SNAP"}, {6, "six"}, {7, "seven"}}) || last != 7 {
		t.Fatalf("copy content %v, last %d", states, last)
	}
	// No members, no versions, restricted, and in the new owner's list.
	if m := s.outsider.do("GET", "/api/documents/"+copyID+"/members", nil).Body["members"].([]any); len(m) != 1 {
		t.Fatalf("copy has members %v", m)
	}
	if v := s.outsider.do("GET", "/api/documents/"+copyID+"/versions", nil).Body["versions"].([]any); len(v) != 0 {
		t.Fatalf("copy has versions %v", v)
	}
	if r := s.owner.do("GET", "/api/documents/"+copyID, nil); r.Code != 404 {
		t.Fatalf("original owner sees the copy: %d", r.Code)
	}
	if got := titles(t, s.outsider.do("GET", "/api/documents", nil)); fmt.Sprint(got) != "[Copy of Shared doc]" {
		t.Fatalf("copier's list %v", got)
	}
	// The original is untouched.
	if n, seq := storedUpdates(t, s.id); n != 2 || seq != 7 {
		t.Fatalf("original changed: %d rows, last %d", n, seq)
	}

	// A long title is cut to the limit.
	long := s.owner.createDoc(strings.Repeat("t", maxTitle))["id"].(string)
	r = s.owner.do("POST", "/api/documents/"+long+"/duplicate", nil)
	if title := r.Body["title"].(string); r.Code != 201 || len([]rune(title)) != maxTitle || !strings.HasPrefix(title, "Copy of ttt") {
		t.Fatalf("long title copy = %d %q", r.Code, title)
	}
	// Restricted again: the outsider can no longer duplicate.
	setLink(t, s.owner, s.id, "none")
	if r := s.outsider.do("POST", path, nil); r.Code != 404 {
		t.Fatalf("duplicate without access = %d, want 404", r.Code)
	}
}

func TestTrash(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	path := "/api/documents/" + s.id
	if r := s.editor.do("DELETE", path, nil); r.Code != 403 {
		t.Fatalf("editor delete = %d, want 403", r.Code)
	}
	editorWS, _, _ := env.join(s.editor, s.id)
	editorWS.send(updateFrame(1, "kept"))
	editorWS.expectAck(1)

	if r := s.owner.do("DELETE", path, nil); r.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", r.Code, r.Raw)
	}
	editorWS.expectClose(closeNotFound)
	for _, c := range []*client{s.owner, s.editor, s.viewer} {
		if r := c.do("GET", path, nil); r.Code != 404 {
			t.Fatalf("trashed document = %d, want 404", r.Code)
		}
		if len(titles(t, c.do("GET", "/api/documents", nil))) != 0 {
			t.Fatal("trashed document still listed")
		}
	}
	if _, res, err := env.dial(s.owner, s.id); err == nil || res.StatusCode != 404 {
		t.Fatalf("dial trashed: %v", err)
	}
	// Only the owner sees it in the trash.
	r := s.owner.do("GET", "/api/documents?trashed=1", nil)
	docs := r.Body["documents"].([]any)
	if r.Code != 200 || len(docs) != 1 || docs[0].(map[string]any)["id"] != s.id {
		t.Fatalf("owner trash = %d %s", r.Code, r.Raw)
	}
	at, err := time.Parse(time.RFC3339Nano, docs[0].(map[string]any)["trashedAt"].(string))
	if err != nil || time.Since(at) > time.Minute {
		t.Fatalf("trashedAt %v (err %v)", docs[0].(map[string]any)["trashedAt"], err)
	}
	if r := s.editor.do("GET", "/api/documents?trashed=1", nil); len(r.Body["documents"].([]any)) != 0 {
		t.Fatalf("editor's trash shows %s", r.Raw)
	}
	if r := s.owner.do("GET", "/api/documents?trashed=maybe", nil); r.Code != 400 {
		t.Fatalf("trashed=maybe = %d, want 400", r.Code)
	}
	// Restore: owner only; members, links and content come back.
	if r := s.editor.do("POST", path+"/restore", nil); r.Code != 404 {
		t.Fatalf("editor restore = %d, want 404", r.Code)
	}
	r = s.owner.do("POST", path+"/restore", nil)
	if r.Code != 200 || r.Body["role"] != "owner" || r.Body["trashedAt"] != nil {
		t.Fatalf("restore = %d %s", r.Code, r.Raw)
	}
	if r := s.owner.do("POST", path+"/restore", nil); r.Code != 409 {
		t.Fatalf("restore a live document = %d, want 409", r.Code)
	}
	if r := s.editor.do("GET", path, nil); r.Code != 200 || r.Body["role"] != "editor" {
		t.Fatalf("editor after restore = %d %s", r.Code, r.Raw)
	}
	if _, states, _ := env.join(s.editor, s.id); len(states) != 1 || states[0].data != "kept" {
		t.Fatalf("content after restore %v", states)
	}
	// Permanent delete: owner only, from the trash or not.
	if r := s.editor.do("DELETE", path+"?permanent=1", nil); r.Code != 403 {
		t.Fatalf("editor permanent delete = %d, want 403", r.Code)
	}
	if r := s.owner.do("DELETE", path, nil); r.Code != 204 {
		t.Fatalf("trash again = %d", r.Code)
	}
	if r := s.editor.do("DELETE", path+"?permanent=1", nil); r.Code != 404 {
		t.Fatalf("editor permanent delete of a trashed document = %d, want 404", r.Code)
	}
	if r := s.owner.do("DELETE", path+"?permanent=1", nil); r.Code != 204 {
		t.Fatalf("permanent delete = %d %s", r.Code, r.Raw)
	}
	if r := s.owner.do("GET", "/api/documents?trashed=1", nil); len(r.Body["documents"].([]any)) != 0 {
		t.Fatalf("trash after permanent delete: %s", r.Raw)
	}
	if r := s.owner.do("POST", path+"/restore", nil); r.Code != 404 {
		t.Fatalf("restore after permanent delete = %d, want 404", r.Code)
	}
	// Access requests for a trashed document are not stored (still 202).
	other, _ := env.registered()
	gone := s.owner.createDoc("Soon trashed")["id"].(string)
	s.owner.do("DELETE", "/api/documents/"+gone, nil)
	if r := other.do("POST", "/api/documents/"+gone+"/access-requests", nil); r.Code != 202 {
		t.Fatalf("request on trashed = %d", r.Code)
	}
	if n := scanInt(t, env.srv.DB.QueryRow(context.Background(), "SELECT count(*) FROM access_requests WHERE doc_id = $1::uuid", gone)); n != 0 {
		t.Fatalf("%d requests stored for a trashed document", n)
	}
}

func TestPurgeTrash(t *testing.T) {
	env := newTestEnv(t) // not parallel: purges every expired document in the database
	c, _ := env.registered()
	old := c.createDoc("Old trash")["id"].(string)
	recent := c.createDoc("Recent trash")["id"].(string)
	live := c.createDoc("Live")["id"].(string)
	db := env.srv.DB
	ctx := context.Background()
	if _, err := db.Exec(ctx, "UPDATE documents SET trashed_at = now() - interval '31 days' WHERE id = $1::uuid", old); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE documents SET trashed_at = now() - interval '29 days' WHERE id = $1::uuid", recent); err != nil {
		t.Fatal(err)
	}
	n, err := purgeTrash(ctx, db)
	if err != nil || n < 1 {
		t.Fatalf("purge = %d, %v", n, err)
	}
	exists := func(id string) bool {
		var ok bool
		if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM documents WHERE id = $1::uuid)", id).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if exists(old) || !exists(recent) || !exists(live) {
		t.Fatalf("after purge: old %v recent %v live %v; want false true true", exists(old), exists(recent), exists(live))
	}
}

// scanInt scans a one-column integer row and fails the test on error.
func scanInt(t *testing.T, row interface{ Scan(...any) error }) int {
	t.Helper()
	var n int
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
