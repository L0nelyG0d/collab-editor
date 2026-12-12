package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

const noSuchDoc = "44444444-4444-4444-4444-444444444444"

func setLink(t *testing.T, c *client, docID, role string) response {
	t.Helper()
	return c.do("PUT", "/api/documents/"+docID+"/link-access", map[string]string{"role": role})
}

func TestLinkAccessRoles(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc() // owner, editor, viewer, outsider
	path := "/api/documents/" + s.id

	// Restricted by default: the outsider gets 404, and the document says so.
	s.owner.expectBody("GET", path, nil, 0, map[string]any{"linkRole": nil, "viaLink": false})
	s.outsider.expect("GET", path, nil, 404)

	// Only the owner changes general access.
	for _, tt := range []struct {
		name string
		c    *client
		role string
		want int
	}{
		{"editor", s.editor, "viewer", 403},
		{"viewer", s.viewer, "viewer", 403},
		{"outsider", s.outsider, "viewer", 404},
		{"bad role", s.owner, "owner", 400},
		{"empty role", s.owner, "", 400},
		{"unknown document", s.owner, "viewer", 404},
	} {
		id := s.id
		if tt.name == "unknown document" {
			id = noSuchDoc
		}
		if r := setLink(t, tt.c, id, tt.role); r.Code != tt.want {
			t.Fatalf("%s: set link = %d %s, want %d", tt.name, r.Code, r.Raw, tt.want)
		}
	}

	r := setLink(t, s.owner, s.id, "viewer")
	if r.Code != 200 || r.Body["linkRole"] != "viewer" || r.Body["role"] != "owner" {
		t.Fatalf("owner sets link viewer = %d %s", r.Code, r.Raw)
	}
	// Any signed-in user with the link is a viewer, but not a member.
	r = s.outsider.expectBody("GET", path, nil, 200, map[string]any{"role": "viewer", "viaLink": true, "linkRole": "viewer"})
	if r := s.outsider.do("GET", "/api/documents", nil); len(r.Body["documents"].([]any)) != 0 {
		t.Fatalf("a link visitor's list shows the document: %s", r.Raw)
	}
	s.outsider.expect("PATCH", path, map[string]string{"title": "x"}, 403)
	s.outsider.expect("POST", path+"/versions", map[string]string{"name": "v", "state": "AQ=="}, 403)
	s.outsider.expect("GET", path+"/members", nil, 200)
	// No anonymous access, link or not.
	if r := env.client().do("GET", path, nil); r.Code != 401 {
		t.Fatalf("anonymous = %d, want 401", r.Code)
	}

	// An editor link lets the outsider edit, and lifts a viewer member too
	// (the most permissive role wins).
	setLink(t, s.owner, s.id, "editor")
	s.outsider.expect("PATCH", path, map[string]string{"title": "Renamed via link"}, 200)
	s.outsider.expect("POST", path+"/versions", map[string]string{"name": "v", "state": "AQ=="}, 201)
	s.viewer.expectBody("GET", path, nil, 0, map[string]any{"role": "editor", "viaLink": true})
	s.editor.expectBody("GET", path, nil, 0, map[string]any{"role": "editor", "viaLink": false})
	// Owner-only actions stay owner-only.
	s.outsider.expect("DELETE", path, nil, 403)

	// Back to restricted: the outsider is out again.
	if r := setLink(t, s.owner, s.id, "none"); r.Code != 200 || r.Body["linkRole"] != nil {
		t.Fatalf("restrict = %d %s", r.Code, r.Raw)
	}
	s.outsider.expect("GET", path, nil, 404)
}

