package main

import (
	"context"
	"sync"
	"testing"
)

func TestSchemaIsIdempotent(t *testing.T) {
	db := testDB(t)
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- applySchema(context.Background(), db)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("applySchema again: %v", err)
		}
	}
	for _, table := range []string{"users", "documents", "doc_updates", "doc_members", "doc_versions"} {
		var ok bool
		if err := db.QueryRow(context.Background(), "SELECT to_regclass($1) IS NOT NULL", table).Scan(&ok); err != nil || !ok {
			t.Errorf("table %s missing (err %v)", table, err)
		}
	}
}
