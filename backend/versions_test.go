package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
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
		{"DELETE", base + "/1", nil},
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

// versionPath is the path of version v of document docID.
func versionPath(docID string, v map[string]any) string {
	return fmt.Sprintf("/api/documents/%s/versions/%.0f", docID, v["id"].(float64))
}

// versionExists reports whether the owner still sees version v.
func versionExists(t *testing.T, c *client, docID string, v map[string]any) bool {
	t.Helper()
	switch r := c.do("GET", versionPath(docID, v), nil); r.Code {
	case http.StatusOK:
		return true
	case http.StatusNotFound:
		return false
	default:
		t.Fatalf("get version = %d %s", r.Code, r.Raw)
		return false
	}
}

// setLinkRoleSQL sets the link role directly ("none" clears it).
func setLinkRoleSQL(t *testing.T, docID, role string) {
	t.Helper()
	if _, err := testDB(t).Exec(context.Background(), "UPDATE documents SET link_role = NULLIF($2, 'none') WHERE id = $1::uuid", docID, role); err != nil {
		t.Fatal(err)
	}
}

func TestDeleteVersion(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	editor2, e2 := env.registered()
	addMember(t, s.id, e2.ID, roleEditor)

	// A fresh set of versions per case, so each case stands alone.
	type set struct{ owner, editor, editor2 map[string]any }
	fresh := func() set {
		return set{
			owner:   s.owner.saveVersion(s.id, "By owner", "o"),
			editor:  s.editor.saveVersion(s.id, "By editor", "e"),
			editor2: editor2.saveVersion(s.id, "By editor 2", "e2"),
		}
	}
	tests := []struct {
		name   string
		c      *client
		target func(set) map[string]any
		want   int
	}{
		{"owner deletes an editor's version", s.owner, func(v set) map[string]any { return v.editor }, 204},
		{"owner deletes their own", s.owner, func(v set) map[string]any { return v.owner }, 204},
		{"editor deletes their own", s.editor, func(v set) map[string]any { return v.editor }, 204},
		{"editor cannot delete the owner's", s.editor, func(v set) map[string]any { return v.owner }, 403},
		{"editor cannot delete another editor's", s.editor, func(v set) map[string]any { return v.editor2 }, 403},
		{"viewer cannot delete", s.viewer, func(v set) map[string]any { return v.editor }, 403},
		{"no role", s.outsider, func(v set) map[string]any { return v.editor }, 404},
	}
	for _, tt := range tests {
		v := fresh()
		target := tt.target(v)
		r := tt.c.do("DELETE", versionPath(s.id, target), nil)
		if r.Code != tt.want {
			t.Errorf("%s: = %d %s, want %d", tt.name, r.Code, r.Raw, tt.want)
		}
		if r.Code == 204 && len(r.Raw) != 0 {
			t.Errorf("%s: 204 with a body %q", tt.name, r.Raw)
		}
		if r.Code == 403 && r.Body["error"] != "you cannot delete this version" {
			t.Errorf("%s: message %v", tt.name, r.Body["error"])
		}
		if gone := !versionExists(t, s.owner, s.id, target); gone != (tt.want == 204) {
			t.Errorf("%s: gone = %v", tt.name, gone)
		}
		if tt.want == 204 {
			// The list no longer has it, and a repeat is 404.
			if r := tt.c.do("DELETE", versionPath(s.id, target), nil); r.Code != 404 {
				t.Errorf("%s: repeat = %d, want 404", tt.name, r.Code)
			}
			list := s.owner.expect("GET", "/api/documents/"+s.id+"/versions", nil, 200).Body["versions"].([]any)
			for _, x := range list {
				if x.(map[string]any)["id"] == target["id"] {
					t.Errorf("%s: still listed", tt.name)
				}
			}
		}
	}
}

