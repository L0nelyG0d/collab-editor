package main

import (
	"context"
	"net/http"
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
	if r := s.owner.do("GET", path, nil); r.Body["linkRole"] != nil || r.Body["viaLink"] != false {
		t.Fatalf("new document: linkRole %v viaLink %v, want null and false", r.Body["linkRole"], r.Body["viaLink"])
	}
	if r := s.outsider.do("GET", path, nil); r.Code != 404 {
		t.Fatalf("outsider on a restricted document = %d, want 404", r.Code)
	}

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
	r = s.outsider.do("GET", path, nil)
	if r.Code != 200 || r.Body["role"] != "viewer" || r.Body["viaLink"] != true || r.Body["linkRole"] != "viewer" {
		t.Fatalf("outsider with a viewer link = %d %s", r.Code, r.Raw)
	}
	if r := s.outsider.do("GET", "/api/documents", nil); len(r.Body["documents"].([]any)) != 0 {
		t.Fatalf("a link visitor's list shows the document: %s", r.Raw)
	}
	if r := s.outsider.do("PATCH", path, map[string]string{"title": "x"}); r.Code != 403 {
		t.Fatalf("link viewer rename = %d, want 403", r.Code)
	}
	if r := s.outsider.do("POST", path+"/versions", map[string]string{"name": "v", "state": "AQ=="}); r.Code != 403 {
		t.Fatalf("link viewer save version = %d, want 403", r.Code)
	}
	if r := s.outsider.do("GET", path+"/members", nil); r.Code != 200 {
		t.Fatalf("link viewer lists members = %d, want 200", r.Code)
	}
	// No anonymous access, link or not.
	if r := env.client().do("GET", path, nil); r.Code != 401 {
		t.Fatalf("anonymous = %d, want 401", r.Code)
	}

	// An editor link lets the outsider edit, and lifts a viewer member too
	// (the most permissive role wins).
	setLink(t, s.owner, s.id, "editor")
	if r := s.outsider.do("PATCH", path, map[string]string{"title": "Renamed via link"}); r.Code != 200 {
		t.Fatalf("link editor rename = %d %s", r.Code, r.Raw)
	}
	if r := s.outsider.do("POST", path+"/versions", map[string]string{"name": "v", "state": "AQ=="}); r.Code != 201 {
		t.Fatalf("link editor save version = %d %s", r.Code, r.Raw)
	}
	if r := s.viewer.do("GET", path, nil); r.Body["role"] != "editor" || r.Body["viaLink"] != true {
		t.Fatalf("viewer member under an editor link: %s", r.Raw)
	}
	if r := s.editor.do("GET", path, nil); r.Body["role"] != "editor" || r.Body["viaLink"] != false {
		t.Fatalf("editor member under an editor link: %s", r.Raw)
	}
	// Owner-only actions stay owner-only.
	if r := s.outsider.do("DELETE", path, nil); r.Code != 403 {
		t.Fatalf("link editor delete = %d, want 403", r.Code)
	}

	// Back to restricted: the outsider is out again.
	if r := setLink(t, s.owner, s.id, "none"); r.Code != 200 || r.Body["linkRole"] != nil {
		t.Fatalf("restrict = %d %s", r.Code, r.Raw)
	}
	if r := s.outsider.do("GET", path, nil); r.Code != 404 {
		t.Fatalf("outsider after restricting = %d, want 404", r.Code)
	}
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

	if r := env.client().do("POST", base, nil); r.Code != 401 {
		t.Fatalf("anonymous request = %d, want 401", r.Code)
	}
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
		if r := c.do("POST", base, nil); r.Code != http.StatusAccepted {
			t.Fatalf("member request = %d, want 202", r.Code)
		}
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
	if r := s.editor.do("GET", base, nil); r.Code != 403 {
		t.Fatalf("editor list = %d, want 403", r.Code)
	}
	if r := asker.do("GET", base, nil); r.Code != 404 {
		t.Fatalf("asker list = %d, want 404", r.Code)
	}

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
		if r := tt.c.do("POST", base+"/"+tt.user+"/approve", map[string]string{"role": tt.role}); r.Code != tt.want {
			t.Fatalf("%s = %d %s, want %d", tt.name, r.Code, r.Raw, tt.want)
		}
	}
	r = s.owner.do("POST", base+"/"+au.Username+"/approve", map[string]string{"role": "viewer"})
	if r.Code != 200 || r.Body["username"] != au.Username || r.Body["role"] != "viewer" || r.Body["addedBy"] != s.ownerUser.Username {
		t.Fatalf("approve = %d %s", r.Code, r.Raw)
	}
	if d := asker.do("GET", "/api/documents/"+s.id, nil); d.Code != 200 || d.Body["role"] != "viewer" || d.Body["viaLink"] != false {
		t.Fatalf("approved user sees %d %s", d.Code, d.Raw)
	}

	// Deny.
	if r := s.owner.do("DELETE", base+"/"+otherU.Username, nil); r.Code != http.StatusNoContent {
		t.Fatalf("deny = %d %s", r.Code, r.Raw)
	}
	if r := s.owner.do("DELETE", base+"/"+otherU.Username, nil); r.Code != 404 {
		t.Fatalf("deny again = %d, want 404", r.Code)
	}
	if r := other.do("GET", "/api/documents/"+s.id, nil); r.Code != 404 {
		t.Fatalf("denied user = %d, want 404", r.Code)
	}
	if r := s.owner.do("GET", base, nil); len(r.Body["requests"].([]any)) != 0 {
		t.Fatalf("requests left: %s", r.Raw)
	}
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
		if r := tt.c.do("POST", path, tt.body); r.Code != tt.want {
			t.Fatalf("%s = %d %s, want %d", tt.name, r.Code, r.Raw, tt.want)
		}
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
	if r := s.editor.do("PUT", "/api/documents/"+s.id+"/link-access", map[string]string{"role": "viewer"}); r.Code != 200 {
		t.Fatalf("new owner sets link = %d", r.Code)
	}
	if r := s.owner.do("PUT", "/api/documents/"+s.id+"/link-access", map[string]string{"role": "none"}); r.Code != 403 {
		t.Fatalf("old owner sets link = %d, want 403", r.Code)
	}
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

	if r := s.outsider.do("POST", base, nil); r.Code != 202 {
		t.Fatalf("request = %d", r.Code)
	}
	if r := s.owner.do("PUT", "/api/documents/"+s.id+"/members/"+out, map[string]string{"role": "editor"}); r.Code != 200 {
		t.Fatalf("invite = %d", r.Code)
	}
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
	if r := s.owner.do("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": out}); r.Code != 200 {
		t.Fatalf("transfer = %d %s", r.Code, r.Raw)
	}
	if r := s.outsider.do("GET", base, nil); len(r.Body["requests"].([]any)) != 0 {
		t.Fatalf("new owner's own request survived the transfer: %s", r.Raw)
	}
	if _, err := testDB(t).Exec(context.Background(),
		"INSERT INTO access_requests (doc_id, user_id) SELECT $1::uuid, id FROM users WHERE username = $2", s.id, out); err != nil {
		t.Fatal(err)
	}
	if r := s.outsider.do("POST", base+"/"+out+"/approve", map[string]string{"role": "viewer"}); r.Code != 409 {
		t.Fatalf("self-approve = %d %s, want 409", r.Code, r.Raw)
	}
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
	if r := s.outsider.do("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": eu}); r.Code != 200 {
		t.Fatalf("second transfer = %d %s", r.Code, r.Raw)
	}
	if r := s.outsider.do("GET", "/api/documents/"+s.id, nil); r.Body["role"] != "editor" {
		t.Fatalf("previous owner role = %v, want editor", r.Body["role"])
	}
}
