package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// memberJSON is the API's Member. AddedBy and AddedAt are null for the owner
// (and AddedBy for a member whose adder no longer exists).
type memberJSON struct {
	Username string     `json:"username"`
	Role     string     `json:"role"`
	AddedBy  *string    `json:"addedBy"`
	AddedAt  *time.Time `json:"addedAt"`
}

// listMembers handles GET /api/documents/{id}/members: anyone with access may
// look; the owner comes first, then the members by username.
func (s *Server) listMembers(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.Query(r.Context(), `
		SELECT username, role, added_by, added_at FROM (
			SELECT u.username, 'owner' AS role, NULL::text AS added_by, NULL::timestamptz AS added_at, 0 AS ord
			FROM documents d JOIN users u ON u.id = d.owner_id WHERE d.id = $1::uuid
			UNION ALL
			SELECT u.username, m.role, a.username, m.added_at, 1
			FROM doc_members m JOIN users u ON u.id = m.user_id
			LEFT JOIN users a ON a.id = m.added_by
			WHERE m.doc_id = $1::uuid
		) t ORDER BY ord, username`, d.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	members, err := pgx.CollectRows(rows, pgx.RowToStructByPos[memberJSON])
	if err != nil {
		internalError(w, r, err)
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
// adds a member or changes their role. Sync connections of that user whose
// effective role changes close with 4403.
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
	if !validUsername(target) {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	userID, err := userIDByName(r.Context(), s.DB, target)
	if errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "user not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	m, err := upsertMember(r.Context(), s.DB, d.ID, userID, req.Role, userFrom(r.Context()).ID, s.Limits)
	if writeLimitError(w, err) {
		return
	}
	if isForeignKeyViolation(err) { // document deleted meanwhile
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	if err != nil {
		internalError(w, r, err)
		return
	}
	s.hub.closeUserUnlessRoleEverywhere(d.ID, userID, effectiveRole(req.Role, deref(d.LinkRole)), req.Role, "role changed")
	writeJSON(w, http.StatusOK, m)
}

// upsertMember adds userID to docID with role, recording addedBy and the
// time, or changes the role of an existing member (keeping who added them
// and when). A pending access request of userID is dropped: they have access
// now. It returns the member as the API shows it, or l.membershipsError()
// when adding would pass userID's membership limit (a role change always
// passes).
func upsertMember(ctx context.Context, q querier, docID string, userID int64, role string, addedBy int64, l limits) (memberJSON, error) {
	m := memberJSON{Role: role}
	err := q.QueryRow(ctx, `
		WITH room AS (
			SELECT EXISTS (SELECT 1 FROM doc_members WHERE doc_id = $1::uuid AND user_id = $2)
				OR (SELECT count(*) FROM (SELECT 1 FROM doc_members WHERE user_id = $2 LIMIT $5) n) < $5 AS ok),
		req AS (
			DELETE FROM access_requests WHERE doc_id = $1::uuid AND user_id = $2 AND (SELECT ok FROM room)),
		up AS (
			INSERT INTO doc_members (doc_id, user_id, role, added_by) SELECT $1::uuid, $2, $3, $4 FROM room WHERE ok
			ON CONFLICT (doc_id, user_id) DO UPDATE SET role = EXCLUDED.role
			RETURNING user_id, added_by, added_at)
		SELECT u.username, a.username, up.added_at
		FROM up JOIN users u ON u.id = up.user_id LEFT JOIN users a ON a.id = up.added_by`,
		docID, userID, role, addedBy, l.MembershipsPerUser).Scan(&m.Username, &m.AddedBy, &m.AddedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return m, l.membershipsError()
	}
	return m, err
}

// querier is what upsertMember needs from a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// removeMember handles DELETE /api/documents/{id}/members/{username}: the
// owner removes anyone but themself; a member may remove themself. Sync
// connections of the removed user close with 4403 unless the link still
// gives them the same role.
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
	if !validUsername(target) {
		writeError(w, http.StatusNotFound, "member not found")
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
		internalError(w, r, err)
		return
	}
	s.hub.closeUserUnlessRoleEverywhere(d.ID, userID, effectiveRole("", deref(d.LinkRole)), "", "access removed")
	w.WriteHeader(http.StatusNoContent)
}