func TestDeleteVersionByLinkRole(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	ownerV := s.owner.saveVersion(s.id, "By owner", "o")
	// A link editor who is a viewer member counts as editor, and so does a
	// visitor without membership.
	setLinkRoleSQL(t, s.id, "editor")
	vv := s.viewer.saveVersion(s.id, "By link editor", "v")
	ov := s.outsider.saveVersion(s.id, "By visitor", "w")
	s.viewer.expect("DELETE", versionPath(s.id, ownerV), nil, 403)
	s.outsider.expect("DELETE", versionPath(s.id, ownerV), nil, 403)
	s.viewer.expect("DELETE", versionPath(s.id, vv), nil, 204)
	s.outsider.expect("DELETE", versionPath(s.id, ov), nil, 204)

	// A link viewer cannot delete, not even a version saved while the link
	// gave editing, and the link going away leaves them without a role.
	ov2 := s.outsider.saveVersion(s.id, "By visitor again", "w")
	setLinkRoleSQL(t, s.id, "viewer")
	s.outsider.expect("DELETE", versionPath(s.id, ov2), nil, 403)
	setLinkRoleSQL(t, s.id, "none")
	s.outsider.expect("DELETE", versionPath(s.id, ov2), nil, 404)
	if !versionExists(t, s.owner, s.id, ov2) || !versionExists(t, s.owner, s.id, ownerV) {
		t.Fatal("a refused delete removed a version")
	}
}

func TestDeleteVersionFormerMembers(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	ev := s.editor.saveVersion(s.id, "By editor", "e")
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)

	s.owner.expect("PUT", "/api/documents/"+s.id+"/members/"+eu, map[string]string{"role": "viewer"}, 200)
	s.editor.expect("DELETE", versionPath(s.id, ev), nil, 403) // demoted
	s.owner.expect("DELETE", "/api/documents/"+s.id+"/members/"+eu, nil, 204)
	s.editor.expect("DELETE", versionPath(s.id, ev), nil, 404) // removed
	if !versionExists(t, s.owner, s.id, ev) {
		t.Fatal("a refused delete removed the version")
	}
}

func TestDeleteVersionNotFound(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	v := s.owner.saveVersion(s.id, "Mine", "o")
	other := s.owner.createDoc("Other")["id"].(string)
	trashed := s.owner.createDoc("Trashed")["id"].(string)
	tv := s.owner.saveVersion(trashed, "In the trash", "t")
	s.owner.expect("DELETE", "/api/documents/"+trashed, nil, 204)

	tests := []struct {
		name, path string
	}{
		{"unknown document", "/api/documents/" + noSuchDoc + "/versions/1"},
		{"trashed document", versionPath(trashed, tv)},
		{"not a number", "/api/documents/" + s.id + "/versions/abc"},
		{"unknown version", "/api/documents/" + s.id + "/versions/999999999"},
		{"version of another document", versionPath(other, v)},
	}
	for _, tt := range tests {
		if r := s.owner.do("DELETE", tt.path, nil); r.Code != 404 || r.Body["error"] == nil {
			t.Errorf("%s: = %d %s, want 404", tt.name, r.Code, r.Raw)
		}
	}
	if !versionExists(t, s.owner, s.id, v) {
		t.Fatal("the version of the other document was deleted")
	}
	// Restored from the trash, the version is still there.
	s.owner.expect("POST", "/api/documents/"+trashed+"/restore", nil, 200)
	if !versionExists(t, s.owner, trashed, tv) {
		t.Fatal("the trashed document lost its version")
	}

	// A foreign Origin is refused before anything is deleted.
	bad := s.owner.do("DELETE", versionPath(s.id, v), nil, "Origin", "https://evil.example")
	if bad.Code != 403 || !versionExists(t, s.owner, s.id, v) {
		t.Fatalf("foreign origin = %d %s", bad.Code, bad.Raw)
	}
}

func TestDeleteVersionFreesLimits(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.VersionsPerDocument = 2
	s := env.sharedDoc()
	s.owner.saveVersion(s.id, "One", "1")
	mine := s.editor.saveVersion(s.id, "Two", "2")
	body := map[string]string{"name": "More", "state": b64("m")}
	expectLimit(t, s.owner.do("POST", "/api/documents/"+s.id+"/versions", body), "saved versions")
	s.editor.expect("DELETE", versionPath(s.id, mine), nil, 204)
	s.owner.expect("POST", "/api/documents/"+s.id+"/versions", body, 201)
	expectLimit(t, s.owner.do("POST", "/api/documents/"+s.id+"/versions", body), "saved versions")
}

