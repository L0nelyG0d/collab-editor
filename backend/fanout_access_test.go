package main

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Access changes across pods (#185): the REST call goes to server A, the
// affected sockets are on server B.

// accessCloseMax is the most an access change may take to close a socket
// on the other pod (the acceptance criterion of #185).
const accessCloseMax = time.Second

// isAccessPayload: the payload carries an access item (any line of kind d,
// m, l or k after the header).
func isAccessPayload(payload string) bool {
	for _, k := range []string{"\nd ", "\nm ", "\nl ", "\nk "} {
		if strings.Contains(payload, k) {
			return true
		}
	}
	return false
}

// dropAccess is an onReceive hook that drops every payload with an access
// item while on is set, counting them.
type dropAccess struct {
	on      atomic.Bool
	dropped atomic.Int32
}

func (d *dropAccess) hook(payload string) bool {
	if d.on.Load() && isAccessPayload(payload) {
		d.dropped.Add(1)
		return false
	}
	return true
}

// closedWithin reads w until it closes, checks the code and returns how
// long it took from start.
func closedWithin(t *testing.T, w *wsClient, code websocket.StatusCode, start time.Time) time.Duration {
	t.Helper()
	w.expectClose(code)
	return time.Since(start)
}

func username(c *client) string {
	return c.do("GET", "/api/me", nil).Body["username"].(string)
}

// accessCase is one access change made through server A.
type accessCase struct {
	name string
	// setup runs before the sockets open (through A); it returns the
	// client whose socket on B must close.
	setup func(t *testing.T, s sharedDoc) *client
	// change commits the access change through A.
	change func(t *testing.T, s sharedDoc)
	code   websocket.StatusCode
	// then checks what the affected user may do afterwards, on B.
	then func(t *testing.T, a, b *testEnv, s sharedDoc)
	// stays is a user whose socket on B keeps its role (default the viewer).
	stays func(s sharedDoc) *client
}

func (tc accessCase) staying(s sharedDoc) *client {
	if tc.stays != nil {
		return tc.stays(s)
	}
	return s.viewer
}

func expectOK(t *testing.T, r response) {
	t.Helper()
	if r.Code/100 != 2 {
		t.Fatalf("= %d %s", r.Code, r.Raw)
	}
}

var accessCases = []accessCase{
	{
		name:  "editor removed",
		setup: func(_ *testing.T, s sharedDoc) *client { return s.editor },
		change: func(t *testing.T, s sharedDoc) {
			expectOK(t, s.owner.do("DELETE", "/api/documents/"+s.id+"/members/"+username(s.editor), nil))
		},
		code: closeForbidden,
		then: func(t *testing.T, _, b *testEnv, s sharedDoc) {
			if _, res, err := b.dial(s.editor, s.id); err == nil || res == nil || res.StatusCode != 404 {
				t.Fatalf("removed editor reconnects: %v %v", err, res)
			}
		},
	},
	{
		name:  "editor demoted to viewer",
		setup: func(_ *testing.T, s sharedDoc) *client { return s.editor },
		change: func(t *testing.T, s sharedDoc) {
			expectOK(t, s.owner.do("PUT", "/api/documents/"+s.id+"/members/"+username(s.editor), map[string]string{"role": "viewer"}))
		},
		code: closeForbidden,
		then: func(t *testing.T, a, b *testEnv, s sharedDoc) {
			// Reconnects as a viewer: reads, cannot write.
			w, _, _ := b.join(s.editor, s.id)
			owner, _, _ := a.join(s.owner, s.id)
			owner.send(updateFrame(1, "after demotion"))
			seq := owner.expectAck(1)
			w.expectUpdate(seq, "after demotion")
			w.send(updateFrame(1, "viewer writing"))
			w.expectClose(closeForbidden)
		},
	},
	{
		name: "link access changed",
		setup: func(t *testing.T, s sharedDoc) *client {
			expectOK(t, setLink(t, s.owner, s.id, "editor"))
			return s.outsider // a link visitor
		},
		change: func(t *testing.T, s sharedDoc) { expectOK(t, setLink(t, s.owner, s.id, "none")) },
		code:   closeForbidden,
		// The viewer was an editor through the link too; the editor keeps
		// its own role.
		stays: func(s sharedDoc) *client { return s.editor },
		then: func(t *testing.T, _, b *testEnv, s sharedDoc) {
			if _, res, err := b.dial(s.outsider, s.id); err == nil || res == nil || res.StatusCode != 404 {
				t.Fatalf("visitor reconnects after the link was restricted: %v %v", err, res)
			}
		},
	},
	{
		name:  "ownership transferred",
		setup: func(_ *testing.T, s sharedDoc) *client { return s.editor },
		change: func(t *testing.T, s sharedDoc) {
			expectOK(t, s.owner.do("POST", "/api/documents/"+s.id+"/transfer", map[string]string{"username": username(s.editor)}))
		},
		code: closeForbidden,
		then: func(t *testing.T, _, b *testEnv, s sharedDoc) {
			w, _, _ := b.join(s.editor, s.id) // now the owner
			w.send(updateFrame(1, "from the new owner"))
			w.expectAck(1)
		},
	},
	{
		name:  "document deleted",
		setup: func(_ *testing.T, s sharedDoc) *client { return s.editor },
		change: func(t *testing.T, s sharedDoc) {
			expectOK(t, s.owner.do("DELETE", "/api/documents/"+s.id, nil))
		},
		code: closeNotFound,
		then: func(t *testing.T, _, b *testEnv, s sharedDoc) {
			if _, res, err := b.dial(s.editor, s.id); err == nil || res == nil || res.StatusCode != 404 {
				t.Fatalf("reconnects to a deleted document: %v %v", err, res)
			}
		},
	},
}

// An access change made through server A closes the affected socket on
// server B within a second, with 4403 (4404 for a deletion); a socket that
// keeps its role stays open, and the affected user reconnects with the new
// role, or cannot.
func TestFanoutAccessChangeClosesOnEveryPod(t *testing.T) {
	t.Parallel()
	for _, tc := range accessCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, b, _, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{})
			s := a.sharedDoc()
			affected := tc.setup(t, s)
			w, _, _ := b.join(affected, s.id)
			kept, _, _ := b.join(tc.staying(s), s.id) // keeps its role
			var ownerOnB *wsClient
			if tc.name == "ownership transferred" {
				ownerOnB, _, _ = b.join(s.owner, s.id) // the old owner becomes an editor
			}
			start := time.Now()
			tc.change(t, s)
			took := closedWithin(t, w, tc.code, start)
			if took > accessCloseMax {
				t.Fatalf("closed after %v, want within %v", took, accessCloseMax)
			}
			t.Logf("socket on the other pod closed %v after the REST call started", took)
			if ownerOnB != nil {
				ownerOnB.expectClose(closeForbidden)
			}
			if tc.code == closeNotFound {
				kept.expectClose(closeNotFound)
			} else {
				// The other user kept its role: still joined on B.
				writer, _, _ := a.join(ownerAfter(s, tc.name), s.id)
				writer.send(updateFrame(9, "still here"))
				writer.expectAck(9)
				kept.expectUpdate(1, "still here")
			}
			tc.then(t, a, b, s)
		})
	}
}

