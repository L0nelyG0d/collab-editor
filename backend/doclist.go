package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// List paging (#179).
const (
	defaultListLimit = 50
	maxListLimit     = 100
	listCursorLabel  = "collab-editor list cursor v1"
)

var errBadCursor = errors.New("invalid cursor")

// listQuery is one validated GET /api/documents request.
type listQuery struct {
	userID  int64
	trashed bool
	q       string // trimmed title search, "" for none
	limit   int
	after   *listCursor // nil on the first page
}

// listCursor is the keyset position after the last row of a page: the sort
// key of that row. For the documents view the key is (updatedAt, createdAt,
// id); for the trash it is (trashedAt, id) and second is unused.
type listCursor struct {
	first, second time.Time
	id            string
}

// parseListQuery reads ?trashed, ?q, ?limit and ?cursor; the error message
// is the 400 response.
func (s *Server) parseListQuery(r *http.Request, userID int64) (listQuery, string) {
	query := r.URL.Query()
	lq := listQuery{userID: userID, limit: defaultListLimit}
	switch query.Get("trashed") {
	case "", "0", "false":
	case "1", "true":
		lq.trashed = true
	default:
		return lq, "trashed must be 1 or 0"
	}
	lq.q = strings.TrimSpace(query.Get("q"))
	// PostgreSQL text refuses NUL bytes and invalid UTF-8 (SQLSTATE 22021).
	if !utf8.ValidString(lq.q) || strings.ContainsRune(lq.q, 0) {
		return lq, "search must be valid UTF-8 text without NUL characters"
	}
	if utf8.RuneCountInString(lq.q) > maxSearch {
		return lq, "search is limited to 100 characters"
	}
	if v, ok := query["limit"]; ok {
		n, err := strconv.Atoi(v[0])
		if err != nil || n < 1 || n > maxListLimit || strconv.Itoa(n) != v[0] {
			return lq, "limit must be a whole number from 1 to 100"
		}
		lq.limit = n
	}
	if v, ok := query["cursor"]; ok {
		c, err := s.decodeListCursor(v[0], lq)
		if err != nil {
			return lq, "cursor is invalid or belongs to another listing; start again without it"
		}
		lq.after = &c
	}
	return lq, ""
}

// listCursorKey derives the cursor signing key from JWT_SECRET, so the raw
// secret is never used for two purposes.
func (s *Server) listCursorKey() []byte {
	m := hmac.New(sha256.New, s.JWTSecret)
	m.Write([]byte(listCursorLabel))
	return m.Sum(nil)
}

// cursorScope binds a cursor to the caller, the view and the search, so a
// cursor copied from another user or another listing is refused.
func cursorScope(lq listQuery) string {
	view := "docs"
	if lq.trashed {
		view = "trash"
	}
	return strconv.FormatInt(lq.userID, 10) + "|" + view + "|" + lq.q
}

func (s *Server) signListCursor(scope, payload string) []byte {
	m := hmac.New(sha256.New, s.listCursorKey())
	m.Write([]byte(scope))
	m.Write([]byte{0})
	m.Write([]byte(payload))
	return m.Sum(nil)
}

// encodeListCursor returns the opaque "<base64 key>.<base64 HMAC>" cursor;
// the key is "<micros>|<micros>|<uuid>".
func (s *Server) encodeListCursor(lq listQuery, c listCursor) string {
	payload := strconv.FormatInt(c.first.UnixMicro(), 10) + "|" +
		strconv.FormatInt(c.second.UnixMicro(), 10) + "|" + c.id
	return base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." +
		base64.RawURLEncoding.EncodeToString(s.signListCursor(cursorScope(lq), payload))
}

func (s *Server) decodeListCursor(raw string, lq listQuery) (listCursor, error) {
	var c listCursor
	p, sig, ok := strings.Cut(raw, ".")
	if !ok {
		return c, errBadCursor
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	got, err2 := base64.RawURLEncoding.DecodeString(sig)
	if err1 != nil || err2 != nil || !hmac.Equal(got, s.signListCursor(cursorScope(lq), string(payload))) {
		return c, errBadCursor
	}
	parts := strings.Split(string(payload), "|")
	if len(parts) != 3 || !uuidRE.MatchString(parts[2]) {
		return c, errBadCursor
	}
	first, err1 := strconv.ParseInt(parts[0], 10, 64)
	second, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		return c, errBadCursor
	}
	return listCursor{first: time.UnixMicro(first).UTC(), second: time.UnixMicro(second).UTC(), id: strings.ToLower(parts[2])}, nil
}

// listSelect is docColumns plus the row's uuid (column 11) for a stable,
// index-friendly tie-break in the same order as before paging.
var listSelect = `SELECT ` + docColumns + `, d.id`

// pageColumns are the columns of a documents page before the owner's name is
// joined: id, title, owner_id, role, link_role, via_link, member role,
// created_at, updated_at, trashed_at (role and via link as in docColumns).
// Columns 9, 8 and 1 are the sort key.
const pageColumns = `id, title, owner_id, role, link_role, via_link, member_role, created_at, updated_at, trashed_at`

