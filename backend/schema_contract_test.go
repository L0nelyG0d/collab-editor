package main

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

type schemaContract struct {
	tables  map[string]bool
	columns map[string]schemaColumn
	keys    map[string]bool
}

type schemaColumn struct {
	kind            string
	nullable        bool
	sequenceDefault bool
}

func TestSchemaMatchesPlan(t *testing.T) {
	db := testDB(t)
	for attempt := 1; attempt <= 2; attempt++ {
		if err := applySchema(t.Context(), db); err != nil {
			t.Fatalf("schema application %d: %v", attempt, err)
		}
	}
	want := planSchema(t)
	got := catalogSchema(t, db)
	compareSchemaColumns(t, want.columns, got.columns)
	for _, table := range sortedContractKeys(want.tables) {
		if !got.tables[table] {
			t.Errorf("documented table missing from database: %s", table)
		}
	}
	for _, table := range sortedContractKeys(got.tables) {
		if !want.tables[table] {
			t.Errorf("database table missing from plan: %s", table)
		}
	}
	for _, key := range sortedContractKeys(want.keys) {
		if !got.keys[key] {
			t.Errorf("documented constraint missing from database: %s", key)
		}
	}
	for _, key := range sortedContractKeys(got.keys) {
		if !want.keys[key] {
			t.Errorf("database constraint missing from plan: %s", key)
		}
	}
}

func compareSchemaColumns(t *testing.T, want, got map[string]schemaColumn) {
	t.Helper()
	for name, expected := range want {
		actual, ok := got[name]
		if !ok {
			t.Errorf("documented column missing from database: %s", name)
			continue
		}
		if actual.nullable != expected.nullable {
			t.Errorf("%s nullable = %t, plan requires %t", name, actual.nullable, expected.nullable)
		}
		if expected.kind != "" && actual.kind != expected.kind {
			t.Errorf("%s type = %s, plan requires %s", name, actual.kind, expected.kind)
		}
		if expected.sequenceDefault && !actual.sequenceDefault {
			t.Errorf("%s is documented as bigserial but has no owned sequence default", name)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("database column missing from plan: %s", name)
		}
	}
}

var (
	planFields = regexp.MustCompile(`[^,()]+(?:\([^()]*\)[^,()]*)*`)
	enumValues = regexp.MustCompile(`'([^']+)'`)
	enumCheck  = regexp.MustCompile(`^CHECK \(\(?([a-z_][a-z_0-9]*) = ANY \(ARRAY\[((?:'[a-z_]+'::text)(?:, '[a-z_]+'::text)*)\]\)\)?\)$`)
)

var postgresTypes = map[string]string{
	"bigserial": "bigint", "bigint": "bigint", "uuid": "uuid", "text": "text",
	"bytea": "bytea", "timestamptz": "timestamp with time zone",
	"timestamp with time zone": "timestamp with time zone", "boolean": "boolean", "integer": "integer",
	"jsonb": "jsonb",
}