func TestDeleteVersionFreesRestore(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.VersionsPerDocument = 1
	s := env.sharedDoc()
	v := s.owner.saveVersion(s.id, "Only", "1")
	if r := s.owner.do("POST", "/api/documents/"+s.id+"/versions", map[string]string{"name": "x", "state": b64("x")}); r.Code != 422 {
		t.Fatalf("save at the limit = %d", r.Code)
	}
	s.owner.expect("DELETE", versionPath(s.id, v), nil, 204)
	s.owner.expect("POST", "/api/documents/"+s.id+"/versions", map[string]string{"name": "x", "state": b64("x")}, 201)
}

func TestDeleteVersionFreesStorage(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.StoragePerUser = 1000
	s := env.sharedDoc()
	big := s.editor.saveVersion(s.id, "Big", strings.Repeat("b", 900))
	body := map[string]string{"name": "Small", "state": b64(strings.Repeat("s", 300))}
	expectLimit(t, s.owner.do("POST", "/api/documents/"+s.id+"/versions", body), "storage")
	// The editor's bytes counted for the owner; deleting them frees them.
	s.editor.expect("DELETE", versionPath(s.id, big), nil, 204)
	s.owner.expect("POST", "/api/documents/"+s.id+"/versions", body, 201)
}

func TestDeleteVersionAfterTransfer(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	oldV := s.owner.saveVersion(s.id, "Old owner's", "o")
	oldV2 := s.owner.saveVersion(s.id, "Old owner's 2", "o2")
	newV := s.editor.saveVersion(s.id, "New owner's", "n")
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	s.owner.expect("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": eu}, 200)

	// The old owner is an editor now: only their own versions.
	s.owner.expect("DELETE", versionPath(s.id, newV), nil, 403)
	s.owner.expect("DELETE", versionPath(s.id, oldV), nil, 204)
	s.editor.expect("DELETE", versionPath(s.id, oldV2), nil, 204)
	s.editor.expect("DELETE", versionPath(s.id, newV), nil, 204)
}

// A delete racing saves at the limit, and one racing a demotion, never leave
// more versions than the limit and never delete what the caller could not.
func TestDeleteVersionConcurrency(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.VersionsPerDocument = 3
	s := env.sharedDoc()
	var vs []map[string]any
	for range 3 {
		vs = append(vs, s.owner.saveVersion(s.id, "v", "s"))
	}
	var created, deleted atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if r := s.owner.do("POST", "/api/documents/"+s.id+"/versions", map[string]string{"name": "n", "state": b64("n")}); r.Code == 201 {
				created.Add(1)
			} else if r.Code != 422 {
				t.Errorf("save = %d %s", r.Code, r.Raw)
			}
		})
	}
	wg.Go(func() {
		if s.owner.do("DELETE", versionPath(s.id, vs[0]), nil).Code == 204 {
			deleted.Add(1)
		}
	})
	wg.Wait()
	list := s.owner.expect("GET", "/api/documents/"+s.id+"/versions", nil, 200).Body["versions"].([]any)
	if len(list) > 3 || int32(len(list)) != 3+created.Load()-deleted.Load() || deleted.Load() != 1 {
		t.Fatalf("%d versions, %d created, %d deleted", len(list), created.Load(), deleted.Load())
	}

	// An editor's delete of their own version races the demotion to viewer:
	// either order is consistent, but a 204 means the row is gone and a 403
	// means it stays.
	s.owner.expect("DELETE", versionPath(s.id, vs[1]), nil, 204)
	s.owner.expect("DELETE", versionPath(s.id, vs[2]), nil, 204)
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	member := "/api/documents/" + s.id + "/members/" + eu
	for range 5 {
		ev := s.editor.saveVersion(s.id, "e", "e")
		var code int
		wg.Go(func() { code = s.editor.do("DELETE", versionPath(s.id, ev), nil).Code })
		wg.Go(func() { s.owner.expect("PUT", member, map[string]string{"role": "viewer"}, 200) })
		wg.Wait()
		exists := versionExists(t, s.owner, s.id, ev)
		if (code != 204 && code != 403) || (code == 204) == exists {
			t.Fatalf("delete = %d, exists = %v", code, exists)
		}
		s.owner.expect("PUT", member, map[string]string{"role": "editor"}, 200)
		if exists {
			s.owner.expect("DELETE", versionPath(s.id, ev), nil, 204)
		}
	}
}