// listSQL builds the page query. The trash is the owner's own documents
// (documents_owner_id_idx). The documents view is a UNION ALL of the
// caller's own documents (documents_owner_id_idx) and their memberships
// (doc_members_user_id_idx); an OR across a LEFT JOIN could use neither
// index. The members branch looks each document up by its primary key in a
// LATERAL subquery that OFFSET 0 keeps from being flattened, so its plan is
// that index walk whatever the statistics say; joined normally, it turned
// into a sequential scan of documents from about 2,000 memberships (#207).
// It reads every membership of the caller on every page, because the sort
// key lives on documents (plan.md: no index on updated_at), so its cost
// grows with the caller's memberships, which limits.go bounds. The owner's
// name is joined after LIMIT, for the rows of the page only.
func listSQL(lq listQuery) (string, []any) {
	args := []any{lq.userID, lq.userID}
	var filter string
	if lq.q != "" {
		args = append(args, likeEscaper.Replace(lq.q))
		filter += ` AND d.title ILIKE '%' || $` + strconv.Itoa(len(args)) + ` || '%' ESCAPE '\'`
	}
	if lq.after != nil {
		param := func(v any, cast string) string {
			args = append(args, v)
			return "$" + strconv.Itoa(len(args)) + "::" + cast
		}
		a, id := param(lq.after.first, "timestamptz"), param(lq.after.id, "uuid")
		if lq.trashed {
			filter += ` AND (d.trashed_at < ` + a + ` OR (d.trashed_at = ` + a + ` AND d.id > ` + id + `))`
		} else {
			b := param(lq.after.second, "timestamptz")
			filter += ` AND (d.updated_at < ` + a + ` OR (d.updated_at = ` + a + ` AND (d.created_at < ` + b +
				` OR (d.created_at = ` + b + ` AND d.id > ` + id + `))))`
		}
	}
	args = append(args, lq.limit+1) // one extra row says whether a next page exists
	limit := ` LIMIT $` + strconv.Itoa(len(args))

	if lq.trashed {
		return listSelect + ` ` + docFrom + `
			WHERE d.owner_id = $1 AND d.trashed_at IS NOT NULL` + filter + `
			ORDER BY d.trashed_at DESC, d.id` + limit, args
	}
	return `SELECT p.id::text, p.title, u.username, p.role, p.link_role, p.via_link, p.member_role,
			p.created_at, p.updated_at, p.trashed_at, p.id
		FROM (
			SELECT d.id, d.title, d.owner_id, 'owner' AS role, d.link_role, false AS via_link, '' AS member_role,
				d.created_at, d.updated_at, d.trashed_at
			FROM documents d
			WHERE d.owner_id = $1 AND d.trashed_at IS NULL` + filter + `
			UNION ALL
			SELECT d.id, d.title, d.owner_id, ` + roleSQL("$2") + `, d.link_role, ` + viaLinkSQL("$2") + `, m.role,
				d.created_at, d.updated_at, d.trashed_at
			FROM doc_members m CROSS JOIN LATERAL (
				SELECT d.id, d.title, d.owner_id, d.link_role, d.created_at, d.updated_at, d.trashed_at
				FROM documents d
				WHERE d.id = m.doc_id AND d.owner_id <> $1 AND d.trashed_at IS NULL` + filter + `
				OFFSET 0) d
			WHERE m.user_id = $1
			ORDER BY 9 DESC, 8 DESC, 1` + limit + `
		) p (` + pageColumns + `)
		JOIN users u ON u.id = p.owner_id
		ORDER BY p.updated_at DESC, p.created_at DESC, p.id`, args
}

// listDocuments handles GET /api/documents: one page of the documents the
// caller owns or is a member of, newest edit first. Documents reached only
// through a link are not listed. ?q= keeps titles containing q (trimmed,
// case-insensitive, at most 100 characters, wildcards literal); ?trashed=1
// lists the caller's own trashed documents instead, most recently trashed
// first. ?limit= (1 to 100, default 50) sizes the page and ?cursor= (the
// previous page's next_cursor) continues after it; next_cursor is absent on
// the last page.
func (s *Server) listDocuments(w http.ResponseWriter, r *http.Request) {
	lq, problem := s.parseListQuery(r, userFrom(r.Context()).ID)
	if problem != "" {
		writeError(w, http.StatusBadRequest, problem)
		return
	}
	sql, args := listSQL(lq)
	rows, err := s.DB.Query(r.Context(), sql, args...)
	if err != nil {
		internalError(w, r, err)
		return
	}
	docs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (documentJSON, error) {
		var d documentJSON
		var id [16]byte
		err := row.Scan(&d.ID, &d.Title, &d.Owner, &d.Role, &d.LinkRole, &d.ViaLink, &d.memberRole, &d.CreatedAt, &d.UpdatedAt, &d.TrashedAt, &id)
		return d, err
	})
	if err != nil {
		internalError(w, r, err)
		return
	}
	body := map[string]any{"documents": docs}
	if len(docs) > lq.limit {
		docs = docs[:lq.limit]
		body["documents"] = docs
		body["next_cursor"] = s.encodeListCursor(lq, cursorAfter(docs[len(docs)-1], lq.trashed))
	}
	if docs == nil {
		body["documents"] = []documentJSON{}
	}
	writeJSON(w, http.StatusOK, body)
}

// cursorAfter is the keyset position of the last row of a page.
func cursorAfter(d documentJSON, trashed bool) listCursor {
	if trashed && d.TrashedAt != nil {
		return listCursor{first: *d.TrashedAt, second: *d.TrashedAt, id: d.ID}
	}
	return listCursor{first: d.UpdatedAt, second: d.CreatedAt, id: d.ID}
}
