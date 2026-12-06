package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func membersOf(t *testing.T, c *client, docID string) string {
	t.Helper()
	r := c.do("GET", "/api/documents/"+docID+"/members", nil)
	if r.Code != 200 {
		t.Fatalf("list members = %d %s", r.Code, r.Raw)
	}
	var out []string
	for _, m := range r.Body["members"].([]any) {
		mm := m.(map[string]any)
		out = append(out, fmt.Sprint(mm["username"], ":", mm["role"]))
	}
	return fmt.Sprint(out)
}

func TestMembersRequireAuth(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	base := "/api/documents/00000000-0000-0000-0000-000000000000/members"
	for _, tt := range []struct {
		method, path string
		body         any
	}{
		{"GET", base, nil},
		{"PUT", base + "/someone", map[string]string{"role": "viewer"}},
		{"DELETE", base + "/someone", nil},
	} {
		if r := env.client().do(tt.method, tt.path, tt.body); r.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d, want 401", tt.method, tt.path, r.Code)
		}
	}
}

func TestListMembers(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	owner, ou := env.registered()
	_, a := env.registered()
	_, b := env.registered()
	outsider, _ := env.registered()
	id := owner.createDoc("Team")["id"].(string)

	if got, want := membersOf(t, owner, id), fmt.Sprint([]string{ou.Username + ":owner"}); got != want {
		t.Fatalf("members = %s, want %s", got, want)
	}
	addMember(t, id, a.ID, roleViewer)
	addMember(t, id, b.ID, roleEditor)
	first, second := a, b
	if b.Username < a.Username {
		first, second = b, a
	}
	role := map[string]string{a.Username: "viewer", b.Username: "editor"}
	want := fmt.Sprint([]string{ou.Username + ":owner", first.Username + ":" + role[first.Username], second.Username + ":" + role[second.Username]})
	if got := membersOf(t, owner, id); got != want {
		t.Fatalf("members = %s, want %s (owner first, then by username)", got, want)
	}
	if r := outsider.do("GET", "/api/documents/"+id+"/members", nil); r.Code != 404 {
		t.Fatalf("outsider list = %d, want 404", r.Code)
	}
}

func TestListMembersVisibleToMembers(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	want := membersOf(t, s.owner, s.id)
	for _, c := range []*client{s.editor, s.viewer} {
		if got := membersOf(t, c, s.id); got != want {
			t.Fatalf("member sees %s, owner sees %s", got, want)
		}
	}
}

func TestSetMember(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	newcomer, nu := env.registered()
	path := func(user string) string { return "/api/documents/" + s.id + "/members/" + user }

	tests := []struct {
		name string
		c    *client
		user string
		body any
		hdr  []string
		want int
	}{
		{"editor cannot share", s.editor, nu.Username, map[string]string{"role": "viewer"}, nil, 403},
		{"viewer cannot share", s.viewer, nu.Username, map[string]string{"role": "viewer"}, nil, 403},
		{"outsider", s.outsider, nu.Username, map[string]string{"role": "viewer"}, nil, 404},
		{"role owner", s.owner, nu.Username, map[string]string{"role": "owner"}, nil, 400},
		{"role empty", s.owner, nu.Username, map[string]string{}, nil, 400},
		{"role unknown", s.owner, nu.Username, map[string]string{"role": "admin"}, nil, 400},
		{"malformed body", s.owner, nu.Username, `{"role":`, nil, 400},
		{"owner as target", s.owner, s.ownerUser.Username, map[string]string{"role": "viewer"}, nil, 400},
		{"unknown user", s.owner, "no_such_user_x", map[string]string{"role": "viewer"}, nil, 404},
		{"foreign origin", s.owner, nu.Username, map[string]string{"role": "viewer"}, []string{"Origin", "https://evil.example"}, 403},
		{"not JSON", s.owner, nu.Username, "role=viewer", []string{"Content-Type", "text/plain"}, 415},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.c.do("PUT", path(tt.user), tt.body, tt.hdr...)
			if r.Code != tt.want || r.Body["error"] == nil {
				t.Fatalf("= %d %s, want %d", r.Code, r.Raw, tt.want)
			}
		})
	}
	if r := newcomer.do("GET", "/api/documents/"+s.id, nil); r.Code != 404 {
		t.Fatalf("rejected shares gave access: %d", r.Code)
	}

	r := s.owner.do("PUT", path(nu.Username), map[string]string{"role": "viewer"})
	if r.Code != 200 || r.Body["username"] != nu.Username || r.Body["role"] != "viewer" {
		t.Fatalf("add viewer = %d %s", r.Code, r.Raw)
	}
	if d := newcomer.do("GET", "/api/documents/"+s.id, nil); d.Code != 200 || d.Body["role"] != "viewer" {
		t.Fatalf("new viewer sees %d %s", d.Code, d.Raw)
	}
	if d := newcomer.do("PATCH", "/api/documents/"+s.id, map[string]string{"title": "x"}); d.Code != 403 {
		t.Fatalf("new viewer rename = %d, want 403", d.Code)
	}
	r = s.owner.do("PUT", path(nu.Username), map[string]string{"role": "editor"})
	if r.Code != 200 || r.Body["role"] != "editor" {
		t.Fatalf("promote = %d %s", r.Code, r.Raw)
	}
	if d := newcomer.do("PATCH", "/api/documents/"+s.id, map[string]string{"title": "By newcomer"}); d.Code != 200 {
		t.Fatalf("promoted editor rename = %d, want 200", d.Code)
	}
	if r := s.owner.do("PUT", "/api/documents/33333333-3333-3333-3333-333333333333/members/"+nu.Username, map[string]string{"role": "viewer"}); r.Code != 404 {
		t.Fatalf("share unknown document = %d, want 404", r.Code)
	}
}

