package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxTitle = 200

// Document roles of the caller.
const (
	roleOwner  = "owner"
	roleEditor = "editor"
	roleViewer = "viewer"
)

// documentJSON is the API's Document; Role is the caller's effective role.
type documentJSON struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Owner string `json:"owner"`
	Role  string `json:"role"`
	// LinkRole is the general access: nil (restricted), "viewer" or "editor".
	LinkRole *string `json:"linkRole"`
	// ViaLink is true when Role comes from the link rather than membership.
	ViaLink   bool      `json:"viaLink"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// TrashedAt is set only in the owner's trash listing and restore paths.
	TrashedAt *time.Time `json:"trashedAt"`

	memberRole string // the caller's membership role, "" if none
}

// roleRank orders roles; the effective role is the highest that applies.
func roleRank(role string) int {
	switch role {
	case roleOwner:
		return 3
	case roleEditor:
		return 2
	case roleViewer:
		return 1
	}
	return 0
}

// effectiveRole is the most permissive of membership and link role for a
// non-owner, "" when neither applies.
func effectiveRole(memberRole, linkRole string) string {
	if roleRank(linkRole) > roleRank(memberRole) {
		return linkRole
	}
	return memberRole
}

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// docIDFromPath returns the {id} path value in canonical form; ok is false
// when it is not a UUID (such a document cannot exist: 404).
func docIDFromPath(r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !uuidRE.MatchString(id) {
		return "", false
	}
	return strings.ToLower(id), true
}

// validTitle trims title and checks it is 1 to 200 characters.
func validTitle(title string) (string, bool) {
	title = strings.TrimSpace(title)
	n := utf8.RuneCountInString(title)
	return title, n >= 1 && n <= maxTitle
}

// roleSQL is the caller's effective role on document d, given the caller id
// parameter p and the caller's membership row m (LEFT JOIN): owner, else the
// most permissive of member role and link role, else NULL (no access).
func roleSQL(p string) string {
	return `CASE WHEN d.owner_id = ` + p + ` THEN 'owner'
		WHEN m.role = 'editor' OR d.link_role = 'editor' THEN 'editor'
		WHEN m.role = 'viewer' OR d.link_role = 'viewer' THEN 'viewer' END`
}

// viaLinkSQL is true when the effective role comes from the link.
func viaLinkSQL(p string) string {
	return `(d.owner_id <> ` + p + ` AND d.link_role IS NOT NULL
		AND (m.role IS NULL OR (m.role = 'viewer' AND d.link_role = 'editor')))`
}

// docColumns selects a documentJSON for caller $2; the query must join
// users u (owner) and LEFT JOIN doc_members m for the caller.
var docColumns = `d.id::text, d.title, u.username, ` + roleSQL("$2") + `,
	d.link_role, ` + viaLinkSQL("$2") + `, COALESCE(m.role, ''),
	d.created_at, d.updated_at, d.trashed_at`

var docFrom = `FROM documents d
	JOIN users u ON u.id = d.owner_id
	LEFT JOIN doc_members m ON m.doc_id = d.id AND m.user_id = $2`

func scanDocument(row pgx.Row) (documentJSON, error) {
	var d documentJSON
	err := row.Scan(&d.ID, &d.Title, &d.Owner, &d.Role, &d.LinkRole, &d.ViaLink, &d.memberRole, &d.CreatedAt, &d.UpdatedAt, &d.TrashedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, errNotFound
	}
	return d, err
}

// documentFor returns document id as seen by userID, or errNotFound when it
// does not exist or the user has no role on it (not owner, not a member, and
// no link access).
func documentFor(ctx context.Context, db *pgxpool.Pool, id string, userID int64) (documentJSON, error) {
	return scanDocument(db.QueryRow(ctx,
		`SELECT `+docColumns+` `+docFrom+`
		WHERE d.id = $1::uuid AND d.trashed_at IS NULL AND `+roleSQL("$2")+` IS NOT NULL`, id, userID))
}

// ownedDocument returns document id if userID owns it, trashed or not.
func ownedDocument(ctx context.Context, db *pgxpool.Pool, id string, userID int64) (documentJSON, error) {
	return scanDocument(db.QueryRow(ctx,
		`SELECT `+docColumns+` `+docFrom+`
		WHERE d.id = $1::uuid AND d.owner_id = $2`, id, userID))
}

// maxSearch is the longest title search, in characters.
const maxSearch = 100

// likeEscaper escapes LIKE wildcards so a search matches them literally.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// listDocuments handles GET /api/documents: documents the caller owns or is
// a member of, newest edit first. Documents reached only through a link are
// not listed. ?q= keeps titles containing q (trimmed, case-insensitive, at
// most 100 characters, wildcards literal); ?trashed=1 lists the caller's own
// trashed documents instead, most recently trashed first.
func (s *Server) listDocuments(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	query := r.URL.Query()
	var trashed bool
	switch query.Get("trashed") {
	case "", "0", "false":
	case "1", "true":
		trashed = true
	default:
		writeError(w, http.StatusBadRequest, "trashed must be 1 or 0")
		return
	}
	q := strings.TrimSpace(query.Get("q"))
	if utf8.RuneCountInString(q) > maxSearch {
		writeError(w, http.StatusBadRequest, "search is limited to 100 characters")
		return
	}
	where := `(d.owner_id = $1 OR m.user_id IS NOT NULL) AND d.trashed_at IS NULL`
	order := `d.updated_at DESC, d.created_at DESC, d.id`
	if trashed {
		where = `d.owner_id = $1 AND d.trashed_at IS NOT NULL`
		order = `d.trashed_at DESC, d.id`
	}
	args := []any{u.ID, u.ID}
	if q != "" {
		where += ` AND d.title ILIKE '%' || $3 || '%' ESCAPE '\'`
		args = append(args, likeEscaper.Replace(q))
	}
	rows, err := s.DB.Query(r.Context(),
		`SELECT `+docColumns+` `+docFrom+` WHERE `+where+` ORDER BY `+order, args...)
	if err != nil {
		internalError(w, r, err)
		return
	}
	docs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (documentJSON, error) {
		return scanDocument(row)
	})
	if err != nil {
		internalError(w, r, err)
		return
	}
	if docs == nil {
		docs = []documentJSON{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": docs})
}

type titleRequest struct {
	Title string `json:"title"`
}

// createDocument handles POST /api/documents.
func (s *Server) createDocument(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	var req titleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	title, ok := validTitle(req.Title)
	if !ok {
		writeError(w, http.StatusBadRequest, "title must be 1 to 200 characters")
		return
	}
	d := documentJSON{Title: title, Owner: u.Username, Role: roleOwner}
	err := pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		count, _, err := lockUsage(r.Context(), tx, u.ID)
		if err != nil {
			return err
		}
		if count >= s.Limits.DocumentsPerUser {
			return s.Limits.documentsError()
		}
		return tx.QueryRow(r.Context(),
			`INSERT INTO documents (owner_id, title) VALUES ($1, $2)
			RETURNING id::text, created_at, updated_at`, u.ID, title).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	})
	if writeLimitError(w, err) {
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// loadDocument resolves {id} for the caller and writes 404 when the caller
// may not see it (non-members never learn that a document exists).
func (s *Server) loadDocument(w http.ResponseWriter, r *http.Request) (documentJSON, bool) {
	id, ok := docIDFromPath(r)
	if !ok {
		writeError(w, http.StatusNotFound, "document not found")
		return documentJSON{}, false
	}
	d, err := documentFor(r.Context(), s.DB, id, userFrom(r.Context()).ID)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "document not found")
		return d, false
	}
	if err != nil {
		internalError(w, r, err)
		return d, false
	}
	return d, true
}

