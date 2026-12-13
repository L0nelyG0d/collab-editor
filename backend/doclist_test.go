package main

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

// seedDocs inserts n documents owned by ownerID directly (past the per-user
// document limit) with updated_at spread around base, some of them tied, and
// returns their ids.
func seedDocs(t *testing.T, ownerID int64, prefix string, n int, base time.Time) []string {
	t.Helper()
	var ids []string
	for i := range n {
		// Each document i%5 == 1 shares updated_at and created_at with the one
		// before it, so the id breaks the tie.
		step := i
		if i%5 == 1 {
			step--
		}
		at := base.Add(-time.Duration(step) * time.Minute)
		var id string
		err := testDB(t).QueryRow(context.Background(),
			`INSERT INTO documents (owner_id, title, created_at, updated_at) VALUES ($1, $2, $3, $3) RETURNING id::text`,
			ownerID, prefix+" "+time.Duration(i).String(), at).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// unpagedOrder is the list order before paging (#179): the old query, which
// is the reference for the paged one.
func unpagedOrder(t *testing.T, userID int64, q string) []string {
	t.Helper()
	rows, err := testDB(t).Query(context.Background(),
		`SELECT d.id::text FROM documents d
		LEFT JOIN doc_members m ON m.doc_id = d.id AND m.user_id = $1
		WHERE (d.owner_id = $1 OR m.user_id IS NOT NULL) AND d.trashed_at IS NULL
			AND d.title ILIKE '%' || $2 || '%' ESCAPE '\'
		ORDER BY d.updated_at DESC, d.created_at DESC, d.id`, userID, likeEscaper.Replace(q))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// pageIDs returns the ids of one page and its next_cursor ("" when absent).
func pageIDs(t *testing.T, r response) ([]string, string) {
	t.Helper()
	if r.Code != 200 {
		t.Fatalf("list = %d %s", r.Code, r.Raw)
	}
	var ids []string
	for _, d := range r.Body["documents"].([]any) {
		ids = append(ids, d.(map[string]any)["id"].(string))
	}
	next, _ := r.Body["next_cursor"].(string)
	if _, present := r.Body["next_cursor"]; present && next == "" {
		t.Fatalf("next_cursor is present but empty: %s", r.Raw)
	}
	return ids, next
}

// walk follows next_cursor from path until the last page and returns every
// id in order plus the size of each page.
func walk(t *testing.T, c *client, path string) ([]string, []int) {
	t.Helper()
	var all []string
	var sizes []int
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	ids, next := pageIDs(t, c.do("GET", path, nil))
	for {
		all = append(all, ids...)
		sizes = append(sizes, len(ids))
		if next == "" {
			return all, sizes
		}
		if len(sizes) > 50 {
			t.Fatal("paging does not end")
		}
		ids, next = pageIDs(t, c.do("GET", path+sep+"cursor="+url.QueryEscape(next), nil))
	}
}

func TestListDocumentsPaging(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	me, u := env.registered()
	_, other := env.registered()
	base := time.Now().Add(-24 * time.Hour).Truncate(time.Minute)

	seedDocs(t, u.ID, "Mine", 70, base)
	for _, id := range seedDocs(t, other.ID, "Shared", 50, base.Add(30*time.Second)) {
		addMember(t, id, u.ID, roleEditor)
	}
	// Not listed: someone else's document, one reached only by link, and a trashed one.
	notShared := seedDocs(t, other.ID, "Not shared", 1, base)[0]
	byLink := seedDocs(t, other.ID, "By link", 1, base)[0]
	setLinkRoleSQL(t, byLink, roleEditor)
	trashed := seedDocs(t, u.ID, "Trashed", 1, base)[0]
	if _, err := testDB(t).Exec(context.Background(), `UPDATE documents SET trashed_at = now() WHERE id = $1::uuid`, trashed); err != nil {
		t.Fatal(err)
	}

	want := unpagedOrder(t, u.ID, "")
	if len(want) != 120 {
		t.Fatalf("reference list has %d documents, want 120", len(want))
	}
	got, sizes := walk(t, me, "/api/documents")
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("paged list differs from the unpaged order:\n got %v\nwant %v", got, want)
	}
	if len(sizes) != 3 || sizes[0] != 50 || sizes[1] != 50 || sizes[2] != 20 {
		t.Fatalf("page sizes = %v, want [50 50 20]", sizes)
	}
	for _, id := range []string{notShared, byLink, trashed} {
		if strings.Contains(strings.Join(got, ","), id) {
			t.Errorf("document %s is listed but must not be", id)
		}
	}
	checkOtherPageSizes(t, me, want)
}

// checkOtherPageSizes walks the 120-document list with other limits.
func checkOtherPageSizes(t *testing.T, me *client, want []string) {
	t.Helper()
	// Other page sizes give the same sequence; limit=100 is the largest.
	if got, sizes := walk(t, me, "/api/documents?limit=7"); strings.Join(got, ",") != strings.Join(want, ",") || len(sizes) != 18 {
		t.Errorf("limit=7: %d pages, same order %v", len(sizes), strings.Join(got, ",") == strings.Join(want, ","))
	}
	if _, sizes := walk(t, me, "/api/documents?limit=100"); len(sizes) != 2 || sizes[0] != 100 {
		t.Errorf("limit=100 pages = %v, want [100 20]", sizes)
	}
	// Exactly one page: no next_cursor.
	if _, next := pageIDs(t, me.do("GET", "/api/documents?limit=100&q=Shared", nil)); next != "" {
		t.Errorf("a single page carries next_cursor %q", next)
	}
}

func TestListDocumentsPagingSearchAndTrash(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	me, u := env.registered()
	base := time.Now().Add(-time.Hour).Truncate(time.Minute)
	seedDocs(t, u.ID, "Alpha", 12, base)
	seedDocs(t, u.ID, "Beta", 5, base)
	ids := seedDocs(t, u.ID, "Old", 9, base)
	for i, id := range ids {
		// Distinct trash times except the last two, which tie.
		at := base.Add(time.Duration(i) * time.Second)
		if i == 8 {
			at = base.Add(7 * time.Second)
		}
		if _, err := testDB(t).Exec(context.Background(), `UPDATE documents SET trashed_at = $2 WHERE id = $1::uuid`, id, at); err != nil {
			t.Fatal(err)
		}
	}

	got, sizes := walk(t, me, "/api/documents?q=alpha&limit=5")
	if strings.Join(got, ",") != strings.Join(unpagedOrder(t, u.ID, "alpha"), ",") || len(sizes) != 3 {
		t.Errorf("search pages %v do not follow the unpaged search order", sizes)
	}

	r := testDB(t)
	rows, err := r.Query(context.Background(), `SELECT id::text FROM documents WHERE owner_id = $1 AND trashed_at IS NOT NULL ORDER BY trashed_at DESC, id`, u.ID)
	if err != nil {
		t.Fatal(err)
	}
	var wantTrash []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		wantTrash = append(wantTrash, id)
	}
	rows.Close()
	got, sizes = walk(t, me, "/api/documents?trashed=1&limit=4")
	if strings.Join(got, ",") != strings.Join(wantTrash, ",") || len(sizes) != 3 {
		t.Errorf("trash pages %v: got %v, want %v", sizes, got, wantTrash)
	}
}

func TestListDocumentsPagingRejects(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	me, u := env.registered()
	other, ou := env.registered()
	seedDocs(t, u.ID, "Mine", 3, time.Now())
	seedDocs(t, ou.ID, "Theirs", 3, time.Now())
	_, cursor := pageIDs(t, me.do("GET", "/api/documents?limit=1", nil))
	_, searchCursor := pageIDs(t, me.do("GET", "/api/documents?limit=1&q=Mine", nil))
	_, theirs := pageIDs(t, other.do("GET", "/api/documents?limit=1", nil))
	if cursor == "" || searchCursor == "" || theirs == "" {
		t.Fatal("expected a next_cursor on each first page")
	}
	key, sig, _ := strings.Cut(cursor, ".")
	flip := func(s string) string {
		if s[0] == 'A' {
			return "B" + s[1:]
		}
		return "A" + s[1:]
	}

	for _, tc := range []struct{ name, query string }{
		{"limit=0", "limit=0"},
		{"limit=101", "limit=101"},
		{"limit=abc", "limit=abc"},
		{"limit=-1", "limit=-1"},
		{"limit empty", "limit="},
		{"limit=05", "limit=05"},
		{"empty cursor", "cursor="},
		{"garbage cursor", "cursor=abc"},
		{"forged key", "cursor=" + url.QueryEscape(flip(key)+"."+sig)},
		{"forged signature", "cursor=" + url.QueryEscape(key+"."+flip(sig))},
		{"another user's cursor", "cursor=" + url.QueryEscape(theirs)},
		{"a cursor for another search", "cursor=" + url.QueryEscape(searchCursor)},
		{"a documents cursor in the trash", "trashed=1&cursor=" + url.QueryEscape(cursor)},
		// #208: PostgreSQL refuses these bytes in text (SQLSTATE 22021).
		{"q with a NUL byte", "q=a%00b"},
		{"q of a NUL byte", "q=%00"},
		{"q of invalid UTF-8", "q=%FF"},
		{"q with a NUL byte in the trash", "trashed=1&q=%00"},
		{"q of invalid UTF-8 in the trash", "trashed=1&q=caf%C3"},
	} {
		if r := me.do("GET", "/api/documents?"+tc.query, nil); r.Code != 400 {
			t.Errorf("%s = %d %s, want 400", tc.name, r.Code, r.Raw)
		}
	}
	// The genuine cursor works.
	if r := me.do("GET", "/api/documents?limit=1&cursor="+url.QueryEscape(cursor), nil); r.Code != 200 {
		t.Errorf("own cursor = %d %s", r.Code, r.Raw)
	}
}

// Keyset paging follows the sort key, not a snapshot: a document edited
// between two page requests moves to the top. One already shown is not shown
// again; one not yet reached is skipped by this walk and shows on the next
// load from the top (documented in plan.md).
func TestListDocumentsPagingEditBetweenPages(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	me, u := env.registered()
	ids := seedDocs(t, u.ID, "Doc", 6, time.Now().Add(-time.Hour).Truncate(time.Minute))
	order := unpagedOrder(t, u.ID, "")

	first, next := pageIDs(t, me.do("GET", "/api/documents?limit=3", nil))
	if strings.Join(first, ",") != strings.Join(order[:3], ",") {
		t.Fatalf("first page = %v, want %v", first, order[:3])
	}
	// Edit one document already shown and one not yet reached.
	shown, ahead := order[1], order[4]
	for _, id := range []string{shown, ahead} {
		if r := me.do("PATCH", "/api/documents/"+id, map[string]string{"title": "Edited"}); r.Code != 200 {
			t.Fatalf("rename = %d", r.Code)
		}
	}
	rest, _ := walk(t, me, "/api/documents?limit=3&cursor="+url.QueryEscape(next))
	seen := map[string]int{}
	for _, id := range append(first, rest...) {
		seen[id]++
	}
	for _, id := range ids {
		switch {
		case seen[id] > 1:
			t.Errorf("document %s listed %d times", id, seen[id])
		case id == ahead:
			if seen[id] != 0 {
				t.Errorf("the document edited ahead of the cursor was listed; keyset order moves it before the cursor")
			}
		case seen[id] != 1:
			t.Errorf("document %s missing from the walk", id)
		}
	}
	// A fresh load starts from the top and shows both edits first.
	top, _ := pageIDs(t, me.do("GET", "/api/documents?limit=2", nil))
	if top[0] != ahead || top[1] != shown {
		t.Errorf("fresh first page = %v, want the edited %s, %s", top, ahead, shown)
	}
}

// #207: the members branch of the list query stays an index walk (the
// caller's memberships, then each document by its primary key) for a caller
// with thousands of memberships, on every kind of page. The query used to
// join all memberships to documents and switch to a sequential scan of
// documents from about 2,000 memberships on.
func TestListDocumentsPlanStaysIndexed(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	_, owner := env.registered()
	me, u := env.registered()
	ctx := context.Background()
	db := testDB(t)
	// Inserted directly, past the membership limit: users who had more before
	// the limit keep them.
	if _, err := db.Exec(ctx, `WITH d AS (
			INSERT INTO documents (owner_id, title, updated_at)
			SELECT $1, 'Shared ' || g, now() - g * interval '1 second' FROM generate_series(1, 3000) g
			RETURNING id)
		INSERT INTO doc_members (doc_id, user_id, role) SELECT id, $2, 'viewer' FROM d`, owner.ID, u.ID); err != nil {
		t.Fatal(err)
	}
	seedDocs(t, u.ID, "Mine", 3, time.Now())
	if _, err := db.Exec(ctx, "ANALYZE documents, doc_members, users"); err != nil {
		t.Fatal(err)
	}
	ids, raw := pageIDs(t, me.do("GET", "/api/documents", nil))
	if len(ids) != defaultListLimit || raw == "" {
		t.Fatalf("first page has %d documents, next_cursor %q", len(ids), raw)
	}
	first := listQuery{userID: u.ID, limit: defaultListLimit}
	after, err := env.srv.decodeListCursor(raw, first)
	if err != nil {
		t.Fatal(err)
	}
	search := listQuery{userID: u.ID, limit: defaultListLimit, q: "Shared 2"}
	next := first
	next.after = &after
	for name, lq := range map[string]listQuery{"first page": first, "cursor page": next, "search": search} {
		sql, args := listSQL(lq)
		var plan []byte
		if err := db.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+sql, args...).Scan(&plan); err != nil {
			t.Fatal(err)
		}
		var nodes []map[string]any
		if err := json.Unmarshal(plan, &nodes); err != nil {
			t.Fatal(err)
		}
		for _, n := range planNodes(nodes[0]["Plan"].(map[string]any)) {
			if n["Node Type"] == "Seq Scan" && n["Relation Name"] == "documents" {
				t.Errorf("%s: the plan scans documents sequentially:\n%s", name, plan)
				break
			}
		}
	}
}

// planNodes flattens an EXPLAIN (FORMAT JSON) plan node and its children.
func planNodes(n map[string]any) []map[string]any {
	out := []map[string]any{n}
	children, _ := n["Plans"].([]any)
	for _, c := range children {
		out = append(out, planNodes(c.(map[string]any))...)
	}
	return out
}
