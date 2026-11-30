package emberdb

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

// The catalog keeps the schema of every table in the same B+tree as the
// rows, under the key 'c' + table name. Statements read it from their own
// transaction, so a table created in a transaction that rolls back is gone
// with it, and there is no cache to get out of date.

// column is one column of a table.
type column struct {
	name    string
	typ     sql.Type
	notNull bool
}

// table is the schema of a table.
type table struct {
	id        uint32
	name      string
	cols      []column
	pk        int   // index of the primary key column, or -1 for a hidden rowid
	nextRowID int64 // next automatic key, for a hidden rowid or an INTEGER primary key
	indexes   []*index
}

// column returns the index of the named column.
func (t *table) column(name string) (int, bool) {
	for i, c := range t.cols {
		if c.name == name {
			return i, true
		}
	}
	return -1, false
}

// createSQL gives the CREATE TABLE statement for the table.
func (t *table) createSQL() string {
	s := &sql.CreateTable{Name: t.name}
	for i, c := range t.cols {
		s.Columns = append(s.Columns, sql.ColumnDef{Name: c.name, Type: c.typ, PrimaryKey: i == t.pk, NotNull: c.notNull})
	}
	return s.String()
}

func catalogKey(name string) []byte { return append([]byte{prefixCatalog}, name...) }

var errBadSchema = errors.New("emberdb: damaged table schema")

// encodeTable encodes a schema: the table id, the next automatic key, the
// primary key column, and the columns with their names, types and NOT NULL
// flags. A table with indexes has them at the end, each with its name, id,
// column and UNIQUE flag; one without has nothing there, as before indexes
// existed.
func encodeTable(t *table) []byte {
	b := binary.BigEndian.AppendUint32(nil, t.id)
	b = binary.AppendVarint(b, t.nextRowID)
	b = binary.AppendVarint(b, int64(t.pk))
	b = binary.AppendUvarint(b, uint64(len(t.cols)))
	for _, c := range t.cols {
		b = binary.AppendUvarint(b, uint64(len(c.name)))
		b = append(b, c.name...)
		notNull := byte(0)
		if c.notNull {
			notNull = 1
		}
		b = append(b, byte(c.typ), notNull)
	}
	if len(t.indexes) > 0 {
		b = binary.AppendUvarint(b, uint64(len(t.indexes)))
		for _, ix := range t.indexes {
			b = binary.AppendUvarint(b, uint64(len(ix.name)))
			b = append(b, ix.name...)
			b = binary.BigEndian.AppendUint32(b, ix.id)
			b = binary.AppendUvarint(b, uint64(ix.col))
			unique := byte(0)
			if ix.unique {
				unique = 1
			}
			b = append(b, unique)
		}
	}
	return b
}

// decodeIndexes reads the index definitions at the end of a schema and
// returns what is left after them.
func decodeIndexes(b []byte, ncols int) ([]*index, []byte, error) {
	n, k := binary.Uvarint(b)
	if k <= 0 || n == 0 || n > uint64(len(b)) {
		return nil, nil, errBadSchema
	}
	b = b[k:]
	var list []*index
	for i := uint64(0); i < n; i++ {
		l, k := binary.Uvarint(b)
		if k <= 0 || l > uint64(len(b)-k) {
			return nil, nil, errBadSchema
		}
		ix := &index{name: string(b[k : k+int(l)])}
		b = b[k+int(l):]
		if len(b) < 4 {
			return nil, nil, errBadSchema
		}
		ix.id = binary.BigEndian.Uint32(b)
		b = b[4:]
		col, k := binary.Uvarint(b)
		if k <= 0 || col >= uint64(ncols) || len(b) < k+1 {
			return nil, nil, errBadSchema
		}
		ix.col, ix.unique = int(col), b[k] == 1
		b = b[k+1:]
		list = append(list, ix)
	}
	return list, b, nil
}

// decodeTable reverses encodeTable. Damaged input gives an error.
func decodeTable(name string, b []byte) (*table, error) {
	if len(b) < 4 {
		return nil, errBadSchema
	}
	t := &table{name: name, id: binary.BigEndian.Uint32(b)}
	b = b[4:]
	var k int
	if t.nextRowID, k = binary.Varint(b); k <= 0 {
		return nil, errBadSchema
	}
	b = b[k:]
	pk, k := binary.Varint(b)
	if k <= 0 {
		return nil, errBadSchema
	}
	b = b[k:]
	n, k := binary.Uvarint(b)
	if k <= 0 || n == 0 || n > uint64(len(b)) {
		return nil, errBadSchema
	}
	b = b[k:]
	for i := uint64(0); i < n; i++ {
		l, k := binary.Uvarint(b)
		if k <= 0 || l > uint64(len(b)-k) || len(b)-k-int(l) < 2 {
			return nil, errBadSchema
		}
		b = b[k:]
		c := column{name: string(b[:l]), typ: sql.Type(b[l]), notNull: b[l+1] == 1}
		if c.typ != sql.TypeInteger && c.typ != sql.TypeText {
			return nil, errBadSchema
		}
		b = b[l+2:]
		t.cols = append(t.cols, c)
	}
	if len(b) > 0 {
		var err error
		if t.indexes, b, err = decodeIndexes(b, len(t.cols)); err != nil {
			return nil, err
		}
	}
	if len(b) != 0 || pk < -1 || pk >= int64(len(t.cols)) {
		return nil, errBadSchema
	}
	t.pk = int(pk)
	return t, nil
}

// getTable reads the schema of a table and requires that it exists.
func getTable(tx *db.Tx, name string) (*table, error) {
	t, err := lookupTable(tx, name)
	if err == nil && t == nil {
		return nil, fmt.Errorf("no such table: %s", name)
	}
	return t, err
}

// lookupTable returns nil without an error only when the table is absent.
func lookupTable(tx *db.Tx, name string) (*table, error) {
	b, found, err := tx.Get(catalogKey(name))
	if err != nil || !found {
		return nil, err
	}
	return decodeTable(name, b)
}

// putTable writes the schema of a table.
func putTable(tx *db.Tx, t *table) error {
	return tx.Put(catalogKey(t.name), encodeTable(t))
}

// listTables returns every table, sorted by name.
func listTables(tx *db.Tx) ([]*table, error) {
	var tables []*table
	var bad error
	err := tx.ScanFrom([]byte{prefixCatalog}, func(k, v []byte) bool {
		if len(k) == 0 || k[0] != prefixCatalog {
			return false
		}
		t, err := decodeTable(string(k[1:]), v)
		if err != nil {
			bad = err
			return false
		}
		tables = append(tables, t)
		return true
	})
	if err == nil {
		err = bad
	}
	return tables, err
}

// newTableID returns an id one above the largest in use.
func newTableID(tx *db.Tx) (uint32, error) {
	tables, err := listTables(tx)
	if err != nil {
		return 0, err
	}
	var max uint32
	for _, t := range tables {
		if t.id > max {
			max = t.id
		}
		for _, ix := range t.indexes {
			if ix.id > max {
				max = ix.id
			}
		}
	}
	return max + 1, nil
}
