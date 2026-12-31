package store

import (
	"testing"

	entsqlschema "entgo.io/ent/dialect/sql/schema"
	"entgo.io/ent/entc"
	"entgo.io/ent/entc/gen"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/migrate"
)

func TestForeignKeyDeleteActions(t *testing.T) {
	valid := func(action string) bool {
		switch entsqlschema.ReferenceOption(action) {
		case entsqlschema.Cascade, entsqlschema.SetNull, entsqlschema.Restrict:
			return true
		default:
			return false
		}
	}
	// Ent supplies a delete action for an optional edge even when the author
	// omitted it. Check the owning edges as well as the generated SQL schema.
	graph, err := entc.LoadGraph("./schema", &gen.Config{})
	if err != nil {
		t.Fatal(err)
	}
	for _, node := range graph.Nodes {
		for _, edge := range node.Edges {
			if edge.IsInverse() {
				continue
			}
			annotation := edge.EntSQL()
			if annotation == nil || !valid(string(annotation.OnDelete)) {
				t.Errorf("%s.%s must explicitly declare an ON DELETE action", node.Name, edge.Name)
			}
		}
	}
	tables, err := graph.Tables()
	if err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]entsqlschema.ReferenceOption)
	for _, table := range tables {
		for _, key := range table.ForeignKeys {
			expected[key.Symbol] = key.OnDelete
		}
	}
	for _, table := range migrate.Tables {
		for _, key := range table.ForeignKeys {
			if !valid(string(key.OnDelete)) || expected[key.Symbol] != key.OnDelete {
				t.Errorf("%s.%s generated ON DELETE %q, schema declares %q", table.Name, key.Symbol, key.OnDelete, expected[key.Symbol])
			}
			delete(expected, key.Symbol)
		}
	}
	for symbol := range expected {
		t.Errorf("generated schema omits foreign key %s", symbol)
	}
}