// ownerAfter returns the client that owns s after the access case name.
func ownerAfter(s sharedDoc, name string) *client {
	if name == "ownership transferred" {
		return s.editor
	}
	return s.owner
}

// With the access event dropped on purpose on server B, the database still
// decides: the affected user's next UPDATE is refused with 4403 (4404 for a
// deletion) and not stored.
func TestFanoutDroppedAccessEventStillRefusesWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range accessCases {
		if tc.name == "ownership transferred" {
			continue // the affected users may still write: one as owner, one as editor
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			drop := &dropAccess{}
			drop.on.Store(true)
			a, b, fa, _ := fanoutPair(t, fanoutOpts{}, fanoutOpts{onReceive: drop.hook})
			s := a.sharedDoc()
			affected := tc.setup(t, s)
			w, _, _ := b.join(affected, s.id)
			sent := fa.stats.published.Load()
			tc.change(t, s)
			waitForFanout(t, "the access event dropped on B", func() bool { return drop.dropped.Load() > 0 })
			if fa.stats.published.Load() == sent {
				t.Fatal("A published no access event")
			}
			w.send(updateFrame(1, "after losing access"))
			w.expectClose(tc.code)
			if n, last := storedUpdates(t, s.id); n != 0 || last != 0 {
				t.Fatalf("%d rows stored, last seq %d; want none", n, last)
			}
		})
	}
}

