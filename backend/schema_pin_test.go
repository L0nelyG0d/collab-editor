package main

import (
	"fmt"
	"strings"
	"testing"
)

// schemaPins holds the SHA-256 of db/schema.sql for every schema version
// (#216). The schema gate applies a file when the database records an older
// version, or the same version with another hash; if a change ships without
// raising "-- schema-version", old and new pods share a version with
// different hashes and each start re-applies its own file (#204 again). The
// pin makes that change fail here instead.
//
// Changing db/schema.sql: raise its "-- schema-version: N" line by one and
// add N with the hash this test prints. Never edit an existing entry: that
// version is already recorded in databases.
var schemaPins = map[int]string{
	1: "bc94aa23761f6f57613976903df09904fe3073d06b804a62bb1ae8f7d120e108",
	2: "d12213d7db85bba66b4d671eadd643d99281d27d5ea6abdeb3f723214de68f38",
	3: "a9dd27eb8e8a832c1affa81d86aaaadd439fa8030e7a62cfd33b02def2563a57",
	4: "a76fd826e9e95860546c8c043e858367a7466120878480a6a737207defd6fe93",
	5: "a8633e00524947765d29d58f84e06d853c2a7e7510bd241c8083b92bf556e4c3",
	6: "1ac9af3225c0c40aad2ac03fed977956326ada1484b9ea8caf220ffd6dd36e18",
}

// checkSchemaPinned reports why sql does not match pins, or nil.
func checkSchemaPinned(sql string, pins map[int]string) error {
	version, err := schemaFileVersion(sql)
	if err != nil {
		return err
	}
	hash := schemaHash(sql)
	latest := 0
	for v := range pins {
		latest = max(latest, v)
	}
	want, ok := pins[version]
	switch {
	case !ok && version == latest+1:
		return fmt.Errorf("schema-version %d is new: add %d: %q to schemaPins", version, version, hash)
	case !ok:
		return fmt.Errorf("schema-version %d skips or goes back: the last pinned version is %d, raise it by one", version, latest)
	case version != latest:
		return fmt.Errorf("schema-version %d is older than the last pinned version %d", version, latest)
	case hash != want:
		return fmt.Errorf("db/schema.sql changed but schema-version %d did not: raise it to %d and add %d: %q to schemaPins", version, latest+1, latest+1, hash)
	}
	return nil
}

func TestSchemaVersionIsPinned(t *testing.T) {
	t.Parallel()
	if err := checkSchemaPinned(schemaSQL, schemaPins); err != nil {
		t.Fatal(err)
	}
}

func TestSchemaPinCatchesAMissedBump(t *testing.T) {
	t.Parallel()
	const v1 = "-- schema-version: 1\nCREATE TABLE IF NOT EXISTS t (n int);\n"
	pins := map[int]string{1: schemaHash(v1)}
	tests := []struct {
		name string
		sql  string
		want string // part of the error; "" means accepted
	}{
		{"unchanged", v1, ""},
		{"changed without a bump", v1 + "CREATE INDEX IF NOT EXISTS t_n ON t (n);\n", "raise it to 2"},
		{"comment-only change without a bump", v1 + "-- a note\n", "raise it to 2"},
		{"bumped but not pinned", strings.Replace(v1, "version: 1", "version: 2", 1), "add 2:"},
		{"version skipped", strings.Replace(v1, "version: 1", "version: 3", 1), "skips or goes back"},
		{"version goes back", strings.Replace(v1, "version: 1", "version: 0", 1), "skips or goes back"},
	}
	for _, tc := range tests {
		err := checkSchemaPinned(tc.sql, pins)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want accepted", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want an error containing %q", tc.name, err, tc.want)
		}
	}
	// An older pinned version than the latest fails too (a revert of the file
	// while the pins moved on).
	pins[2] = "x"
	if err := checkSchemaPinned(v1, pins); err == nil || !strings.Contains(err.Error(), "older") {
		t.Errorf("older version: %v, want an error", err)
	}
}
