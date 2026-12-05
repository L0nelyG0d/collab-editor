package main

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type memberJSON struct {
	Username string `json:"username"`
	Role     string `json:"role"`
}

// listMembers handles GET /api/documents/{id}/members: any member may look;
// the owner comes first, then the members by username.
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.Query(r.Context(), `
		SELECT username, role FROM (
			SELECT u.username, 'owner' AS role, 0 AS ord
			FROM documents d JOIN users u ON u.id = d.owner_id WHERE d.id = $1::uuid
			UNION ALL
			SELECT u.username, m.role, 1
			FROM doc_members m JOIN users u ON u.id = m.user_id WHERE m.doc_id = $1::uuid
		) t ORDER BY ord, username`, d.ID)
	if err != nil {
		internalError(w, err)
		return
	}
	members, err := pgx.CollectRows(rows, pgx.RowToStructByPos[memberJSON])
	if err != nil {
		internalError(w, err)
		return
	}
	if members == nil {
		members = []memberJSON{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": members})
}

type roleRequest struct {
	Role string `json:"role"`
}

// setMember handles PUT /api/documents/{id}/members/{username}: the owner
// adds a member or changes their role. A changed role closes that user's
// sync connections with 4403.
func (s *Server) setMember(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	if d.Role != roleOwner {
		writeError(w, http.StatusForbidden, "only the owner can share a document")
		return
	}
	var req roleRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Role != roleEditor && req.Role != roleViewer {
		writeError(w, http.StatusBadRequest, "role must be editor or viewer")
		return
	}
	target := r.PathValue("username")
	if target == d.Owner {
		writeError(w, http.StatusBadRequest, "the owner already has full access")
		return
	}
	userID, err := userIDByName(r.Context(), s.DB, target)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	// prev sees the row as it was before this statement: NULL for a new member.
	var prev *string
	err = s.DB.QueryRow(r.Context(), `
		WITH prev AS (SELECT role FROM doc_members WHERE doc_id = $1::uuid AND user_id = $2)
		INSERT INTO doc_members (doc_id, user_id, role) VALUES ($1::uuid, $2, $3)
		ON CONFLICT (doc_id, user_id) DO UPDATE SET role = EXCLUDED.role
		RETURNING (SELECT role FROM prev)`, d.ID, userID, req.Role).Scan(&prev)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23503" { // document deleted meanwhile
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if prev != nil && *prev != req.Role {
		s.hub.closeUser(d.ID, userID, "role changed")
	}
	writeJSON(w, http.StatusOK, memberJSON{Username: target, Role: req.Role})
}

// removeMember handles DELETE /api/documents/{id}/members/{username}: the
// owner removes anyone but themself; a member may remove themself. The
// removed user's sync connections close with 4403.
func (s *Server) removeMember(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	target := r.PathValue("username")
	if d.Role != roleOwner && target != userFrom(r.Context()).Username {
		writeError(w, http.StatusForbidden, "only the owner can remove other members")
		return
	}
	if target == d.Owner {
		writeError(w, http.StatusForbidden, "the owner cannot be removed")
		return
	}
	var userID int64
	err := s.DB.QueryRow(r.Context(), `
		DELETE FROM doc_members m USING users u
		WHERE m.doc_id = $1::uuid AND m.user_id = u.id AND u.username = $2
		RETURNING m.user_id`, d.ID, target).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, http.StatusNotFound, "member not found")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	s.hub.closeUser(d.ID, userID, "access removed")
	w.WriteHeader(http.StatusNoContent)
}
