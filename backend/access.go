package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
)

// Google Docs-style access control (#18, plan.md "Sharing and access"):
// general access by link, requests for access, and ownership transfer.
//
// A link role is never stored per visitor: every request derives the
// caller's effective role (roleSQL) as the owner, else the most permissive of
// membership and the document's link role. Link visitors are therefore not
// members, are not listed on their dashboard, and lose access the moment the
// owner restricts the document again.

type linkAccessRequest struct {
	Role string `json:"role"` // "viewer", "editor" or "none"
}

// setLinkAccess handles PUT /api/documents/{id}/link-access: the owner sets
// general access. Sync connections whose effective role changes close with
// 4403 and reconnect with the new role (or get 404).
func (s *Server) setLinkAccess(w http.ResponseWriter, r *http.Request) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return
	}
	if d.Role != roleOwner {
		writeError(w, http.StatusForbidden, "only the owner can change who has access")
		return
	}
	var req linkAccessRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	var link *string
	switch req.Role {
	case roleViewer, roleEditor:
		link = &req.Role
	case "none":
	default:
		writeError(w, http.StatusBadRequest, "role must be viewer, editor or none")
		return
	}
	tag, err := s.DB.Exec(r.Context(),
		"UPDATE documents SET link_role = $2 WHERE id = $1::uuid AND owner_id = $3 AND trashed_at IS NULL", d.ID, link, userFrom(r.Context()).ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	if tag.RowsAffected() == 0 { // deleted or transferred meanwhile
		writeError(w, http.StatusNotFound, "document not found")
		return
	}
	s.hub.closeOnLinkChangeEverywhere(d.ID, deref(link))
	d.LinkRole = link
	writeJSON(w, http.StatusOK, d)
}

// requestAccess handles POST /api/documents/{id}/access-requests. It always
// answers 202 with no body, whether the document exists, is restricted, or
// the caller already has access, so it reveals nothing a 404 would not. A
// request is stored only for an existing document the caller is neither the
// owner nor a member of.
func (s *Server) requestAccess(w http.ResponseWriter, r *http.Request) {
	if id, ok := docIDFromPath(r); ok {
		caller := userFrom(r.Context())
		var title string
		var ownerChatID *string
		err := s.DB.QueryRow(r.Context(), `
			WITH ins AS (
				INSERT INTO access_requests (doc_id, user_id)
				SELECT d.id, $2 FROM documents d
				WHERE d.id = $1::uuid AND d.owner_id <> $2 AND d.trashed_at IS NULL
					AND NOT EXISTS (SELECT 1 FROM doc_members m WHERE m.doc_id = d.id AND m.user_id = $2)
				ON CONFLICT (doc_id, user_id) DO NOTHING
				RETURNING doc_id
			)
			SELECT d.title, u.telegram_chat_id
			FROM ins
			JOIN documents d ON d.id = ins.doc_id
			JOIN users u ON u.id = d.owner_id`, id, caller.ID).Scan(&title, &ownerChatID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			internalError(w, r, err)
			return
		}
		if err == nil && s.Telegram != nil && ownerChatID != nil && *ownerChatID != "" {
			s.dispatchAccessNotification(r.Context(), *ownerChatID, caller.Username, title)
		}
	}
	w.WriteHeader(http.StatusAccepted)
}

const notifyTimeout = 35 * time.Second

func (s *Server) dispatchAccessNotification(ctx context.Context, chatID, requesterUsername, docTitle string) {
	select {
	case s.notifySem <- struct{}{}:
	default:
		requestLogger(ctx).Warn("telegram notification dropped: queue full")
		return
	}
	notifyCtx := context.WithoutCancel(ctx)
	s.notifyWG.Add(1)
	go func() {
		defer func() {
			<-s.notifySem
			s.notifyWG.Done()
		}()
		nctx, cancel := context.WithTimeout(notifyCtx, notifyTimeout)
		defer cancel()
		if err := s.Telegram.NotifyAccessRequest(nctx, chatID, requesterUsername, docTitle); err != nil {
			logTelegramError(nctx, err)
		}
	}()
}

// logTelegramError logs only the error class or status, never the bot token or URL.
func logTelegramError(ctx context.Context, err error) {
	logTelegramErrorWith(requestLogger(ctx), err)
}

func logTelegramErrorWith(logger *slog.Logger, err error) {
	var status *telegramStatusError
	switch {
	case errors.Is(err, errTelegramUnavailable):
		logger.Warn("telegram notification skipped: circuit breaker open")
	case errors.As(err, &status):
		logger.Warn("telegram upstream returned an error", slog.Int("upstream_status", status.Status))
	case errors.Is(err, context.DeadlineExceeded):
		logger.Warn("telegram notification timed out")
	default:
		logger.Warn("telegram notification failed", slog.Any("error", err))
	}
}

type accessRequestJSON struct {
	Username    string    `json:"username"`
	RequestedAt time.Time `json:"requestedAt"`
}