// After a forced reconnect of B's listener (events may have been lost
// meanwhile), each room on B re-reads the roles of its sockets and closes
// those that changed; the others stay open.
func TestFanoutListenerReconnectRechecksRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range accessCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			drop := &dropAccess{}
			drop.on.Store(true)
			a, b, _, fb := fanoutPair(t, fanoutOpts{}, fanoutOpts{onReceive: drop.hook})
			s := a.sharedDoc()
			affected := tc.setup(t, s)
			w, _, _ := b.join(affected, s.id)
			kept, _, _ := b.join(tc.staying(s), s.id)
			tc.change(t, s)
			waitForFanout(t, "the access event dropped on B", func() bool { return drop.dropped.Load() > 0 })
			checks := b.srv.hub.stats.roleChecks.Load()

			old := fb.listenPID.Load()
			if _, err := testDB(t).Exec(context.Background(), "SELECT pg_terminate_backend($1)", old); err != nil {
				t.Fatal(err)
			}
			waitForFanout(t, "the listener back", func() bool { p := fb.listenPID.Load(); return p != 0 && p != old })
			w.expectClose(tc.code)
			if b.srv.hub.stats.roleChecks.Load() == checks {
				t.Fatal("closed without a role recheck")
			}
			if tc.code == closeNotFound {
				kept.expectClose(closeNotFound)
				return
			}
			writer, _, _ := a.join(ownerAfter(s, tc.name), s.id)
			writer.send(updateFrame(1, "still here"))
			writer.expectAck(1)
			kept.expectUpdate(1, "still here")
		})
	}
}

const accessTestDoc = "00000000-0000-0000-0000-000000000001"

// accessTestItems: one access item of each shape.
var accessTestItems = []fanoutItem{
	{kind: fanCloseDoc, doc: accessTestDoc, acc: &accessEvent{code: closeNotFound}},
	{kind: fanCloseUser, doc: accessTestDoc, acc: &accessEvent{user: 42, keep: roleViewer, memberRole: roleViewer, reason: "role changed"}},
	{kind: fanCloseUser, doc: accessTestDoc, acc: &accessEvent{user: 7, keep: "", memberRole: "", reason: "access removed"}},
	{kind: fanLink, doc: accessTestDoc, acc: &accessEvent{link: ""}},
	{kind: fanLink, doc: accessTestDoc, acc: &accessEvent{link: roleEditor}},
}

// takeItems takes pub's pending payloads, opens them as sub and decodes
// them; it also returns the access documents take reported.
func takeItems(t *testing.T, pub, sub *pgFanout) ([]fanoutItem, []string) {
	t.Helper()
	payloads, _, docs := pub.take()
	var got []fanoutItem
	for _, p := range payloads {
		body, _, ok := sub.open(p)
		if !ok {
			t.Fatal("payload refused")
		}
		got = append(got, decodeFanout(body)...)
	}
	return got, docs
}

// Access items survive the payload round trip, and a failed flush keeps
// them as rechecks of their documents.
func TestFanoutAccessPayloads(t *testing.T) {
	t.Parallel()
	pub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	sub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	for _, it := range accessTestItems {
		pub.publishAccess(it)
	}
	got, docs := takeItems(t, pub, sub)
	if len(got) != len(accessTestItems) || len(docs) != len(accessTestItems) {
		t.Fatalf("decoded %d items of %d, access documents %v", len(got), len(accessTestItems), docs)
	}
	for i, it := range got {
		want := accessTestItems[i]
		if it.kind != want.kind || it.doc != want.doc || *it.acc != *want.acc {
			t.Fatalf("item %d: %c %+v, sent %c %+v", i, it.kind, it.acc, want.kind, want.acc)
		}
	}

	// A failed flush: the changes come back as rechecks of their document.
	pub.requeue(nil, docs)
	got, docs = takeItems(t, pub, sub)
	if len(got) != 1 || got[0].kind != fanRecheck || got[0].doc != accessTestDoc || len(docs) != 1 {
		t.Fatalf("after requeue: %+v, documents %v", got, docs)
	}
}

// Malformed access lines are refused.
func TestFanoutAccessMalformedLines(t *testing.T) {
	t.Parallel()
	doc := accessTestDoc
	for _, line := range []string{
		"d " + doc + " 1001", // not an application close code
		"d " + doc,           // no code
		"m " + doc + " x viewer - changed",
		"m " + doc + " 1 admin - changed",  // not a role
		"m " + doc + " 1 viewer - deleted", // unknown reason
		"m " + doc + " 1 viewer -",         // missing field
		"l " + doc + " owner",              // a link never grants owner
		"l " + doc + " editor extra",
		"k " + doc + " 1",
	} {
		if items := decodeFanout(line + "\n"); len(items) != 0 {
			t.Errorf("%q decoded as %+v", line, items)
		}
	}
}

// Past fanoutAccessMax pending lines, a change becomes one recheck per
// document.
func TestFanoutAccessPendingIsBounded(t *testing.T) {
	t.Parallel()
	pub := newPGFanout(nil, "", time.Millisecond, nil, testSecret)
	for range fanoutAccessMax + 10 {
		pub.publishAccess(accessTestItems[1])
	}
	if len(pub.access) != fanoutAccessMax || len(pub.rechecks) != 1 {
		t.Fatalf("%d lines, %d rechecks", len(pub.access), len(pub.rechecks))
	}
}