func TestLinkAccessSockets(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	setLink(t, s.owner, s.id, "viewer")

	// A link viewer reads live but cannot write by raw socket.
	owner, _, _ := env.join(s.owner, s.id)
	visitor, _, _ := env.join(s.outsider, s.id)
	owner.send(updateFrame(1, "owner text"))
	owner.expectAck(1)
	visitor.expectUpdate(1, "owner text")
	visitor.send(updateFrame(1, "visitor text"))
	visitor.expectClose(closeForbidden)
	if n, _ := storedUpdates(t, s.id); n != 1 {
		t.Fatalf("%d rows stored, want only the owner's", n)
	}

	// Changing the link closes only the sockets that hold a link role.
	visitor, _, _ = env.join(s.outsider, s.id)
	editor, _, _ := env.join(s.editor, s.id)
	if r := setLink(t, s.owner, s.id, "editor"); r.Code != 200 {
		t.Fatalf("set editor link = %d", r.Code)
	}
	visitor.expectClose(closeForbidden)
	owner.send(updateFrame(2, "still connected"))
	owner.expectAck(2)
	editor.expectUpdate(2, "still connected")

	// Reconnected as a link editor, the visitor writes.
	visitor, _, _ = env.join(s.outsider, s.id)
	visitor.send(updateFrame(5, "visitor edit"))
	visitor.expectAck(5)

	// Restricted again: the visitor's socket closes and the handshake is 404.
	setLink(t, s.owner, s.id, "none")
	visitor.expectClose(closeForbidden)
	if _, res, err := env.dial(s.outsider, s.id); err == nil || res.StatusCode != 404 {
		t.Fatalf("dial after restricting: err %v, want 404", err)
	}
}

func TestLinkVisitorJoiningAsMember(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	setLink(t, s.owner, s.id, "viewer")
	ou := s.outsider.do("GET", "/api/me", nil).Body["username"].(string)
	visitor, _, _ := env.join(s.outsider, s.id)
	// Invited as editor: the role changes, so the link socket closes.
	if r := s.owner.do("PUT", "/api/documents/"+s.id+"/members/"+ou, map[string]string{"role": "editor"}); r.Code != 200 {
		t.Fatalf("invite = %d", r.Code)
	}
	visitor.expectClose(closeForbidden)
	w, _, _ := env.join(s.outsider, s.id)
	w.send(updateFrame(1, "now a member"))
	w.expectAck(1)
	if r := s.outsider.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != "editor" || r.Body["viaLink"] != false {
		t.Fatalf("after invite: %s", r.Raw)
	}
}

func TestAccessRequests(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	asker, au := env.registered()
	other, otherU := env.registered()
	base := "/api/documents/" + s.id + "/access-requests"

	env.client().expect("POST", base, nil, 401)
	// The answer is the same whether or not the document exists or is shared.
	for _, path := range []string{base, "/api/documents/" + noSuchDoc + "/access-requests", "/api/documents/not-a-uuid/access-requests"} {
		r := asker.do("POST", path, nil)
		if r.Code != http.StatusAccepted || len(r.Raw) != 0 {
			t.Fatalf("POST %s = %d %q, want 202 with no body", path, r.Code, r.Raw)
		}
	}
	asker.do("POST", base, nil) // repeated: still one request
	other.do("POST", base, nil)
	for _, c := range []*client{s.owner, s.editor, s.viewer} { // members: nothing to request
		c.expect("POST", base, nil, http.StatusAccepted)
	}

	// Only the owner sees requests.
	r := s.owner.do("GET", base, nil)
	if r.Code != 200 {
		t.Fatalf("owner list = %d %s", r.Code, r.Raw)
	}
	reqs := r.Body["requests"].([]any)
	if len(reqs) != 2 || reqs[0].(map[string]any)["username"] != au.Username || reqs[1].(map[string]any)["username"] != otherU.Username {
		t.Fatalf("requests = %s, want asker then other, once each", r.Raw)
	}
	if _, err := time.Parse(time.RFC3339Nano, reqs[0].(map[string]any)["requestedAt"].(string)); err != nil {
		t.Fatalf("requestedAt: %v", err)
	}
	s.editor.expect("GET", base, nil, 403)
	asker.expect("GET", base, nil, 404)

	// Approve with a role.
	for _, tt := range []struct {
		name, user, role string
		c                *client
		want             int
	}{
		{"editor approves", au.Username, "viewer", s.editor, 403},
		{"bad role", au.Username, "owner", s.owner, 400},
		{"no such request", s.ownerUser.Username, "viewer", s.owner, 404},
	} {
		tt.c.expect("POST", base+"/"+tt.user+"/approve", map[string]string{"role": tt.role}, tt.want)
	}
	r = s.owner.expectBody("POST", base+"/"+au.Username+"/approve", map[string]string{"role": "viewer"}, 200, map[string]any{"username": au.Username, "role": "viewer", "addedBy": s.ownerUser.Username})
	if d := asker.do("GET", "/api/documents/"+s.id, nil); d.Code != 200 || d.Body["role"] != "viewer" || d.Body["viaLink"] != false {
		t.Fatalf("approved user sees %d %s", d.Code, d.Raw)
	}

	// Deny.
	s.owner.expect("DELETE", base+"/"+otherU.Username, nil, http.StatusNoContent)
	s.owner.expect("DELETE", base+"/"+otherU.Username, nil, 404)
	other.expect("GET", "/api/documents/"+s.id, nil, 404)
	if r := s.owner.do("GET", base, nil); len(r.Body["requests"].([]any)) != 0 {
		t.Fatalf("requests left: %s", r.Raw)
	}
}

