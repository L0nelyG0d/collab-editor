package main

import (
	"encoding/json"
	"testing"
	"time"
)

// The OpenAPI spec marks these fields as required and nullable (#64), so the
// JSON must carry each key even when its value is null; an `omitempty` tag
// would drop it and break the contract.
func TestNullableFieldsAreAlwaysPresent(t *testing.T) {
	link, by, now := "viewer", "amara", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		v    any
		keys []string
		null bool
	}{
		{"document with nulls", documentJSON{}, []string{"linkRole", "viaLink", "trashedAt"}, true},
		{"document with values", documentJSON{LinkRole: &link, ViaLink: true, TrashedAt: &now}, []string{"linkRole", "viaLink", "trashedAt"}, false},
		{"member with nulls", memberJSON{}, []string{"addedBy", "addedAt"}, true},
		{"member with values", memberJSON{AddedBy: &by, AddedAt: &now}, []string{"addedBy", "addedAt"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.v)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			for _, k := range tc.keys {
				v, ok := got[k]
				if !ok {
					t.Fatalf("%s is absent from %s", k, raw)
				}
				if isNull := string(v) == "null"; tc.null && k != "viaLink" && !isNull {
					t.Errorf("%s = %s, want null", k, v)
				} else if !tc.null && isNull {
					t.Errorf("%s is null in %s", k, raw)
				}
			}
		})
	}
}