// ownerDocument loads {id} for the caller and requires them to be the owner
// (404 without access, 403 with another role).
func (s *Server) ownerDocument(w http.ResponseWriter, r *http.Request) (documentJSON, bool) {
	d, ok := s.loadDocument(w, r)
	if !ok {
		return d, false
	}
	if d.Role != roleOwner {
		writeError(w, http.StatusForbidden, "only the owner can manage access")
		return d, false
	}
	return d, true
}

// listAccessRequests handles GET /api/documents/{id}/access-requests: the
// owner sees pending requests, oldest first.
func (s *Server) listAccessRequests(w http.ResponseWriter, r *http.Request) {
	d, ok := s.ownerDocument(w, r)
	if !ok {
		return
	}
	rows, err := s.DB.Query(r.Context(), `
		SELECT u.username, q.created_at FROM access_requests q JOIN users u ON u.id = q.user_id
		WHERE q.doc_id = $1::uuid ORDER BY q.created_at, u.username`, d.ID)
	if err != nil {
		internalError(w, r, err)
		return
	}
	reqs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[accessRequestJSON])
	if err != nil {
		internalError(w, r, err)
		return
	}
	if reqs == nil {
		reqs = []accessRequestJSON{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": reqs})
}

// takeRequest deletes the pending request of username on docID and returns
// the requester's id, or errNotFound.
func (s *Server) takeRequest(r *http.Request, docID, username string) (int64, error) {
	var userID int64
	err := s.DB.QueryRow(r.Context(), `
		DELETE FROM access_requests q USING users u
		WHERE q.doc_id = $1::uuid AND q.user_id = u.id AND u.username = $2
		RETURNING q.user_id`, docID, username).Scan(&userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errNotFound
	}
	return userID, err
}

// errNoRequest: there is no pending request of that user.
var errNoRequest = errors.New("no such request")

// approveAccessRequest handles POST
// /api/documents/{id}/access-requests/{username}/approve {role}: the owner
// makes the requester a member with that role. 409 if the requester is
// already the owner or a member; the request then stays, for the owner to
// deny.
func (s *Server) approveAccessRequest(w http.ResponseWriter, r *http.Request) {
	d, ok := s.ownerDocument(w, r)
	if !ok {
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
	username := r.PathValue("username")
	if !validUsername(username) {
		writeError(w, http.StatusNotFound, "no such request")
		return
	}
	var userID int64
	var m memberJSON
	err := pgx.BeginFunc(r.Context(), s.DB, func(tx pgx.Tx) error {
		// FOR SHARE waits for a transfer in progress, so the owner checked
		// below is current.
		var ownerID int64
		err := tx.QueryRow(r.Context(), "SELECT owner_id FROM documents WHERE id = $1::uuid FOR SHARE", d.ID).Scan(&ownerID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if ownerID != userFrom(r.Context()).ID { // transferred meanwhile
			return errForbidden
		}
		var member bool
		err = tx.QueryRow(r.Context(), `
			DELETE FROM access_requests q USING users u
			WHERE q.doc_id = $1::uuid AND q.user_id = u.id AND u.username = $2
			RETURNING q.user_id, EXISTS (SELECT 1 FROM doc_members m WHERE m.doc_id = q.doc_id AND m.user_id = q.user_id)`,
			d.ID, username).Scan(&userID, &member)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNoRequest
		}
		if err != nil {
			return err
		}
		// Approving must never change the role of someone who already has
		// access (it would demote an editor, or list the owner as a member).
		if userID == ownerID || member {
			return errConflict
		}
		m, err = upsertMember(r.Context(), tx, d.ID, userID, req.Role, userFrom(r.Context()).ID, s.Limits)
		return err
	})
	if writeApproveError(w, r, err) {
		return
	}
	// A requester who was connected through the link gets the new role.
	s.hub.closeUserUnlessRoleEverywhere(d.ID, userID, effectiveRole(req.Role, deref(d.LinkRole)), req.Role, "role changed")
	writeJSON(w, http.StatusOK, m)
}

// writeApproveError answers a failed approval and reports whether err was one.
func writeApproveError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, errNoRequest):
		writeError(w, http.StatusNotFound, "no such request")
	case errors.Is(err, errNotFound), isForeignKeyViolation(err):
		writeError(w, http.StatusNotFound, "document not found")
	case errors.Is(err, errForbidden):
		writeError(w, http.StatusForbidden, "only the owner can manage access")
	case errors.Is(err, errConflict):
		writeError(w, http.StatusConflict, "this user already has access; change their role in the member list")
	case writeLimitError(w, err): // answered 422
	default:
		internalError(w, r, err)
	}
	return true
}

