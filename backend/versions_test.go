package main

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// saveVersion saves a version through the API and returns its JSON.
func (c *client) saveVersion(docID, name, state string) map[string]any {
	c.t.Helper()
	r := c.do("POST", "/api/documents/"+docID+"/versions", map[string]string{"name": name, "state": b64(state)})
	if r.Code != http.StatusCreated {
		c.t.Fatalf("save version = %d %s", r.Code, r.Raw)
	}
	return r.Body
}

func TestVersionsRequireAuth(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	base := "/api/documents/00000000-0000-0000-0000-000000000000/versions"
	for _, tt := range []struct {
		method, path string
		body         any
	}{
		{"GET", base, nil},
		{"POST", base, map[string]string{"name": "v", "state": b64("s")}},
		{"GET", base + "/1", nil},
	} {
		if r := env.client().do(tt.method, tt.path, tt.body); r.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401", tt.method, tt.path, r.Code)
		}
	}
}

func TestSaveVersion(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	path := "/api/documents/" + s.id + "/versions"

	v := s.owner.saveVersion(s.id, "  First draft ", "\x00\x01state")
	if v["name"] != "First draft" || v["author"] != s.ownerUser.Username || v["id"] == nil || v["createdAt"] == nil {
		t.Fatalf("saved %v", v)
	}
	if _, has := v["state"]; has {
		t.Fatalf("the Version response carries the state: %v", v)
	}
	eu := s.editor.do("GET", "/api/me", nil).Body["username"]
	if e := s.editor.saveVersion(s.id, "By editor", "e"); e["author"] != eu {
		t.Fatalf("editor version %v", e)
	}

	tests := []struct {
		name string
		c    *client
		body any
		hdr  []string
		want int
	}{
		{"viewer", s.viewer, map[string]string{"name": "v", "state": b64("s")}, nil, 403},
		{"outsider", s.outsider, map[string]string{"name": "v", "state": b64("s")}, nil, 404},
		{"empty name", s.owner, map[string]string{"name": "", "state": b64("s")}, nil, 400},
		{"blank name", s.owner, map[string]string{"name": "  ", "state": b64("s")}, nil, 400},
		{"name 201 characters", s.owner, map[string]string{"name": strings.Repeat("n", 201), "state": b64("s")}, nil, 400},
		{"missing state", s.owner, map[string]string{"name": "v"}, nil, 400},
		{"empty state", s.owner, map[string]string{"name": "v", "state": ""}, nil, 400},
		{"state not base64", s.owner, map[string]string{"name": "v", "state": "%%%"}, nil, 400},
		{"state over 8 MiB", s.owner, map[string]string{"name": "v", "state": base64.StdEncoding.EncodeToString(make([]byte, maxVersionState+1))}, nil, 413},
		{"body over the limit", s.owner, `{"name":"v","state":"` + strings.Repeat("A", maxVersionBody) + `"}`, nil, 413},
		{"foreign origin", s.owner, map[string]string{"name": "v", "state": b64("s")}, []string{"Origin", "https://evil.example"}, 403},
		{"not JSON", s.owner, "name=v", []string{"Content-Type", "text/plain"}, 415},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.c.do("POST", path, tt.body, tt.hdr...)
			if r.Code != tt.want || r.Body["error"] == nil {
				t.Fatalf("= %d %.200s, want %d", r.Code, r.Raw, tt.want)
			}
		})
	}
	if n := len(s.owner.do("GET", path, nil).Body["versions"].([]any)); n != 2 {
		t.Fatalf("%d versions stored, want 2 (rejected saves must not store)", n)
	}
	// Exactly 8 MiB is accepted.
	big := string(make([]byte, maxVersionState))
	s.owner.saveVersion(s.id, "Big", big)
}

func TestListVersions(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	path := "/api/documents/" + s.id + "/versions"
	if r := s.viewer.do("GET", path, nil); r.Code != 200 || string(r.Raw) != "{\"versions\":[]}\n" {
		t.Fatalf("empty list = %d %s", r.Code, r.Raw)
	}
	a := s.owner.saveVersion(s.id, "A", "a")
	b := s.editor.saveVersion(s.id, "B", "b")
	c := s.owner.saveVersion(s.id, "C", "c")
	// A version of another document must not show up.
	other := s.owner.createDoc("Other")["id"].(string)
	s.owner.saveVersion(other, "Elsewhere", "x")

	r := s.viewer.do("GET", path, nil)
	if r.Code != 200 {
		t.Fatalf("viewer list = %d", r.Code)
	}
	var got []string
	for _, v := range r.Body["versions"].([]any) {
		m := v.(map[string]any)
		if _, has := m["state"]; has {
			t.Fatalf("list carries states: %v", m)
		}
		got = append(got, fmt.Sprint(m["id"], m["name"], m["author"]))
	}
	want := []string{fmt.Sprint(c["id"], "C", c["author"]), fmt.Sprint(b["id"], "B", b["author"]), fmt.Sprint(a["id"], "A", a["author"])}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("list = %v, want %v (newest first)", got, want)
	}
	if r := s.outsider.do("GET", path, nil); r.Code != 404 {
		t.Fatalf("outsider list = %d, want 404", r.Code)
	}
}

func TestGetVersion(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	state := "\x00\xffbinary\x01"
	v := s.editor.saveVersion(s.id, "Snapshot", state)
	id := fmt.Sprint(v["id"])
	other := s.owner.createDoc("Other")["id"].(string)
	foreign := fmt.Sprint(s.owner.saveVersion(other, "Elsewhere", "x")["id"])

	tests := []struct {
		name string
		c    *client
		path string
		want int
	}{
		{"viewer previews", s.viewer, "/api/documents/" + s.id + "/versions/" + id, 200},
		{"owner", s.owner, "/api/documents/" + s.id + "/versions/" + id, 200},
		{"outsider", s.outsider, "/api/documents/" + s.id + "/versions/" + id, 404},
		{"version of another document", s.owner, "/api/documents/" + s.id + "/versions/" + foreign, 404},
		{"unknown version", s.owner, "/api/documents/" + s.id + "/versions/999999999", 404},
		{"not a number", s.owner, "/api/documents/" + s.id + "/versions/abc", 404},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.c.do("GET", tt.path, nil)
			if r.Code != tt.want {
				t.Fatalf("= %d %s, want %d", r.Code, r.Raw, tt.want)
			}
			if tt.want != 200 {
				return
			}
			if r.Body["state"] != b64(state) || r.Body["name"] != "Snapshot" || fmt.Sprint(r.Body["id"]) != id ||
				r.Body["author"] != v["author"] || r.Body["createdAt"] != v["createdAt"] {
				t.Fatalf("got %s, want %v with state %q", r.Raw, v, b64(state))
			}
		})
	}

	// Versions go with their document.
	if r := s.owner.do("DELETE", "/api/documents/"+s.id, nil); r.Code != 204 {
		t.Fatalf("delete = %d", r.Code)
	}
	if r := s.owner.do("GET", "/api/documents/"+s.id+"/versions/"+id, nil); r.Code != 404 {
		t.Fatalf("version after delete = %d, want 404", r.Code)
	}
}