// getDocument handles GET /api/documents/{id}.
func (s *Server) getDocument(w http.ResponseWriter, r *http.Request) {
	if d, ok := s.loadDocument(w, r); ok {
		writeJSON(w, http.StatusOK, d)
	}
}

// renameDocument handles PATCH /api/documents/{id}: owner and editors.
func (s *Server) renameDocument(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	if d.Role == roleViewer {
		writeError(w, http.StatusForbidden, "viewers cannot rename a document")
		return
	}
	var req titleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	title, ok := validTitle(req.Title)
	if !ok {
		writeError(w, http.StatusBadRequest, "title must be 1 to 200 characters")
		return
	}
	err := s.DB.QueryRow(r.Context(),
		`UPDATE documents SET title = $2, updated_at = now()
		WHERE id = $1::uuid AND trashed_at IS NULL AND (owner_id = $3 OR link_role = 'editor' OR EXISTS (
			SELECT 1 FROM doc_members WHERE doc_id = $1::uuid AND user_id = $3 AND role = 'editor'))
		RETURNING updated_at`,
		d.ID, title, userFrom(r.Context()).ID).Scan(&d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// Deleted, or the caller lost the right to edit since the check above.
		if _, err := documentFor(r.Context(), s.DB, d.ID, userFrom(r.Context()).ID); err == nil {
			writeError(w, http.StatusForbidden, "viewers cannot rename a document")
			return
		}
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	d.Title = title
	writeJSON(w, http.StatusOK, d)
}

// trashRetention is how long a trashed document is kept before the purge.
const trashRetention = 30 * 24 * time.Hour

// deleteDocument handles DELETE /api/documents/{id}: owner only. It moves the
// document to the trash (?permanent=1 deletes it for good, trashed or not).
// Either way, open sync connections close with 4404 and everyone else gets
// 404 from then on.
func (s *Server) deleteDocument(w http.ResponseWriter, r *http.Request) {
	permanent := r.URL.Query().Get("permanent") == "1" || r.URL.Query().Get("permanent") == "true"
	me := userFrom(r.Context()).ID
	var d documentJSON
	if id, ok := docIDFromPath(r); ok && permanent {
		// The owner may delete a trashed document for good.
		owned, err := ownedDocument(r.Context(), s.DB, id, me)
		if err == nil {
			d = owned
		} else if !errors.Is(err, errNotFound) {
			internalError(w, r, err)
			return
		}
	}
	if d.ID == "" {
		var ok bool
		if d, ok = s.loadDocument(w, r); !ok {
			return
		}
		if d.Role != roleOwner {
			writeError(w, http.StatusForbidden, "only the owner can delete a document")
			return
		}
	}
	var err error
	if permanent {
		_, err = s.DB.Exec(r.Context(), "DELETE FROM documents WHERE id = $1::uuid AND owner_id = $2", d.ID, me)
	} else {
		_, err = s.DB.Exec(r.Context(),
			"UPDATE documents SET trashed_at = now() WHERE id = $1::uuid AND owner_id = $2 AND trashed_at IS NULL", d.ID, me)
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.hub.closeDoc(d.ID, closeNotFound, "document deleted")
	w.WriteHeader(http.StatusNoContent)
}

// restoreDocument handles POST /api/documents/{id}/restore: the owner takes a
// document out of the trash, with its members, link access and content.
func (s *Server) restoreDocument(w http.ResponseWriter, r *http.Request) {
	id, ok := docIDFromPath(r)
	if !ok {
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	me := userFrom(r.Context()).ID
	d, err := ownedDocument(r.Context(), s.DB, id, me)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	if d.TrashedAt == nil {
		writeError(w, http.StatusConflict, "the document is not in the trash")
		return
	}
	if _, err := s.DB.Exec(r.Context(),
		"UPDATE documents SET trashed_at = NULL WHERE id = $1::uuid AND owner_id = $2", d.ID, me); err != nil {
		internalError(w, r, err)
		return
	}
	d.TrashedAt = nil
	writeJSON(w, http.StatusOK, d)
}

// duplicateDocument handles POST /api/documents/{id}/duplicate: anyone who
// can read the document gets a copy they own, titled "Copy of <title>"
// (cut to the title limit). The server cannot merge Yjs, so the copy takes
// the snapshot and the update rows as they are, with their seqs, while the
// source is locked against updates and compaction. Members, link access, versions and access requests
// are not copied; comments come along only as far as they live in the Yjs
// state.
func (s *Server) duplicateDocument(w http.ResponseWriter, r *http.Request) {
	src, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	u := userFrom(r.Context())
	title := []rune("Copy of " + src.Title)
	if len(title) > maxTitle {
		title = title[:maxTitle]
	}
	var copyID string
	err := pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		count, used, err := lockUsage(r.Context(), tx, u.ID)
		if err != nil {
			return err
		}
		if count >= s.Limits.DocumentsPerUser {
			return s.Limits.documentsError()
		}
		// Updates and compaction both change this row, so they wait.
		if _, err := tx.Exec(r.Context(), "SELECT 1 FROM documents WHERE id = $1::uuid FOR SHARE", src.ID); err != nil {
			return err
		}
		var size int64
		err = tx.QueryRow(r.Context(), documentBytesSQL, src.ID).Scan(&size)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if used+size > s.Limits.StoragePerUser {
			return s.Limits.storageError()
		}
		err = tx.QueryRow(r.Context(), `
			INSERT INTO documents (owner_id, title, snapshot, snapshot_seq, last_seq)
			SELECT $2, $3, snapshot, snapshot_seq, last_seq FROM documents
			WHERE id = $1::uuid AND trashed_at IS NULL
			RETURNING id::text`, src.ID, u.ID, strings.TrimSpace(string(title))).Scan(&copyID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(r.Context(), `
			INSERT INTO doc_updates (doc_id, seq, data)
			SELECT $2::uuid, seq, data FROM doc_updates WHERE doc_id = $1::uuid`, src.ID, copyID)
		return err
	})
	if writeLimitError(w, err) {
		return
	}
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	d, err := documentFor(r.Context(), s.DB, copyID, u.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, d)
}

// purgeTrash deletes documents trashed longer than trashRetention ago and
// returns how many. It locks their owners' accounts first, in id order, like
// every write that changes usage counters of several owners (#180), so it
// cannot deadlock with a transfer or a live write.
func purgeTrash(ctx context.Context, db execer) (int64, error) {
	tag, err := db.Exec(ctx, `WITH owners AS (
		SELECT id FROM users WHERE id IN (
			SELECT owner_id FROM documents WHERE trashed_at < now() - make_interval(secs => $1))
		ORDER BY id FOR NO KEY UPDATE)
		DELETE FROM documents WHERE trashed_at < now() - make_interval(secs => $1)
		AND owner_id IN (SELECT id FROM owners)`, trashRetention.Seconds())
	return tag.RowsAffected(), err
}

// execer is a pool or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// The hourly purge runs once per cluster (#183), however many pods tick.
const (
	purgeInterval = time.Hour
	// purgeSlack lets a pod whose hour ticks a little earlier than the
	// last run's still claim its hour.
	purgeSlack = 10 * time.Minute
	purgeJob   = "purge_trash"
	// purgeLockID: while one pod purges, the others skip instead of waiting.
	purgeLockID = 7_243_002
)

// purgeOnce purges the trash and the expired rate_limits rows, unless another
// process is purging right now (pg_try_advisory_xact_lock) or one already did
// within the last purgeInterval - purgeSlack (job_runs). ran reports whether
// this call did the purge; deleted counts the documents.
func purgeOnce(ctx context.Context, db *pgxpool.Pool) (ran bool, deleted int64, err error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after commit
	var locked bool
	if err := tx.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", purgeLockID).Scan(&locked); err != nil || !locked {
		return false, 0, err
	}
	claim, err := tx.Exec(ctx, `INSERT INTO job_runs (job, ran_at) VALUES ($1, now())
		ON CONFLICT (job) DO UPDATE SET ran_at = excluded.ran_at
		WHERE job_runs.ran_at <= now() - make_interval(secs => $2)`, purgeJob, (purgeInterval - purgeSlack).Seconds())
	if err != nil || claim.RowsAffected() == 0 {
		return false, 0, err
	}
	if deleted, err = purgeTrash(ctx, tx); err != nil {
		return false, 0, err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM rate_limits WHERE reset_at <= now()"); err != nil {
		return false, 0, err
	}
	return true, deleted, tx.Commit(ctx)
}

// purgeTrashLoop runs purgeOnce now and then every hour until ctx ends.
func purgeTrashLoop(ctx context.Context, db *pgxpool.Pool) {
	t := time.NewTicker(purgeInterval)
	defer t.Stop()
	for {
		pctx, cancel := context.WithTimeout(ctx, time.Minute)
		if ran, n, err := purgeOnce(pctx, db); err != nil {
			slog.Error("purge trash", slog.Any("error", err))
		} else if ran && n > 0 {
			slog.Info("purge trash: deleted documents trashed over 30 days ago", slog.Int64("deleted", n))
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
