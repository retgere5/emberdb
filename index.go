package emberdb

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

// A secondary index keeps, for every row of its table, an entry in the same
// B+tree as the rows: the key is the index prefix, the row's value of the
// indexed column, and the row's primary key, and the value is empty. The
// entries of one value sit together, in primary key order, so a lookup is a
// short scan, and the row key can be read back from the end of the entry.
// The index definitions live in the table's schema.

// index is a secondary index on one column of a table.
type index struct {
	name   string
	id     uint32
	col    int // the indexed column
	unique bool
}

// createSQL gives the CREATE INDEX statement for the index.
func (ix *index) createSQL(t *table) string {
	return (&sql.CreateIndex{Name: ix.name, Table: t.name, Column: t.cols[ix.col].name, Unique: ix.unique}).String()
}

func uniqueFailed(t *table, ix *index) error {
	return fmt.Errorf("UNIQUE constraint failed: %s.%s", t.name, t.cols[ix.col].name)
}

var errBadIndex = errors.New("emberdb: damaged index entry")

// findIndex returns the index with the given name and its table, or nil
// when there is none.
func findIndex(tx *db.Tx, name string) (*table, *index, error) {
	tables, err := listTables(tx)
	if err != nil {
		return nil, nil, err
	}
	for _, t := range tables {
		for _, ix := range t.indexes {
			if ix.name == name {
				return t, ix, nil
			}
		}
	}
	return nil, nil, nil
}

func (x *executor) createIndex(s *sql.CreateIndex) (*Result, error) {
	if _, ix, err := findIndex(x.tx, s.Name); err != nil {
		return nil, err
	} else if ix != nil {
		if s.IfNotExists {
			return &Result{}, nil
		}
		return nil, fmt.Errorf("index %s already exists", s.Name)
	}
	t, err := getTable(x.tx, s.Table)
	if err != nil {
		return nil, err
	}
	col, ok := t.column(s.Column)
	if !ok {
		return nil, fmt.Errorf("no such column: %s", s.Column)
	}
	id, err := newTableID(x.tx)
	if err != nil {
		return nil, err
	}
	ix := &index{name: s.Name, id: id, col: col, unique: s.Unique}
	// Build every entry, and check that a unique index has no duplicates,
	// before writing any of them.
	var entries [][]byte
	seen := map[string]bool{}
	if err := x.scan(t, tablePrefix(t.id), func(key []byte, row []interface{}) (bool, error) {
		v := row[col]
		if ix.unique && v != nil {
			k := string(appendIndexValue(nil, v))
			if seen[k] {
				return false, uniqueFailed(t, ix)
			}
			seen[k] = true
		}
		e, err := x.entryKey(ix, v, key)
		if err != nil {
			return false, err
		}
		entries = append(entries, e)
		return true, nil
	}); err != nil {
		return nil, err
	}
	for _, e := range entries {
		if err := x.tx.Put(e, nil); err != nil {
			return nil, err
		}
	}
	t.indexes = append(t.indexes, ix)
	return &Result{}, putTable(x.tx, t)
}

func (x *executor) dropIndex(s *sql.DropIndex) (*Result, error) {
	t, ix, err := findIndex(x.tx, s.Name)
	if err != nil {
		return nil, err
	}
	if ix == nil {
		if s.IfExists {
			return &Result{}, nil
		}
		return nil, fmt.Errorf("no such index: %s", s.Name)
	}
	if err := x.deleteEntries(ix); err != nil {
		return nil, err
	}
	for i, other := range t.indexes {
		if other == ix {
			t.indexes = append(t.indexes[:i], t.indexes[i+1:]...)
			break
		}
	}
	return &Result{}, putTable(x.tx, t)
}

// deleteEntries deletes every entry of an index.
func (x *executor) deleteEntries(ix *index) error {
	p := indexPrefix(ix.id)
	var keys [][]byte
	if err := x.tx.ScanFrom(p, func(k, _ []byte) bool {
		if !bytes.HasPrefix(k, p) {
			return false
		}
		keys = append(keys, append([]byte(nil), k...))
		return true
	}); err != nil {
		return err
	}
	for _, k := range keys {
		if _, err := x.tx.Delete(k); err != nil {
			return err
		}
	}
	return nil
}

// entryKey is the key of a row's entry in an index, checked against the
// largest entry the store takes.
func (x *executor) entryKey(ix *index, v interface{}, rowKey []byte) ([]byte, error) {
	e := indexKey(ix, v, rowKey)
	if len(e) > x.maxEntry {
		return nil, fmt.Errorf("index entry too large (%d bytes, limit %d)", len(e), x.maxEntry)
	}
	return e, nil
}

// valueTaken reports whether a row of t, other than the rows in leaving
// (by row key), has the value v in the index ix.
func (x *executor) valueTaken(t *table, ix *index, v interface{}, leaving map[string]bool) (bool, error) {
	p := appendIndexValue(indexPrefix(ix.id), v)
	taken := false
	err := x.tx.ScanFrom(p, func(k, _ []byte) bool {
		if !bytes.HasPrefix(k, p) {
			return false
		}
		if !leaving[string(append(tablePrefix(t.id), k[len(p):]...))] {
			taken = true
			return false
		}
		return true
	})
	return taken, err
}

// checkUnique checks the values that rows are about to take in the unique
// indexes of t: no two of them may be equal, and none may belong to a row
// that is not in leaving. NULL is never a duplicate.
func (x *executor) checkUnique(t *table, rows [][]interface{}, leaving map[string]bool) error {
	for _, ix := range t.indexes {
		if !ix.unique {
			continue
		}
		seen := map[string]bool{}
		for _, row := range rows {
			v := row[ix.col]
			if v == nil {
				continue
			}
			k := string(appendIndexValue(nil, v))
			if seen[k] {
				return uniqueFailed(t, ix)
			}
			seen[k] = true
			if taken, err := x.valueTaken(t, ix, v, leaving); err != nil {
				return err
			} else if taken {
				return uniqueFailed(t, ix)
			}
		}
	}
	return nil
}

// rowAt reads the row with the given key. A row that an index entry points
// to must exist.
func (x *executor) rowAt(t *table, key []byte) ([]interface{}, error) {
	b, found, err := x.tx.Get(key)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errBadIndex
	}
	row, err := decodeRow(b)
	if err == nil && len(row) != len(t.cols) {
		err = errBadRow
	}
	return row, err
}

// indexKeys returns the keys of the rows whose value in ix lies between lo
// and hi, nil being an open end, in the order of the index. NULL values are
// never in a range, since no comparison with NULL holds.
func (x *executor) indexKeys(t *table, ix *index, lo, hi interface{}, loIncl, hiIncl bool) ([][]byte, error) {
	p := indexPrefix(ix.id)
	start := append(p[:len(p):len(p)], tagNull+1) // past the NULLs
	if lo != nil {
		start = appendIndexValue(p[:len(p):len(p)], lo)
	}
	var keys [][]byte
	var ferr error
	err := x.tx.ScanFrom(start, func(k, _ []byte) bool {
		if !bytes.HasPrefix(k, p) {
			return false
		}
		v, n, err := readIndexValue(k[len(p):])
		if err != nil {
			ferr = err
			return false
		}
		if lo != nil && !loIncl {
			if c, _ := compareValues(v, lo); c == 0 {
				return true
			}
		}
		if hi != nil {
			if c, _ := compareValues(v, hi); c > 0 || c == 0 && !hiIncl {
				return false
			}
		}
		keys = append(keys, append(tablePrefix(t.id), k[len(p)+n:]...))
		return true
	})
	if err == nil {
		err = ferr
	}
	return keys, err
}
