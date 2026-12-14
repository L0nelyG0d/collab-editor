package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// createDoc creates a document through the API and returns its JSON.
func (c *client) createDoc(title string) map[string]any {
	c.t.Helper()
	r := c.do("POST", "/api/documents", map[string]string{"title": title})
	if r.Code != http.StatusCreated {
		c.t.Fatalf("create document = %d %s", r.Code, r.Raw)
	}
	return r.Body
}

// addMember gives user a role on doc directly in the database (the sharing
// API is a later task).
func addMember(t *testing.T, docID string, userID int64, role string) {
	t.Helper()
	_, err := testDB(t).Exec(context.Background(),
		"INSERT INTO doc_members (doc_id, user_id, role) VALUES ($1::uuid, $2, $3)", docID, userID, role)
	if err != nil {
		t.Fatal(err)
	}
}

// sharedDoc returns a document owned by owner, plus clients for an editor, a
// viewer and an outsider.
type sharedDoc struct {
	id                              string
	owner, editor, viewer, outsider *client
	ownerUser                       userJSON
}

func (e *testEnv) sharedDoc() sharedDoc {
	e.t.Helper()
	owner, ou := e.registered()
	editor, eu := e.registered()
	viewer, vu := e.registered()
	outsider, _ := e.registered()
	id := owner.createDoc("Shared doc")["id"].(string)
	addMember(e.t, id, eu.ID, roleEditor)
	addMember(e.t, id, vu.ID, roleViewer)
	return sharedDoc{id: id, owner: owner, editor: editor, viewer: viewer, outsider: outsider, ownerUser: ou}
}

func TestDocumentsRequireAuth(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	id := "00000000-0000-0000-0000-000000000000"
	tests := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/documents", nil},
		{"POST", "/api/documents", map[string]string{"title": "x"}},
		{"GET", "/api/documents/" + id, nil},
		{"PATCH", "/api/documents/" + id, map[string]string{"title": "x"}},
		{"DELETE", "/api/documents/" + id, nil},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.path, func(t *testing.T) {
			r := env.client().do(tt.method, tt.path, tt.body)
			if r.Code != http.StatusUnauthorized || r.Body["error"] == nil {
				t.Fatalf("= %d %s, want 401", r.Code, r.Raw)
			}
		})
	}
}

func TestCreateDocument(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, u := env.registered()

	before := time.Now().Add(-time.Minute)
	d := c.createDoc("  My notes  ")
	if d["title"] != "My notes" || d["owner"] != u.Username || d["role"] != roleOwner {
		t.Fatalf("created %v", d)
	}
	if !uuidRE.MatchString(d["id"].(string)) {
		t.Fatalf("id %v is not a UUID", d["id"])
	}
	for _, k := range []string{"createdAt", "updatedAt"} {
		ts, err := time.Parse(time.RFC3339Nano, d[k].(string))
		if err != nil || ts.Before(before) {
			t.Fatalf("%s = %v (err %v)", k, d[k], err)
		}
	}
	if got := c.do("GET", "/api/documents/"+d["id"].(string), nil); got.Code != 200 || got.Body["title"] != "My notes" {
		t.Fatalf("get created = %d %s", got.Code, got.Raw)
	}
	// 200 characters is the limit, counted in characters, not bytes.
	if r := c.do("POST", "/api/documents", map[string]string{"title": strings.Repeat("é", maxTitle)}); r.Code != 201 {
		t.Fatalf("200-character title = %d %s, want 201", r.Code, r.Raw)
	}
}

func TestCreateDocumentValidation(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	tests := []struct {
		name string
		body any
		hdr  []string
		want int
	}{
		{"empty title", map[string]string{"title": ""}, nil, 400},
		{"blank title", map[string]string{"title": " \t\n "}, nil, 400},
		{"missing title", map[string]string{}, nil, 400},
		{"201 characters", map[string]string{"title": strings.Repeat("a", maxTitle+1)}, nil, 400},
		{"malformed JSON", `{"title":`, nil, 400},
		{"not JSON", "title=x", []string{"Content-Type", "text/plain"}, 415},
		{"foreign origin", map[string]string{"title": "x"}, []string{"Origin", "http://evil.example"}, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if r := c.do("POST", "/api/documents", tt.body, tt.hdr...); r.Code != tt.want || r.Body["error"] == nil {
				t.Fatalf("= %d %s, want %d", r.Code, r.Raw, tt.want)
			}
		})
	}
	if r := c.do("GET", "/api/documents", nil); len(r.Body["documents"].([]any)) != 0 {
		t.Fatalf("rejected creates left documents: %s", r.Raw)
	}
}

func TestListDocuments(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, u := env.registered()
	other, _ := env.registered()

	if r := c.do("GET", "/api/documents", nil); r.Code != 200 || string(r.Raw) != "{\"documents\":[]}\n" {
		t.Fatalf("empty list = %d %s", r.Code, r.Raw)
	}
	a := c.createDoc("A")["id"].(string)
	b := c.createDoc("B")["id"].(string)
	shared := other.createDoc("Shared with me")["id"].(string)
	other.createDoc("Not shared")
	addMember(t, shared, u.ID, roleViewer)
	// Renaming A makes it the most recently updated.
	if r := c.do("PATCH", "/api/documents/"+a, map[string]string{"title": "A2"}); r.Code != 200 {
		t.Fatalf("rename = %d", r.Code)
	}

	r := c.do("GET", "/api/documents", nil)
	docs := r.Body["documents"].([]any)
	var got []string
	for _, d := range docs {
		m := d.(map[string]any)
		got = append(got, m["id"].(string)+":"+m["role"].(string))
	}
	want := []string{a + ":owner", shared + ":viewer", b + ":owner"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("list = %v, want %v (newest updatedAt first, own and shared only)", got, want)
	}
}