// denyAccessRequest handles DELETE /api/documents/{id}/access-requests/{username}.
func (s *Server) denyAccessRequest(w http.ResponseWriter, r *http.Request) {
	d, ok := s.ownerDocument(w, r)
	if !ok {
		return
	}
	username := r.PathValue("username")
	if !validUsername(username) {
		writeError(w, http.StatusNotFound, "no such request")
		return
	}
	if _, err := s.takeRequest(r, d.ID, username); errors.Is(err, errNotFound) {
		writeError(w, http.StatusNotFound, "no such request")
		return
	} else if err != nil {
		internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type transferRequest struct {
	Username string `json:"username"`
}

// transferOwnership handles POST /api/documents/{id}/transfer {username}: the
// owner hands the document to an existing member, and becomes an editor
// (recorded as added by themself). Both users' sync connections close with
// 4403, as on any role change.
func (s *Server) transferOwnership(w http.ResponseWriter, r *http.Request) {
	d, ok := s.ownerDocument(w, r)
	if !ok {
		return
	}
	var req transferRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	switch req.Username {
	case "":
		writeError(w, http.StatusBadRequest, "username is required")
		return
	case d.Owner:
		writeError(w, http.StatusBadRequest, "you already own this document")
		return
	}
	if !validUsername(req.Username) {
		writeError(w, http.StatusNotFound, "member not found")
		return
	}
	me := userFrom(r.Context()).ID
	newOwner, err := s.transfer(r.Context(), d.ID, me, req.Username)
	if writeLimitError(w, err) {
		return
	}
	switch {
	case errors.Is(err, errNotFound):
		writeError(w, http.StatusNotFound, "member not found")
		return
	case errors.Is(err, errForbidden), errors.Is(err, pgx.ErrNoRows):
		writeError(w, http.StatusForbidden, "only the owner can transfer the document")
		return
	case err != nil:
		internalError(w, r, err)
		return
	}
	s.hub.closeUserUnlessRoleEverywhere(d.ID, newOwner, roleOwner, "", "role changed")
	s.hub.closeUserUnlessRoleEverywhere(d.ID, me, effectiveRole(roleEditor, deref(d.LinkRole)), roleEditor, "role changed")
	fresh, err := documentFor(r.Context(), s.DB, d.ID, me)
	if err != nil {
		internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, fresh)
}

// transfer makes the member called username the owner of document docID,
// which me must own, and me an editor, in one transaction. errNotFound when
// username is no member, errForbidden when me no longer owns the document,
// a limitError when the document does not fit the new owner's limits.
func (s *Server) transfer(ctx context.Context, docID string, me int64, username string) (newOwner int64, err error) {
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		// The document counts for its new owner, so it must fit their limits.
		// A name that is not a member fails below, before this is reported.
		var targetID int64
		err := tx.QueryRow(ctx, "SELECT id FROM users WHERE username = $1", username).Scan(&targetID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		count, used, err := lockUsage(ctx, tx, targetID)
		if err != nil {
			return err
		}
		// Lock the document so two transfers cannot interleave.
		var owner int64
		if err := tx.QueryRow(ctx, "SELECT owner_id FROM documents WHERE id = $1::uuid FOR UPDATE", docID).Scan(&owner); err != nil {
			return err
		}
		if owner != me {
			return errForbidden
		}
		err = tx.QueryRow(ctx, `
			DELETE FROM doc_members m USING users u
			WHERE m.doc_id = $1::uuid AND m.user_id = u.id AND u.username = $2
			RETURNING m.user_id`, docID, username).Scan(&newOwner)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		if err := s.checkTransferFits(ctx, tx, docID, count, used); err != nil {
			return err
		}
		// me stays on as an editor, which must fit their membership limit.
		var full bool
		if err := tx.QueryRow(ctx, membershipsFullSQL, me, s.Limits.MembershipsPerUser).Scan(&full); err != nil {
			return err
		}
		if full {
			return s.Limits.ownMembershipsError()
		}
		return handOver(ctx, tx, docID, me, newOwner)
	})
	return newOwner, err
}

// checkTransferFits returns a limitError when document docID, its versions
// included, does not fit a new owner who has count documents and used bytes.
func (s *Server) checkTransferFits(ctx context.Context, tx pgx.Tx, docID string, count int, used int64) error {
	var size int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(octet_length(snapshot), 0) + log_bytes + version_bytes
		FROM documents WHERE id = $1::uuid`, docID).Scan(&size)
	if err != nil {
		return err
	}
	if count >= s.Limits.DocumentsPerUser || used+size > s.Limits.StoragePerUser {
		return limitError("the new owner has no room for this document; they must delete some of their own for good first")
	}
	return nil
}

// handOver writes a transfer of document docID from me to newOwner, whose
// membership row is already deleted: me stays as an editor (added by
// themself).
func handOver(ctx context.Context, tx pgx.Tx, docID string, me, newOwner int64) error {
	if _, err := tx.Exec(ctx, "UPDATE documents SET owner_id = $2 WHERE id = $1::uuid", docID, newOwner); err != nil {
		return err
	}
	// The new owner's pending request, if any, is moot now.
	if _, err := tx.Exec(ctx, "DELETE FROM access_requests WHERE doc_id = $1::uuid AND user_id = $2", docID, newOwner); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO doc_members (doc_id, user_id, role, added_by) VALUES ($1::uuid, $2, 'editor', $2)
		ON CONFLICT (doc_id, user_id) DO UPDATE SET role = 'editor'`, docID, me)
	return err
}