func TestTransferUsesRecipientUsage(t *testing.T) {
	t.Parallel()
	for _, limit := range []string{"document count", "storage bytes"} {
		t.Run(limit, func(t *testing.T) {
			t.Parallel()
			env := newTestEnv(t)
			env.srv.Limits.DocumentsPerUser = 2
			env.srv.Limits.StoragePerUser = 1000
			s := env.sharedDoc()
			own := s.editor.createDoc("Recipient document")["id"].(string)
			switch limit {
			case "document count":
				// The sender owns one document; only the recipient is at two.
				s.editor.createDoc("Second recipient document")
			case "storage bytes":
				// Charging the sender would use 400 + 400 bytes. The recipient
				// would instead use 700 + 400 bytes.
				sender, _, _ := env.join(s.owner, s.id)
				sender.write(1, strings.Repeat("a", 400))
				recipient, _, _ := env.join(s.editor, own)
				recipient.write(1, strings.Repeat("b", 700))
			}

			name := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
			path := "/api/documents/" + s.id
			expectLimit(t, s.owner.do("POST", path+"/transfer", map[string]string{"username": name}), "new owner has no room")
			s.owner.expectBody("GET", path, nil, http.StatusOK, map[string]any{"role": roleOwner})
		})
	}
}

func TestTransferIncludesSavedVersionsInSize(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	env.srv.Limits.DocumentsPerUser = 2
	env.srv.Limits.StoragePerUser = 1000
	s := env.sharedDoc()

	sender, _, _ := env.join(s.owner, s.id)
	sender.write(1, "a")
	version := s.owner.saveVersion(s.id, "Saved state", strings.Repeat("v", 400))
	own := s.editor.createDoc("Recipient document")["id"].(string)
	recipient, _, _ := env.join(s.editor, own)
	recipient.write(1, strings.Repeat("b", 700))

	// The recipient has room for the 1 live byte, but not the 400-byte version.
	name := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	path := "/api/documents/" + s.id
	body := map[string]string{"username": name}
	expectLimit(t, s.owner.do("POST", path+"/transfer", body), "new owner has no room")
	s.owner.expectBody("GET", path, nil, http.StatusOK, map[string]any{"role": roleOwner})

	// Removing only the version makes the same transfer succeed.
	s.owner.expect("DELETE", versionPath(s.id, version), nil, http.StatusNoContent)
	s.owner.expectBody("POST", path+"/transfer", body, http.StatusOK, map[string]any{"owner": name})
}

