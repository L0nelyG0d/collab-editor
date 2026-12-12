package main

import (
	"context"
	"strings"
	"testing"
)

// Regression tests for #92: the storage limit reads documents.log_bytes,
// which triggers keep equal to the bytes of the document's update log, so a
// live write no longer sums every log row of the owner under the lock.

// logBytes returns the counter and the real size of document id's log.
func logBytes(t *testing.T, id string) (counter, actual int64) {
	t.Helper()
	err := testDB(t).QueryRow(context.Background(),
		`SELECT log_bytes, (SELECT COALESCE(sum(octet_length(data)), 0) FROM doc_updates WHERE doc_id = $1::uuid)
		FROM documents WHERE id = $1::uuid`, id).Scan(&counter, &actual)
	if err != nil {
		t.Fatal(err)
	}
	return counter, actual
}

func checkLogBytes(t *testing.T, step, id string, want int64) {
	t.Helper()
	counter, actual := logBytes(t, id)
	if counter != actual || actual != want {
		t.Fatalf("%s: log_bytes = %d, log holds %d bytes, want %d", step, counter, actual, want)
	}
}

func TestLogBytesFollowsTheUpdateLog(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Counted")["id"].(string)
	other := c.createDoc("Copy target")["id"].(string)
	db := testDB(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	checkLogBytes(t, "new document", id, 0)

	// A live write, as storeUpdate does it, and a multi-row insert.
	w, _, _ := env.join(c, id)
	w.send(updateFrame(1, "hello"))
	w.expectAck(1)
	exec(`INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 2, 'ab'), ($1::uuid, 3, 'cde')`, id)
	checkLogBytes(t, "inserts", id, 5+2+3)

	exec(`UPDATE doc_updates SET data = 'abcdefgh' WHERE doc_id = $1::uuid AND seq = 2`, id)
	checkLogBytes(t, "update of a row", id, 5+8+3)

	// Copying the log, as a document copy does, counts for the copy only.
	exec(`INSERT INTO doc_updates (doc_id, seq, data) SELECT $2::uuid, seq, data FROM doc_updates WHERE doc_id = $1::uuid`, id, other)
	checkLogBytes(t, "copied rows", other, 16)
	checkLogBytes(t, "source after copy", id, 16)

	// Compaction deletes the rows up to a seq.
	exec(`DELETE FROM doc_updates WHERE doc_id = $1::uuid AND seq <= 2`, id)
	checkLogBytes(t, "compaction", id, 3)

	// Deleting a document for good cascades to its log without an error.
	exec(`DELETE FROM documents WHERE id = $1::uuid`, other)
	var n int
	if err := db.QueryRow(ctx, `SELECT count(*) FROM doc_updates WHERE doc_id = $1::uuid`, other).Scan(&n); err != nil || n != 0 {
		t.Fatalf("log rows left after delete: %d (%v)", n, err)
	}
}

// The schema backfills a counter that is still NULL, and a second run leaves
// correct counters alone. Not parallel: it drops NOT NULL for a moment, which
// the schema contract test would see.
func TestLogBytesBackfill(t *testing.T) {
	env := newTestEnv(t)
	c, _ := env.registered()
	id := c.createDoc("Backfilled")["id"].(string)
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `INSERT INTO doc_updates (doc_id, seq, data) VALUES ($1::uuid, 1, 'four')`, id); err != nil {
		t.Fatal(err)
	}
	// What a document written before the column existed looks like.
	if _, err := db.Exec(ctx, `ALTER TABLE documents ALTER COLUMN log_bytes DROP NOT NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE documents SET log_bytes = NULL WHERE id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if err := applySchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	checkLogBytes(t, "after backfill", id, 4)
	if err := applySchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	checkLogBytes(t, "after a second run", id, 4)
}

// The usage query that every live write runs under the owner's lock must not
// read the update log: its cost would then grow with the owner's log rows.
func TestUsageQueryDoesNotReadTheUpdateLog(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	for name, query := range map[string]string{"usageSQL": usageSQL, "documentBytesSQL": documentBytesSQL} {
		arg := any(int64(1))
		if name == "documentBytesSQL" {
			arg = "00000000-0000-0000-0000-000000000000"
		}
		rows, err := db.Query(context.Background(), "EXPLAIN "+query, arg)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(line + "\n")
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(plan.String(), "doc_updates") {
			t.Errorf("%s reads doc_updates:\n%s", name, plan.String())
		}
	}
}
