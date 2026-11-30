package emberdb

import (
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

func openKV(t *testing.T) *db.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "kv.db"), &db.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func usersTable() *table {
	return &table{id: 1, name: "users", pk: 0, nextRowID: 42, cols: []column{
		{name: "id", typ: sql.TypeInteger},
		{name: "name", typ: sql.TypeText, notNull: true},
	}}
}

func TestTableRoundTrip(t *testing.T) {
	logs := &table{id: 7, name: "log", pk: -1, nextRowID: 1, cols: []column{{name: "line", typ: sql.TypeText}}}
	for _, tb := range []*table{usersTable(), logs} {
		got, err := decodeTable(tb.name, encodeTable(tb))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, tb) {
			t.Fatalf("got %+v, want %+v", got, tb)
		}
	}
	good := encodeTable(usersTable())
	for n := 0; n < len(good); n++ {
		if _, err := decodeTable("users", good[:n]); err == nil {
			t.Fatalf("a schema cut to %d of %d bytes decoded without error", n, len(good))
		}
	}

	// Indexes come after the columns. A schema cut right before them reads
	// as the table without indexes, which is what a file from before indexes
	// holds; a cut anywhere else is an error.
	indexed := usersTable()
	indexed.indexes = []*index{{name: "users_name", id: 9, col: 1}, {name: "u", id: 12, col: 0, unique: true}}
	full := encodeTable(indexed)
	got, err := decodeTable("users", full)
	if err != nil || !reflect.DeepEqual(got, indexed) {
		t.Fatalf("with indexes: got %+v, %v", got, err)
	}
	for n := 0; n < len(full); n++ {
		got, err := decodeTable("users", full[:n])
		if err == nil && (n != len(good) || !reflect.DeepEqual(got, usersTable())) {
			t.Fatalf("a schema with indexes cut to %d of %d bytes decoded as %+v", n, len(full), got)
		}
	}
}

func TestCreateSQL(t *testing.T) {
	want := "CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)"
	if got := usersTable().createSQL(); got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestCatalogInTransaction(t *testing.T) {
	d := openKV(t)
	tx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if id, err := newTableID(tx); err != nil || id != 1 {
		t.Fatalf("first table id = %d, %v", id, err)
	}
	b := usersTable()
	b.name = "b"
	a := &table{id: 5, name: "a", pk: -1, nextRowID: 1, cols: []column{{name: "x", typ: sql.TypeInteger}}}
	for _, tb := range []*table{b, a} {
		if err := putTable(tx, tb); err != nil {
			t.Fatal(err)
		}
	}
	// A row key must not confuse the scan over the catalog.
	if err := tx.Put(rowKey(1, int64(1)), encodeRow([]interface{}{int64(1), "x"})); err != nil {
		t.Fatal(err)
	}
	if id, err := newTableID(tx); err != nil || id != 6 {
		t.Fatalf("next table id = %d, %v; want 6", id, err)
	}
	got, err := getTable(tx, "b")
	if err != nil || got.id != 1 || len(got.cols) != 2 {
		t.Fatalf("getTable(b) = %+v, %v", got, err)
	}
	if _, err := getTable(tx, "zzz"); err == nil || err.Error() != "no such table: zzz" {
		t.Fatalf("missing table error = %v", err)
	}
	list, err := listTables(tx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tb := range list {
		names = append(names, tb.name)
	}
	if fmt.Sprint(names) != "[a b]" {
		t.Fatalf("tables = %v, want [a b]", names)
	}
}
