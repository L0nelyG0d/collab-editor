package main

import (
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
		internalError(w, err)
		return
	}
	versions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[versionJSON])
	if err != nil {
		internalError(w, err)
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
	// The role is checked inside the INSERT, so a caller demoted since the
	// check above cannot still save.
	err := pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		var ownerID int64
		if err := tx.QueryRow(r.Context(), "SELECT owner_id FROM documents WHERE id = $1::uuid", d.ID).Scan(&ownerID); err != nil {
			return err
		}
		_, used, err := lockUsage(r.Context(), tx, ownerID)
		if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(r.Context(), "SELECT count(*) FROM doc_versions WHERE doc_id = $1::uuid", d.ID).Scan(&count); err != nil {
			return err
		}
		if count >= s.Limits.VersionsPerDocument {
			return s.Limits.versionsError()
		}
		if used+int64(len(req.State)) > s.Limits.StoragePerUser {
			return s.Limits.storageError()
		}
		return tx.QueryRow(r.Context(), `
		INSERT INTO doc_versions (doc_id, name, state, author_id)
		SELECT d.id, $2, $3, $4 FROM documents d
		WHERE d.id = $1::uuid AND d.trashed_at IS NULL AND (d.owner_id = $4 OR d.link_role = 'editor' OR EXISTS (
			SELECT 1 FROM doc_members WHERE doc_id = d.id AND user_id = $4 AND role = 'editor'))
		RETURNING id, created_at`, d.ID, name, req.State, u.ID).Scan(&v.ID, &v.CreatedAt)
	})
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
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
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
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