func TestGetDocumentPermissions(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	tests := []struct {
		name     string
		c        *client
		path     string
		want     int
		wantRole string
	}{
		{"owner", s.owner, s.id, 200, roleOwner},
		{"editor", s.editor, s.id, 200, roleEditor},
		{"viewer", s.viewer, s.id, 200, roleViewer},
		{"upper-case id", s.viewer, strings.ToUpper(s.id), 200, roleViewer},
		{"non-member", s.outsider, s.id, 404, ""},
		{"unknown id", s.owner, "11111111-1111-1111-1111-111111111111", 404, ""},
		{"not a uuid", s.owner, "not-a-uuid", 404, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.c.do("GET", "/api/documents/"+tt.path, nil)
			if r.Code != tt.want {
				t.Fatalf("= %d %s, want %d", r.Code, r.Raw, tt.want)
			}
			if tt.want == 200 && (r.Body["role"] != tt.wantRole || r.Body["owner"] != s.ownerUser.Username || r.Body["id"] != s.id) {
				t.Fatalf("body %s, want role %s", r.Raw, tt.wantRole)
			}
			if tt.want == 404 && r.Body["error"] != "document not found" {
				t.Fatalf("body %s", r.Raw)
			}
		})
	}
}

func TestRenameDocument(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	created := s.owner.do("GET", "/api/documents/"+s.id, nil).Body

	tests := []struct {
		name string
		c    *client
		body any
		want int
	}{
		{"owner", s.owner, map[string]string{"title": " Renamed by owner "}, 200},
		{"editor", s.editor, map[string]string{"title": "Renamed by editor"}, 200},
		{"viewer", s.viewer, map[string]string{"title": "Viewer"}, 403},
		{"non-member", s.outsider, map[string]string{"title": "Outsider"}, 404},
		{"viewer with bad title", s.viewer, map[string]string{"title": ""}, 403},
		{"owner with blank title", s.owner, map[string]string{"title": "   "}, 400},
		{"owner with long title", s.owner, map[string]string{"title": strings.Repeat("x", maxTitle+1)}, 400},
		{"foreign origin", s.owner, map[string]string{"title": "x"}, 403},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hdr := []string{}
			if tt.name == "foreign origin" {
				hdr = []string{"Origin", "https://evil.example"}
			}
			r := tt.c.do("PATCH", "/api/documents/"+s.id, tt.body, hdr...)
			if r.Code != tt.want {
				t.Fatalf("= %d %s, want %d", r.Code, r.Raw, tt.want)
			}
			if tt.want != 200 {
				return
			}
			want, _ := validTitle("title", tt.body.(map[string]string)["title"])
			if r.Body["title"] != want || r.Body["createdAt"] != created["createdAt"] {
				t.Fatalf("body %s, want title %q", r.Raw, want)
			}
			before, _ := time.Parse(time.RFC3339Nano, created["updatedAt"].(string))
			after, err := time.Parse(time.RFC3339Nano, r.Body["updatedAt"].(string))
			if err != nil || !after.After(before) {
				t.Fatalf("updatedAt not advanced: %s (was %v)", r.Raw, created["updatedAt"])
			}
		})
	}
	if got := s.owner.do("GET", "/api/documents/"+s.id, nil).Body["title"]; got != "Renamed by editor" {
		t.Fatalf("final title %v, want the last successful rename", got)
	}
}

func TestDeleteDocument(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	db := env.srv.DB
	if _, err := db.Exec(context.Background(),
		"INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 1, '\\x01')", s.id); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name string
		c    *client
		want int
	}{
		{"non-member", s.outsider, 404},
		{"viewer", s.viewer, 403},
		{"editor", s.editor, 403},
	} {
		if r := tt.c.do("DELETE", "/api/documents/"+s.id, nil); r.Code != tt.want || r.Body["error"] == nil {
			t.Fatalf("%s delete = %d %s, want %d", tt.name, r.Code, r.Raw, tt.want)
		}
	}
	if r := s.owner.do("DELETE", "/api/documents/"+s.id, nil, "Origin", "https://evil.example"); r.Code != 403 {
		t.Fatalf("delete from foreign origin = %d, want 403", r.Code)
	}
	if r := s.owner.do("DELETE", "/api/documents/"+s.id, nil); r.Code != http.StatusNoContent || len(r.Raw) != 0 {
		t.Fatalf("owner delete = %d %s, want 204", r.Code, r.Raw)
	}
	for _, c := range []*client{s.owner, s.editor, s.viewer} {
		if r := c.do("GET", "/api/documents/"+s.id, nil); r.Code != 404 {
			t.Fatalf("get after delete = %d, want 404", r.Code)
		}
	}
	if r := s.owner.do("DELETE", "/api/documents/"+s.id, nil); r.Code != 404 {
		t.Fatalf("second delete = %d, want 404", r.Code)
	}
	// Deleting moves to the trash; only a permanent delete removes the rows.
	if r := s.owner.do("DELETE", "/api/documents/"+s.id+"?permanent=1", nil); r.Code != http.StatusNoContent {
		t.Fatalf("permanent delete = %d %s, want 204", r.Code, r.Raw)
	}
	var n int
	if err := db.QueryRow(context.Background(),
		"SELECT (SELECT count(*) FROM doc_members WHERE doc_id = $1::uuid) + (SELECT count(*) FROM doc_updates WHERE doc_id = $1::uuid)",
		s.id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d member/update rows left after delete (err %v)", n, err)
	}
}
