package main

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxTitle = 200

// Document roles of the caller.
const (
	roleOwner  = "owner"
	roleEditor = "editor"
	roleViewer = "viewer"
)

// documentJSON is the API's Document; Role is the caller's role.
type documentJSON struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Owner     string    `json:"owner"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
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

// docColumns selects a documentJSON for caller $2; the query must join
// users u (owner) and LEFT JOIN doc_members m for the caller.
const docColumns = `d.id::text, d.title, u.username,
	CASE WHEN d.owner_id = $2 THEN 'owner' ELSE m.role END,
	d.created_at, d.updated_at`

const docFrom = `FROM documents d
	JOIN users u ON u.id = d.owner_id
	LEFT JOIN doc_members m ON m.doc_id = d.id AND m.user_id = $2`

func scanDocument(row pgx.Row) (documentJSON, error) {
	var d documentJSON
	err := row.Scan(&d.ID, &d.Title, &d.Owner, &d.Role, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, errNotFound
	}
	return d, err
}

// documentFor returns document id as seen by userID, or errNotFound when it
// does not exist or the user is neither its owner nor a member.
func documentFor(ctx context.Context, db *pgxpool.Pool, id string, userID int64) (documentJSON, error) {
	return scanDocument(db.QueryRow(ctx,
		`SELECT `+docColumns+` `+docFrom+`
		WHERE d.id = $1::uuid AND (d.owner_id = $2 OR m.user_id IS NOT NULL)`, id, userID))
}

// listDocuments handles GET /api/documents.
func (s *Server) listDocuments(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r.Context())
	rows, err := s.DB.Query(r.Context(),
		`SELECT `+docColumns+` `+docFrom+`
		WHERE d.owner_id = $1 OR m.user_id IS NOT NULL
		ORDER BY d.updated_at DESC, d.created_at DESC, d.id`, u.ID, u.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	docs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (documentJSON, error) {
		return scanDocument(row)
	})
	if err != nil {
		internalError(w, err)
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
	err := s.DB.QueryRow(r.Context(),
		`INSERT INTO documents (owner_id, title) VALUES ($1, $2)
		RETURNING id::text, created_at, updated_at`, u.ID, title).Scan(&d.ID, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		internalError(w, err)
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
		internalError(w, err)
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
		WHERE id = $1::uuid AND (owner_id = $3 OR EXISTS (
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
		internalError(w, err)
		return
	}
	d.Title = title
	writeJSON(w, http.StatusOK, d)
}

// deleteDocument handles DELETE /api/documents/{id}: owner only.
func (s *Server) deleteDocument(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	if d.Role != roleOwner {
		writeError(w, http.StatusForbidden, "only the owner can delete a document")
		return
	}
	if _, err := s.DB.Exec(r.Context(), "DELETE FROM documents WHERE id = $1::uuid", d.ID); err != nil {
		internalError(w, err)
		return
	}
	s.hub.closeDoc(d.ID, closeNotFound, "document deleted")
	w.WriteHeader(http.StatusNoContent)
}
