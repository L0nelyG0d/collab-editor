package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// Storage limits (#33). Everything counts for the document's owner, the trash
// included, because it takes space until it is deleted for good. Exceeding a
// limit answers 422 with a message for the user; a sync connection closes
// with closeStorageFull.
type limits struct {
	DocumentsPerUser    int
	VersionsPerDocument int
	StoragePerUser      int64 // bytes of snapshots, update log and versions
	// MembershipsPerUser bounds the documents a user is a member of (not
	// the owner), because every page of their document list reads all of
	// their memberships (#207, listSQL). Concurrent additions can pass it by
	// the requests that race; it bounds a cost, it is not a quota.
	MembershipsPerUser int
}

// defaultLimits are temporary values, to be reviewed with real usage.
var defaultLimits = limits{DocumentsPerUser: 100, VersionsPerDocument: 50, StoragePerUser: 200 << 20, MembershipsPerUser: 1000}

// limitsFromEnv overrides defaultLimits with MAX_DOCUMENTS_PER_USER,
// MAX_VERSIONS_PER_DOCUMENT, MAX_STORAGE_MB_PER_USER and
// MAX_MEMBERSHIPS_PER_USER.
func limitsFromEnv(getenv func(string) string) (limits, error) {
	l := defaultLimits
	storageMB := int(l.StoragePerUser >> 20)
	for name, dst := range map[string]*int{
		"MAX_DOCUMENTS_PER_USER":    &l.DocumentsPerUser,
		"MAX_VERSIONS_PER_DOCUMENT": &l.VersionsPerDocument,
		"MAX_STORAGE_MB_PER_USER":   &storageMB,
		"MAX_MEMBERSHIPS_PER_USER":  &l.MembershipsPerUser,
	} {
		v := getenv(name)
		if v == "" {
			continue
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 1_000_000 {
			return l, fmt.Errorf("%s must be a whole number from 1 to 1000000", name)
		}
		*dst = n
	}
	l.StoragePerUser = int64(storageMB) << 20
	return l, nil
}

// limitError is a limit that was reached; its text is shown to the user.
type limitError string

func (e limitError) Error() string { return string(e) }

// writeLimitError answers 422 when err is a limitError.
func writeLimitError(w http.ResponseWriter, err error) bool {
	var le limitError
	if !errors.As(err, &le) {
		return false
	}
	writeError(w, http.StatusUnprocessableEntity, le.Error())
	return true
}

func (l limits) documentsError() error {
	return limitError(fmt.Sprintf("you have reached the limit of %d documents, the trash included; delete some for good to make room", l.DocumentsPerUser))
}

func (l limits) versionsError() error {
	return limitError(fmt.Sprintf("this document has reached the limit of %d saved versions; delete a version or make a copy of the document to save more", l.VersionsPerDocument))
}

func (l limits) storageError() error {
	return limitError(fmt.Sprintf("the owner's storage of %d MB is full; documents must be deleted for good to make room", l.StoragePerUser>>20))
}

func (l limits) membershipsError() error {
	return limitError(fmt.Sprintf("this user is already a member of %d documents, the most allowed; they must leave one before they can be added", l.MembershipsPerUser))
}

func (l limits) ownMembershipsError() error {
	return limitError(fmt.Sprintf("you are already a member of %d documents, the most allowed, and would stay on this one as an editor; leave one first", l.MembershipsPerUser))
}

// membershipsFullSQL is true when user $1 is a member of at least $2
// documents; it counts no further than $2.
const membershipsFullSQL = `SELECT count(*) >= $2 FROM (SELECT 1 FROM doc_members WHERE user_id = $1 LIMIT $2) m`

// usageSQL counts the documents of user $1 and the bytes stored for them:
// snapshots, update log and versions. It is the full recount that the
// counters in user_usage replace (#180): triggers (db/schema.sql) keep them
// equal to it, and tests compare the two. A fixed query: the user is always
// a bound argument.
const usageSQL = `SELECT (SELECT count(*) FROM documents WHERE owner_id = $1),
	(SELECT COALESCE(sum(COALESCE(octet_length(snapshot), 0) + log_bytes), 0) FROM documents WHERE owner_id = $1)
	+ (SELECT COALESCE(sum(octet_length(x.state)), 0) FROM doc_versions x JOIN documents o ON o.id = x.doc_id WHERE o.owner_id = $1)`

// lockUsage locks userID's account against other limited writes until tx ends
// and returns what it holds. tx must be READ COMMITTED: the counters are read
// by a statement of their own, after the lock is granted, so they include
// what the previous lock holder committed. Take this lock before any lock on
// a document, always in that order.
func lockUsage(ctx context.Context, tx pgx.Tx, userID int64) (documents int, bytes int64, err error) {
	// NO KEY UPDATE does not block inserts that only reference the user.
	if _, err = tx.Exec(ctx, "SELECT 1 FROM users WHERE id = $1 FOR NO KEY UPDATE", userID); err != nil {
		return 0, 0, err
	}
	return usageOf(ctx, tx, userID)
}

// usageOf reads userID's counters (O(1), #180).
func usageOf(ctx context.Context, tx pgx.Tx, userID int64) (documents int, bytes int64, err error) {
	err = tx.QueryRow(ctx, "SELECT docs_count, stored_bytes FROM user_usage WHERE user_id = $1", userID).Scan(&documents, &bytes)
	return documents, bytes, err
}

var (
	// errStorageFull: a live write does not fit the owner's storage.
	errStorageFull = errors.New("storage full")
	// errOwnerChanged: the document changed owner after its owner was locked.
	errOwnerChanged = errors.New("owner changed")
)

// lockDocumentOwner locks the account of document docID's owner like
// lockUsage and returns the owner and the bytes stored for them. A transfer
// may commit between the two steps; callers compare the owner they then read
// under the document's row lock.
func lockDocumentOwner(ctx context.Context, tx pgx.Tx, docID string) (owner, bytes int64, err error) {
	err = tx.QueryRow(ctx, `SELECT u.id FROM documents d JOIN users u ON u.id = d.owner_id
		WHERE d.id = $1::uuid FOR NO KEY UPDATE OF u`, docID).Scan(&owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, errNotFound
	}
	if err != nil {
		return 0, 0, err
	}
	_, bytes, err = usageOf(ctx, tx, owner)
	return owner, bytes, err
}

// lockOwnerForShare locks the account of document docID's owner like
// lockDocumentOwner, then the document's row FOR SHARE: that waits for a
// transfer in progress and keeps a new one from committing before tx ends,
// so what tx stores counts for the owner whose storage it checked.
// errOwnerChanged when a transfer committed between the two locks.
func lockOwnerForShare(ctx context.Context, tx pgx.Tx, docID string) (bytes int64, err error) {
	owner, bytes, err := lockDocumentOwner(ctx, tx, docID)
	if err != nil {
		return 0, err
	}
	var now int64
	if err := tx.QueryRow(ctx, "SELECT owner_id FROM documents WHERE id = $1::uuid FOR SHARE", docID).Scan(&now); err != nil {
		return 0, err
	}
	if now != owner {
		return 0, errOwnerChanged
	}
	return bytes, nil
}

// compactedBytesSQL is what a COMPACT at seq $2 replaces in document $1:
// the snapshot and the log rows up to $2 (later rows stay).
const compactedBytesSQL = `SELECT COALESCE(octet_length(d.snapshot), 0)
	+ (SELECT COALESCE(sum(octet_length(data)), 0) FROM doc_updates WHERE doc_id = d.id AND seq <= $2)
	FROM documents d WHERE d.id = $1::uuid`

// documentBytesSQL is the size of document $1 without its versions.
const documentBytesSQL = `SELECT COALESCE(octet_length(d.snapshot), 0) + d.log_bytes
	FROM documents d WHERE d.id = $1::uuid`