func planSchema(t *testing.T) schemaContract {
	t.Helper()
	plan, err := os.ReadFile("../_docs/plan.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, found := strings.Cut(string(plan), "\n## Tables ")
	if !found {
		t.Fatal("plan.md: Tables section not found")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	result := schemaContract{make(map[string]bool), make(map[string]schemaColumn), make(map[string]bool)}
	for _, line := range strings.Split(section, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) != 4 || !strings.HasPrefix(line, "| ") {
			continue
		}
		table := strings.TrimSpace(cells[1])
		if table == "table" {
			continue
		}
		result.tables[table] = true
		for _, field := range planFields.FindAllString(cells[2], -1) {
			addPlanField(t, result, table, strings.TrimSpace(field))
		}
	}
	if len(result.columns) == 0 {
		t.Fatal("plan.md: no table columns found")
	}
	return result
}

func addPlanField(t *testing.T, contract schemaContract, table, field string) {
	t.Helper()
	if strings.HasPrefix(field, "pk (") {
		keys := strings.TrimSuffix(strings.TrimPrefix(field, "pk ("), ")")
		contract.keys[constraintKey(table, "pk", keys)] = true
		return
	}
	words := strings.Fields(field)
	if len(words) == 0 {
		return
	}
	name := words[0]
	kind, sequenceDefault, err := documentedColumnType(table, name, words[1:])
	if err != nil {
		t.Fatal(err)
	}
	// The Tables list uses "null" for nullable columns. Ignore the FK's
	// separate ON DELETE SET NULL clause when reading column nullability.
	columnText, _, _ := strings.Cut(field, "(on delete ")
	contract.columns[table+"."+name] = schemaColumn{
		kind: kind, nullable: slices.Contains(strings.Fields(columnText), "null"), sequenceDefault: sequenceDefault,
	}
	addPlanConstraints(t, contract.keys, table, name, field, words)
}

// The plan omits types for users.created_at; documents.owner_id, trashed_at,
// created_at and updated_at; doc_updates.doc_id; doc_members.doc_id, user_id,
// added_by and added_at; access_requests.doc_id, user_id and created_at; and
// doc_versions.doc_id, author_id and created_at. Their other constraints still apply.
func documentedColumnType(table, column string, words []string) (string, bool, error) {
	if len(words) == 0 {
		return "", false, nil
	}
	token := words[0]
	switch token {
	case "fk", "null", "pk", "unique", "default", "in", "not":
		return "", false, nil
	case "timestamp":
		if len(words) >= 4 && strings.Join(words[:4], " ") == "timestamp with time zone" {
			token = "timestamp with time zone"
		}
	}
	kind, ok := postgresTypes[token]
	if !ok {
		return "", false, fmt.Errorf("unknown type token %s for %s.%s in plan.md", token, table, column)
	}
	return kind, token == "bigserial", nil
}

func TestDocumentedColumnType(t *testing.T) {
	tests := []struct {
		name, declaration, kind string
		sequenceDefault         bool
	}{
		{name: "omitted", declaration: "fk users"},
		{name: "integer", declaration: "integer", kind: "integer"},
		{name: "boolean", declaration: "boolean null", kind: "boolean"},
		{name: "bigserial", declaration: "bigserial pk", kind: "bigint", sequenceDefault: true},
		{name: "timestamp alias", declaration: "timestamptz", kind: "timestamp with time zone"},
		{name: "timestamp", declaration: "timestamp with time zone", kind: "timestamp with time zone"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			kind, sequenceDefault, err := documentedColumnType("documents", "title", strings.Fields(test.declaration))
			if err != nil || kind != test.kind || sequenceDefault != test.sequenceDefault {
				t.Fatalf("type = %q, sequence default = %t, error = %v; want %q and %t",
					kind, sequenceDefault, err, test.kind, test.sequenceDefault)
			}
		})
	}
	t.Run("unknown", func(t *testing.T) {
		_, _, err := documentedColumnType("documents", "title", []string{"unrecognized"})
		if err == nil || err.Error() != "unknown type token unrecognized for documents.title in plan.md" {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func addPlanConstraints(t *testing.T, keys map[string]bool, table, column, field string, words []string) {
	t.Helper()
	if slices.Contains(words, "pk") {
		keys[constraintKey(table, "pk", column)] = true
	}
	if slices.Contains(words, "unique") {
		keys[constraintKey(table, "unique", column)] = true
	}
	if index := slices.Index(words, "fk"); index >= 0 {
		reference := documentedForeignTable(t, column, words[index+1:])
		keys[foreignKey(table, column, reference, "id", documentedDeleteAction(field))] = true
	}
	if _, values, ok := strings.Cut(field, " in ("); ok {
		keys[checkKey(table, column, values)] = true
	}
}

func documentedForeignTable(t *testing.T, column string, words []string) string {
	t.Helper()
	if len(words) > 0 && words[0] != "cascade" {
		return words[0]
	}
	// The plan abbreviates references using these names.
	switch column {
	case "doc_id":
		return "documents"
	case "user_id":
		return "users"
	default:
		t.Fatalf("plan.md: missing foreign table for %s", column)
		return ""
	}
}

func documentedDeleteAction(field string) string {
	switch {
	case strings.Contains(field, "set null"):
		return "n"
	case strings.Contains(field, "cascade"):
		return "c"
	default:
		return "a" // PostgreSQL's default NO ACTION.
	}
}

func constraintKey(table, kind, columns string) string {
	return fmt.Sprintf("%s %s (%s)", table, kind, columns)
}

func foreignKey(table, columns, target, targetColumns, action string) string {
	return fmt.Sprintf("%s fk (%s) -> %s (%s), delete action %s", table, columns, target, targetColumns, action)
}

func checkKey(table, column, expression string) string {
	values := make([]string, 0)
	for _, match := range enumValues.FindAllStringSubmatch(expression, -1) {
		values = append(values, match[1])
	}
	slices.Sort(values)
	return fmt.Sprintf("%s check %s IN (%s)", table, column, strings.Join(values, ", "))
}

func catalogSchema(t *testing.T, db *pgxpool.Pool) schemaContract {
	t.Helper()
	tables, columns := catalogColumns(t, db)
	return schemaContract{tables, columns, catalogConstraints(t, db)}
}

func catalogColumns(t *testing.T, db *pgxpool.Pool) (map[string]bool, map[string]schemaColumn) {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		SELECT t.table_name, COALESCE(c.column_name, ''), COALESCE(c.data_type, ''),
		       COALESCE(c.is_nullable = 'YES', false),
		       COALESCE(c.column_default LIKE 'nextval(%' AND
		           pg_get_serial_sequence(format('%I.%I', t.table_schema, t.table_name), c.column_name)::regclass
		           = substring(c.column_default from $pattern$^nextval\('([^']+)'::regclass\)$pattern$)::regclass,
		           false)
		FROM information_schema.tables t
		LEFT JOIN information_schema.columns c USING (table_catalog, table_schema, table_name)
		WHERE t.table_schema = current_schema() AND t.table_type = 'BASE TABLE'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	tables := make(map[string]bool)
	result := make(map[string]schemaColumn)
	for rows.Next() {
		var table, column string
		var actual schemaColumn
		if err := rows.Scan(&table, &column, &actual.kind, &actual.nullable, &actual.sequenceDefault); err != nil {
			t.Fatal(err)
		}
		tables[table] = true
		if column != "" {
			result[table+"."+column] = actual
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables, result
}

func catalogConstraints(t *testing.T, db *pgxpool.Pool) map[string]bool {
	t.Helper()
	rows, err := db.Query(t.Context(), `
		SELECT source.relname, c.contype::text, COALESCE(target.relname, ''),
		       c.confdeltype::text, pg_get_constraintdef(c.oid, true),
		       ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(num, ord)
		             JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.num ORDER BY k.ord),
		       ARRAY(SELECT a.attname::text FROM unnest(c.confkey) WITH ORDINALITY k(num, ord)
		             JOIN pg_attribute a ON a.attrelid = c.confrelid AND a.attnum = k.num ORDER BY k.ord)
		FROM pg_constraint c
		JOIN pg_class source ON source.oid = c.conrelid
		JOIN pg_namespace ns ON ns.oid = source.relnamespace
		LEFT JOIN pg_class target ON target.oid = c.confrelid
		WHERE ns.nspname = current_schema() AND c.contype IN ('p', 'u', 'f', 'c')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	result := make(map[string]bool)
	for rows.Next() {
		var table, kind, target, action, definition string
		var columns, targetColumns []string
		if err := rows.Scan(&table, &kind, &target, &action, &definition, &columns, &targetColumns); err != nil {
			t.Fatal(err)
		}
		key := catalogConstraintKey(table, kind, target, action, definition, columns, targetColumns)
		result[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func catalogConstraintKey(table, kind, target, action, definition string, columns, targetColumns []string) string {
	names := strings.Join(columns, ", ")
	switch kind {
	case "p":
		return constraintKey(table, "pk", names)
	case "u":
		return constraintKey(table, "unique", names)
	case "f":
		return foreignKey(table, names, target, strings.Join(targetColumns, ", "), action)
	default:
		if match := enumCheck.FindStringSubmatch(definition); match != nil {
			return checkKey(table, match[1], match[2])
		}
		return table + " " + definition
	}
}