func TestTransferOwnership(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	vu := s.viewer.do("GET", "/api/me", nil).Body["username"].(string)
	path := "/api/documents/" + s.id + "/transfer"

	for _, tt := range []struct {
		name string
		c    *client
		body any
		want int
	}{
		{"editor cannot transfer", s.editor, map[string]string{"username": vu}, 403},
		{"outsider", s.outsider, map[string]string{"username": eu}, 404},
		{"to a non-member", s.owner, map[string]string{"username": "nobody_at_all"}, 404},
		{"to the owner", s.owner, map[string]string{"username": s.ownerUser.Username}, 400},
		{"no username", s.owner, map[string]string{}, 400},
	} {
		tt.c.expect("POST", path, tt.body, tt.want)
	}

	ownerWS, _, _ := env.join(s.owner, s.id)
	editorWS, _, _ := env.join(s.editor, s.id)
	viewerWS, _, _ := env.join(s.viewer, s.id)
	r := s.owner.do("POST", path, map[string]string{"username": eu})
	if r.Code != 200 || r.Body["owner"] != eu || r.Body["role"] != "editor" {
		t.Fatalf("transfer = %d %s", r.Code, r.Raw)
	}
	// Both changed roles: their sockets close; the viewer's stays.
	ownerWS.expectClose(closeForbidden)
	editorWS.expectClose(closeForbidden)
	newOwner, _, _ := env.join(s.editor, s.id)
	newOwner.send(updateFrame(1, "from the new owner"))
	newOwner.expectAck(1)
	viewerWS.expectUpdate(1, "from the new owner")

	if d := s.editor.do("GET", "/api/documents/"+s.id, nil); d.Body["role"] != "owner" {
		t.Fatalf("new owner sees role %v", d.Body["role"])
	}
	if d := s.owner.do("DELETE", "/api/documents/"+s.id, nil); d.Code != 403 {
		t.Fatalf("old owner delete = %d, want 403", d.Code)
	}
	m := s.editor.do("GET", "/api/documents/"+s.id+"/members", nil).Body["members"].([]any)
	first := m[0].(map[string]any)
	if first["username"] != eu || first["role"] != "owner" {
		t.Fatalf("members after transfer: %v", m)
	}
	found := false
	for _, x := range m {
		mm := x.(map[string]any)
		if mm["username"] == s.ownerUser.Username {
			found = mm["role"] == "editor"
		}
		if mm["username"] == eu && mm["role"] != "owner" {
			t.Fatalf("new owner still listed as a member: %v", m)
		}
	}
	if !found {
		t.Fatalf("old owner is not an editor: %v", m)
	}
	// The new owner can manage the document now.
	s.editor.expect("PUT", "/api/documents/"+s.id+"/link-access", map[string]string{"role": "viewer"}, 200)
	s.owner.expect("PUT", "/api/documents/"+s.id+"/link-access", map[string]string{"role": "none"}, 403)
}

func TestMembersShowWhoAddedThemAndWhen(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	owner, ou := env.registered()
	_, guest := env.registered()
	id := owner.createDoc("Added by")["id"].(string)
	before := time.Now().Add(-time.Minute)
	if r := owner.do("PUT", "/api/documents/"+id+"/members/"+guest.Username, map[string]string{"role": "viewer"}); r.Code != 200 || r.Body["addedBy"] != ou.Username {
		t.Fatalf("invite = %d %s", r.Code, r.Raw)
	}
	list := func() []any {
		return owner.do("GET", "/api/documents/"+id+"/members", nil).Body["members"].([]any)
	}
	m := list()
	own, g := m[0].(map[string]any), m[1].(map[string]any)
	if own["addedBy"] != nil || own["addedAt"] != nil {
		t.Fatalf("owner row %v, want addedBy and addedAt null", own)
	}
	at, err := time.Parse(time.RFC3339Nano, g["addedAt"].(string))
	if g["addedBy"] != ou.Username || err != nil || at.Before(before) {
		t.Fatalf("member row %v (err %v)", g, err)
	}
	// A role change keeps who added them and when.
	owner.do("PUT", "/api/documents/"+id+"/members/"+guest.Username, map[string]string{"role": "editor"})
	g2 := list()[1].(map[string]any)
	if g2["role"] != "editor" || g2["addedAt"] != g["addedAt"] || g2["addedBy"] != ou.Username {
		t.Fatalf("after role change %v, before %v", g2, g)
	}
}