func TestRemoveMember(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	vu := s.viewer.do("GET", "/api/me", nil).Body["username"].(string)
	ou := s.outsider.do("GET", "/api/me", nil).Body["username"].(string)
	path := func(user string) string { return "/api/documents/" + s.id + "/members/" + user }

	for _, tt := range []struct {
		name string
		c    *client
		user string
		want int
	}{
		{"editor removes viewer", s.editor, vu, 403},
		{"viewer removes editor", s.viewer, eu, 403},
		{"outsider", s.outsider, eu, 404},
		{"outsider removes self", s.outsider, ou, 404},
		{"owner removes non-member", s.owner, ou, 404},
		{"owner removes owner", s.owner, s.ownerUser.Username, 403},
		{"editor removes owner", s.editor, s.ownerUser.Username, 403},
	} {
		if r := tt.c.do("DELETE", path(tt.user), nil); r.Code != tt.want || r.Body["error"] == nil {
			t.Fatalf("%s = %d %s, want %d", tt.name, r.Code, r.Raw, tt.want)
		}
	}
	if r := s.owner.do("DELETE", path(eu), nil, "Origin", "https://evil.example"); r.Code != 403 {
		t.Fatalf("remove from foreign origin = %d, want 403", r.Code)
	}

	// A member may remove themself.
	if r := s.viewer.do("DELETE", path(vu), nil); r.Code != http.StatusNoContent {
		t.Fatalf("viewer leaves = %d %s", r.Code, r.Raw)
	}
	if r := s.viewer.do("GET", "/api/documents/"+s.id, nil); r.Code != 404 {
		t.Fatalf("after leaving = %d, want 404", r.Code)
	}
	// The owner removes the editor.
	if r := s.owner.do("DELETE", path(eu), nil); r.Code != http.StatusNoContent {
		t.Fatalf("owner removes editor = %d %s", r.Code, r.Raw)
	}
	if r := s.editor.do("GET", "/api/documents/"+s.id, nil); r.Code != 404 {
		t.Fatalf("removed editor = %d, want 404", r.Code)
	}
	if got, want := membersOf(t, s.owner, s.id), fmt.Sprint([]string{s.ownerUser.Username + ":owner"}); got != want {
		t.Fatalf("members = %s, want %s", got, want)
	}
}

func TestRoleChangeClosesThatUsersSockets(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tests := []struct {
		name    string
		act     func(s sharedDoc, viewerName string) response
		closeIt bool
	}{
		{"promote viewer", func(s sharedDoc, v string) response {
			return s.owner.do("PUT", "/api/documents/"+s.id+"/members/"+v, map[string]string{"role": "editor"})
		}, true},
		{"remove viewer", func(s sharedDoc, v string) response {
			return s.owner.do("DELETE", "/api/documents/"+s.id+"/members/"+v, nil)
		}, true},
		{"viewer leaves", func(s sharedDoc, v string) response {
			return s.viewer.do("DELETE", "/api/documents/"+s.id+"/members/"+v, nil)
		}, true},
		{"same role again", func(s sharedDoc, v string) response {
			return s.owner.do("PUT", "/api/documents/"+s.id+"/members/"+v, map[string]string{"role": "viewer"})
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env.clock.Advance(limitWindow) // stay clear of the register rate limit
			s := env.sharedDoc()
			viewerName := s.viewer.do("GET", "/api/me", nil).Body["username"].(string)
			owner, _, _ := env.join(s.owner, s.id)
			editor, _, _ := env.join(s.editor, s.id)
			viewer1, _, _ := env.join(s.viewer, s.id)
			viewer2, _, _ := env.join(s.viewer, s.id) // a second tab

			if r := tt.act(s, viewerName); r.Code/100 != 2 {
				t.Fatalf("action = %d %s", r.Code, r.Raw)
			}
			if tt.closeIt {
				viewer1.expectClose(closeForbidden)
				viewer2.expectClose(closeForbidden)
			}
			// Everyone else stays connected and in order.
			owner.send(updateFrame(1, "after"))
			owner.expectAck(1)
			editor.expectUpdate(1, "after")
			if !tt.closeIt {
				viewer1.expectUpdate(1, "after")
				viewer2.expectUpdate(1, "after")
			}
		})
	}
}

// A role change committed while a connection is between handshake and join
// must still close it: join re-reads the role.
func TestJoinRechecksRole(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()

	// Hold the room goroutine so the next join waits.
	rm := env.srv.hub.acquire(s.id, true)
	release := make(chan struct{})
	rm.post(func() { <-release })

	w, res, err := env.dial(s.viewer, s.id) // handshake done as viewer
	if err != nil {
		close(release)
		env.srv.hub.release(rm)
		t.Fatalf("dial: %v %v", err, res)
	}
	vu := s.viewer.do("GET", "/api/me", nil).Body["username"].(string)
	if _, err := env.srv.DB.Exec(context.Background(),
		"UPDATE doc_members SET role = 'editor' WHERE doc_id = $1::uuid AND user_id = (SELECT id FROM users WHERE username = $2)",
		s.id, vu); err != nil {
		t.Fatal(err)
	}
	close(release)
	env.srv.hub.release(rm)
	w.expectClose(closeForbidden)
	if n, _ := storedUpdates(t, s.id); n != 0 {
		t.Fatalf("stored %d rows", n)
	}
}
