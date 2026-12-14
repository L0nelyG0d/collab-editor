package main

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// maxVersionState caps a saved state, the same limit as a COMPACT
	// frame's full state.
	maxVersionState = maxCompactFrame
	// maxVersionBody fits that state in base64 plus the JSON around it.
	maxVersionBody = maxVersionState/3*4 + 64<<10
)

// versionJSON is the API's Version.
type versionJSON struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"createdAt"`
}

// versionStateJSON is the API's VersionState: a Version with its state
// (encoding/json writes []byte as standard base64).
type versionStateJSON struct {
	versionJSON
	State []byte `json:"state"`
}

// listVersions handles GET /api/documents/{id}/versions: any member, newest
// first, without the states.
func (s *Server) listVersions(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.Query(r.Context(), `
		SELECT v.id, v.name, u.username, v.created_at
		FROM doc_versions v JOIN users u ON u.id = v.author_id
		WHERE v.doc_id = $1::uuid
		ORDER BY v.created_at DESC, v.id DESC`, d.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[versionJSON])
	if err != nil {
		internalError(w, r, err)
		return
	}
	if versions == nil {
		versions = []versionJSON{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": versions})
}

type saveVersionRequest struct {
	Name  string `json:"name"`
	State []byte `json:"state"` // base64 in JSON
}

// saveVersion handles POST /api/documents/{id}/versions {name, state}: the
// owner and editors save a named Yjs state.
func (s *Server) saveVersion(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	if d.Role == roleViewer {
		writeError(w, http.StatusForbidden, "viewers cannot save versions")
		return
	}
	var req saveVersionRequest
	if !decodeJSONLimit(w, r, &req, maxVersionBody) {
		return
	}
	name, ok := validTitle(req.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "name must be 1 to 200 characters")
		return
	}
	if len(req.State) == 0 {
		writeError(w, http.StatusBadRequest, "state is required")
		return
	}
	if len(req.State) > maxVersionState {
		writeError(w, http.StatusRequestEntityTooLarge, "state too large")
		return
	}
	u := userFrom(r.Context())
	v := versionJSON{Name: name, Author: u.Username}
	err := s.insertVersion(r.Context(), d.ID, u.ID, req.State, &v)
	if writeLimitError(w, err) {
		return
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := documentFor(r.Context(), s.DB, d.ID, u.ID); err == nil {
			writeError(w, http.StatusForbidden, "viewers cannot save versions")
			return
		}
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// insertVersion stores state as version v of document docID, saved by user,
// within the owner's limits, and fills in v's ID and CreatedAt. The owner's
// account and the document are locked (lockOwnerForShare), so a transfer
// cannot move the version to an owner whose storage was not checked. The
// role is checked inside the INSERT, so a caller demoted since the handler's
// check cannot still save: pgx.ErrNoRows then.
func (s *Server) insertVersion(ctx context.Context, docID string, user int64, state []byte, v *versionJSON) error {
	for range 3 { // the owner may change between reading and locking
		err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
			used, err := lockOwnerForShare(ctx, tx, docID)
			if err != nil {
				return err
			}
			var count int
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM doc_versions WHERE doc_id = $1::uuid", docID).Scan(&count); err != nil {
				return err
			}
			if count >= s.Limits.VersionsPerDocument {
				return s.Limits.versionsError()
			}
			if used+int64(len(state)) > s.Limits.StoragePerUser {
				return s.Limits.storageError()
			}
			return tx.QueryRow(ctx, `
			INSERT INTO doc_versions (doc_id, name, state, author_id)
			SELECT d.id, $2, $3, $4 FROM documents d
			WHERE d.id = $1::uuid AND d.trashed_at IS NULL AND (d.owner_id = $4 OR d.link_role = 'editor' OR EXISTS (
				SELECT 1 FROM doc_members WHERE doc_id = d.id AND user_id = $4 AND role = 'editor'))
			RETURNING id, created_at`, docID, v.Name, state, user).Scan(&v.ID, &v.CreatedAt)
		})
		if errors.Is(err, errNotFound) {
			return pgx.ErrNoRows // deleted for good: the handler answers 404
		}
		if !errors.Is(err, errOwnerChanged) {
			return err
		}
	}
	return errOwnerChanged
}

// getVersion handles GET /api/documents/{id}/versions/{versionId}: any
// member may preview a version, state included.
func (s *Server) getVersion(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("versionId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "version not found")
		return
	}
	var v versionStateJSON
	err = s.DB.QueryRow(r.Context(), `
		SELECT v.id, v.name, u.username, v.created_at, v.state
		FROM doc_versions v JOIN users u ON u.id = v.author_id
		WHERE v.id = $1 AND v.doc_id = $2::uuid`, id, d.ID).
		Scan(&v.ID, &v.Name, &v.Author, &v.CreatedAt, &v.State)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "version not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// deleteVersion handles DELETE /api/documents/{id}/versions/{versionId}: the
// owner deletes any version, an editor only the versions they saved. A
// trigger lowers the owner's counters in the same transaction, so deleting
// frees the count and the bytes at once; freeing needs no owner lock.
func (s *Server) deleteVersion(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("versionId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusNotFound, "version not found")
		return
	}
	u := userFrom(r.Context())
	// The rights are part of the statement, so a transfer or a role change
	// after the check above cannot let a stale answer delete the version.
	tag, err := s.DB.Exec(r.Context(), `
		DELETE FROM doc_versions v USING documents d
		WHERE v.id = $1 AND v.doc_id = d.id AND d.id = $2::uuid AND d.trashed_at IS NULL
		AND (d.owner_id = $3 OR (v.author_id = $3 AND (d.link_role = 'editor' OR EXISTS (
			SELECT 1 FROM doc_members WHERE doc_id = d.id AND user_id = $3 AND role = 'editor'))))`,
		id, d.ID, u.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if tag.RowsAffected() == 1 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Nothing deleted: 403 if the caller can still read the document and the
	// version exists in it, else 404.
	if _, err := documentFor(r.Context(), s.DB, d.ID, u.ID); errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "document not found")
		return
	} else if err != nil {
		internalError(w, r, err)
		return
	}
	var exists bool
	if err := s.DB.QueryRow(r.Context(),
		"SELECT EXISTS (SELECT 1 FROM doc_versions WHERE id = $1 AND doc_id = $2::uuid)", id, d.ID).Scan(&exists); err != nil {
		internalError(w, r, err)
		return
	}
	if !exists {
		writeError(w, http.StatusNotFound, "version not found")
		return
	}
	writeError(w, http.StatusForbidden, "you cannot delete this version")
}