// A socket kept open on a membership change (because the link still grants
// the same role) must follow the new membership: a later link change closes
// it when the effective role changes.
func TestSocketFollowsMembershipAfterLinkChange(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)

	// Removed editor, then the link is restricted.
	{
		s := env.sharedDoc()
		eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
		setLink(t, s.owner, s.id, "editor")
		ws, _, _ := env.join(s.editor, s.id)
		if r := s.owner.do("DELETE", "/api/documents/"+s.id+"/members/"+eu, nil); r.Code != 204 {
			t.Fatalf("remove = %d %s", r.Code, r.Raw)
		}
		setLink(t, s.owner, s.id, "none")
		ws.expectClose(closeForbidden)
	}

	// Demoted editor, then the link drops to viewer.
	{
		s := env.sharedDoc()
		eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
		setLink(t, s.owner, s.id, "editor")
		ws, _, _ := env.join(s.editor, s.id)
		if r := s.owner.do("PUT", "/api/documents/"+s.id+"/members/"+eu, map[string]string{"role": "viewer"}); r.Code != 200 {
			t.Fatalf("demote = %d %s", r.Code, r.Raw)
		}
		setLink(t, s.owner, s.id, "viewer")
		ws.expectClose(closeForbidden)
		w, _, _ := env.join(s.editor, s.id)
		w.send(updateFrame(1, "viewer writing"))
		w.expectClose(closeForbidden)
		if n, _ := storedUpdates(t, s.id); n != 0 {
			t.Fatalf("%d rows stored, want 0", n)
		}
	}
}

// A pending request goes away once the requester gets access some other way,
// cannot be approved for the owner or a member, and a transfer back to a
// former owner who is still a member does not fail.
func TestAccessRequestsDoNotOutliveAccess(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	s := env.sharedDoc()
	out := s.outsider.do("GET", "/api/me", nil).Body["username"].(string)
	eu := s.editor.do("GET", "/api/me", nil).Body["username"].(string)
	base := "/api/documents/" + s.id + "/access-requests"

	s.outsider.expect("POST", base, nil, 202)
	s.owner.expect("PUT", "/api/documents/"+s.id+"/members/"+out, map[string]string{"role": "editor"}, 200)
	if r := s.owner.do("GET", base, nil); len(r.Body["requests"].([]any)) != 0 {
		t.Fatalf("request survived the invite: %s", r.Raw)
	}

	// A request left over from before the membership (written directly, as a
	// race between request and invite could) cannot demote the member.
	if _, err := testDB(t).Exec(context.Background(),
		"INSERT INTO access_requests (doc_id, user_id) SELECT $1::uuid, id FROM users WHERE username = $2", s.id, out); err != nil {
		t.Fatal(err)
	}
	r := s.owner.do("POST", base+"/"+out+"/approve", map[string]string{"role": "viewer"})
	if r.Code != 409 || r.Body["error"] == nil {
		t.Fatalf("approve for a member = %d %s, want 409", r.Code, r.Raw)
	}
	if r := s.outsider.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != "editor" {
		t.Fatalf("member role = %v, want editor", r.Body["role"])
	}

	// Transfer to the requester: their request is gone, and a stale one
	// cannot be self-approved.
	if _, err := testDB(t).Exec(context.Background(),
		"INSERT INTO access_requests (doc_id, user_id) SELECT $1::uuid, id FROM users WHERE username = $2 ON CONFLICT DO NOTHING", s.id, out); err != nil {
		t.Fatal(err)
	}
	s.owner.expect("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": out}, 200)
	if r := s.outsider.do("GET", base, nil); len(r.Body["requests"].([]any)) != 0 {
		t.Fatalf("new owner's own request survived the transfer: %s", r.Raw)
	}
	if _, err := testDB(t).Exec(context.Background(),
		"INSERT INTO access_requests (doc_id, user_id) SELECT $1::uuid, id FROM users WHERE username = $2", s.id, out); err != nil {
		t.Fatal(err)
	}
	s.outsider.expect("POST", base+"/"+out+"/approve", map[string]string{"role": "viewer"}, 409)
	m := s.outsider.do("GET", "/api/documents/"+s.id+"/members", nil).Body["members"].([]any)
	for _, x := range m[1:] {
		if x.(map[string]any)["username"] == out {
			t.Fatalf("owner also listed as a member: %v", m)
		}
	}

	// The old owner is a member again; making them a member a second time
	// on the next transfer must not fail.
	if _, err := testDB(t).Exec(context.Background(),
		"INSERT INTO doc_members (doc_id, user_id, role) SELECT $1::uuid, id, 'viewer' FROM users WHERE username = $2 ON CONFLICT DO NOTHING", s.id, out); err != nil {
		t.Fatal(err)
	}
	s.outsider.expect("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": eu}, 200)
	if r := s.outsider.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != "editor" {
		t.Fatalf("previous owner role = %v, want editor", r.Body["role"])
	}
}
