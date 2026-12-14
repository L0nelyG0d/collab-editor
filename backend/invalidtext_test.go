package main

import (
	"net/http"
	"testing"
)

// #214: PostgreSQL text cannot hold a NUL byte, and a UTF8 database refuses
// invalid UTF-8 (SQLSTATE 22021). A title, a version name or a username with
// such bytes must be refused at the input (400), or answered like an unknown
// user (404), never passed to SQL (500).
func TestInvalidTextIsRefused(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	doc := "/api/documents/" + s.id
	const (
		badTitle = "title must be valid UTF-8 text without NUL characters"
		badName  = "name must be valid UTF-8 text without NUL characters"
	)
	role := map[string]string{"role": "viewer"}

	tests := []struct {
		name         string
		c            *client
		method, path string
		body         any
		want         int
		msg          string // the error message, "" for any
	}{
		{"create, NUL in the title", s.owner, "POST", "/api/documents", map[string]string{"title": "a\x00b"}, 400, badTitle},
		{"create, title of a NUL", s.owner, "POST", "/api/documents", map[string]string{"title": "\x00"}, 400, badTitle},
		{"rename, NUL in the title", s.owner, "PATCH", doc, map[string]string{"title": "x\x00"}, 400, badTitle},
		{"rename by an editor, NUL in the title", s.editor, "PATCH", doc, map[string]string{"title": "\x00x"}, 400, badTitle},
		{"save version, NUL in the name", s.owner, "POST", doc + "/versions", map[string]any{"name": "v\x00", "state": []byte{1}}, 400, badName},
		{"add member, NUL in the username", s.owner, "PUT", doc + "/members/a%00b", role, 404, "user not found"},
		{"add member, invalid UTF-8 username", s.owner, "PUT", doc + "/members/a%FFb", role, 404, "user not found"},
		{"remove member, NUL in the username", s.owner, "DELETE", doc + "/members/a%00b", nil, 404, "member not found"},
		{"remove member, invalid UTF-8 username", s.owner, "DELETE", doc + "/members/a%FFb", nil, 404, "member not found"},
		{"remove member as an editor, NUL in the username", s.editor, "DELETE", doc + "/members/a%00b", nil, 403, "only the owner can remove other members"},
		{"approve, NUL in the username", s.owner, "POST", doc + "/access-requests/a%00b/approve", role, 404, "no such request"},
		{"approve, invalid UTF-8 username", s.owner, "POST", doc + "/access-requests/a%FFb/approve", role, 404, "no such request"},
		{"deny, NUL in the username", s.owner, "DELETE", doc + "/access-requests/a%00b", nil, 404, "no such request"},
		{"deny, invalid UTF-8 username", s.owner, "DELETE", doc + "/access-requests/a%FFb", nil, 404, "no such request"},
		{"transfer, NUL in the username", s.owner, "POST", doc + "/transfer", map[string]string{"username": "a\x00b"}, 404, "member not found"},
		{"transfer, username of a NUL", s.owner, "POST", doc + "/transfer", map[string]string{"username": "\x00"}, 404, "member not found"},
		// JSON decoding turns invalid UTF-8 into U+FFFD: such a name is
		// valid text, but no account can have it.
		{"transfer, invalid UTF-8 username", s.owner, "POST", doc + "/transfer", "{\"username\":\"a\xffb\"}", 404, "member not found"},
		// usernameRE already refuses these names before any query.
		{"login, NUL in the username", env.client(), "POST", "/api/login", map[string]string{"username": "a\x00bcd", "password": "password123"}, 401, ""},
		{"register, NUL in the username", env.client(), "POST", "/api/register", map[string]string{"username": "a\x00bcd", "password": "password123"}, 400, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.c.do(tt.method, tt.path, tt.body)
			if r.Code != tt.want || r.Body["error"] == nil || (tt.msg != "" && r.Body["error"] != tt.msg) {
				t.Fatalf("%s %s = %d %s, want %d %q", tt.method, tt.path, r.Code, r.Raw, tt.want, tt.msg)
			}
		})
	}

	// Nothing above changed the document or its members.
	r := s.owner.expect("GET", doc, nil, http.StatusOK)
	if r.Body["title"] != "Shared doc" || r.Body["owner"] != s.ownerUser.Username {
		t.Fatalf("document changed: %s", r.Raw)
	}
}
