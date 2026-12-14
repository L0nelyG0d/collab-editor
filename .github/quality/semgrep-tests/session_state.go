// Rule tests for go-session-state-through-pool (#231), run with
// semgrep --test --config .github/quality/semgrep.yml .github/quality/semgrep-tests/
// Not compiled: it only feeds the rule.
package fixtures

func sessionState(db Pool) {
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "SET statement_timeout = '7ms'")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, `set search_path TO pg_catalog`)
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "SET SESSION lock_timeout = 100")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "SELECT 1; SET work_mem = '64MB'")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "SELECT set_config('app.user_id', $1, false)", id)
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "SELECT pg_advisory_lock(4242)")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "SELECT pg_try_advisory_lock($1)", key)
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "LISTEN doc_updates")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "PREPARE q AS SELECT 1")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "CREATE TEMP TABLE t (n int)")
	// ruleid: go-session-state-through-pool
	db.Exec(ctx, "CREATE TEMPORARY TABLE t (n int)")
}

func transactionState(tx Tx) {
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SET LOCAL lock_timeout = '2s'")
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE")
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SET CONSTRAINTS ALL DEFERRED")
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SELECT set_config('app.user_id', $1, true)", id)
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", key)
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SELECT pg_try_advisory_xact_lock(222, $1)", bucket)
	// ok: go-session-state-through-pool
	tx.Exec(ctx, `UPDATE documents
		SET title = $2 WHERE id = $1`, id, title)
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "UPDATE users SET password_hash = $2 WHERE id = $1", id, hash)
	// ok: go-session-state-through-pool
	tx.Exec(ctx, "SELECT pg_notify('doc_updates', $1)", payload)
}
