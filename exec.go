package emberdb

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

// executor runs one statement inside a transaction. Every statement first
// reads and checks everything it needs and only then writes, so a statement
// that fails a check changes nothing.
type executor struct {
	tx       *db.Tx
	params   []interface{}
	maxEntry int // largest key plus row the store accepts
}

func (x *executor) exec(st sql.Stmt) (*Result, error) {
	switch s := st.(type) {
	case *sql.CreateTable:
		return x.createTable(s)
	case *sql.DropTable:
		return x.dropTable(s)
	case *sql.Insert:
		return x.insert(s)
	case *sql.Select:
		return x.selectRows(s)
	case *sql.Update:
		return x.update(s)
	case *sql.Delete:
		return x.delete(s)
	case *sql.Explain:
		return x.explain(s)
	}
	return nil, fmt.Errorf("emberdb: cannot run %T", st)
}

// explain describes how a statement would reach its rows, without running it.
func (x *executor) explain(s *sql.Explain) (*Result, error) {
	var lines []string
	describe := func(name string, where sql.Expr) (*table, error) {
		t, err := getTable(x.tx, name)
		if err == nil {
			lines = append(lines, chooseAccess(t, where).describe(t))
		}
		return t, err
	}
	switch st := s.Stmt.(type) {
	case *sql.Select:
		if st.From == "" {
			lines = append(lines, "CONSTANT ROW")
		} else {
			t, err := describe(st.From, st.Where)
			if err != nil {
				return nil, err
			}
			if needsSort(st, t) {
				lines = append(lines, "SORT")
			}
		}
		if st.Limit != nil {
			lines = append(lines, "LIMIT")
		}
	case *sql.Update:
		if _, err := describe(st.Table, st.Where); err != nil {
			return nil, err
		}
	case *sql.Delete:
		if _, err := describe(st.Table, st.Where); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("EXPLAIN works for SELECT, UPDATE and DELETE")
	}
	res := &Result{Columns: []string{"plan"}}
	for _, l := range lines {
		res.Rows = append(res.Rows, []interface{}{l})
	}
	return res, nil
}

func (x *executor) createTable(s *sql.CreateTable) (*Result, error) {
	if _, found, err := x.tx.Get(catalogKey(s.Name)); err != nil {
		return nil, err
	} else if found {
		if s.IfNotExists {
			return &Result{}, nil
		}
		return nil, fmt.Errorf("table %s already exists", s.Name)
	}
	t := &table{name: s.Name, pk: -1, nextRowID: 1}
	for i, c := range s.Columns {
		if _, dup := t.column(c.Name); dup {
			return nil, fmt.Errorf("duplicate column name: %s", c.Name)
		}
		if c.PrimaryKey {
			if t.pk >= 0 {
				return nil, fmt.Errorf("table %s has more than one primary key", s.Name)
			}
			t.pk = i
		}
		t.cols = append(t.cols, column{name: c.Name, typ: c.Type, notNull: c.NotNull})
	}
	id, err := newTableID(x.tx)
	if err != nil {
		return nil, err
	}
	t.id = id
	return &Result{}, putTable(x.tx, t)
}

func (x *executor) dropTable(s *sql.DropTable) (*Result, error) {
	t, err := lookupTable(x.tx, s.Name)
	if err != nil {
		return nil, err
	}
	if t == nil {
		if s.IfExists {
			return &Result{}, nil
		}
		return nil, fmt.Errorf("no such table: %s", s.Name)
	}
	var keys [][]byte
	if err := x.scan(t, tablePrefix(t.id), func(key []byte, _ []interface{}) (bool, error) {
		keys = append(keys, key)
		return true, nil
	}); err != nil {
		return nil, err
	}
	for _, k := range append(keys, catalogKey(t.name)) {
		if _, err := x.tx.Delete(k); err != nil {
			return nil, err
		}
	}
	return &Result{}, nil
}

func (x *executor) insert(s *sql.Insert) (*Result, error) {
	t, err := getTable(x.tx, s.Table)
	if err != nil {
		return nil, err
	}
	targets, err := insertTargets(t, s.Columns)
	if err != nil {
		return nil, err
	}
	var keys, rows [][]byte
	seen := map[string]bool{}
	next := t.nextRowID
	for _, exprs := range s.Rows {
		if len(exprs) != len(targets) {
			return nil, fmt.Errorf("%d columns but %d values", len(targets), len(exprs))
		}
		row := make([]interface{}, len(t.cols)) // columns not given are NULL
		for j, e := range exprs {
			if hasColumnRef(e) {
				return nil, errors.New("VALUES cannot refer to columns")
			}
			v, err := eval(e, &env{params: x.params})
			if err != nil {
				return nil, err
			}
			row[targets[j]] = v
		}
		var pk interface{}
		switch {
		case t.pk < 0, row[t.pk] == nil && t.cols[t.pk].typ == sql.TypeInteger:
			// A hidden rowid, or an INTEGER PRIMARY KEY left out, takes the
			// next automatic key. The counter stops short of the largest
			// integer, so it never wraps around.
			if next == math.MaxInt64 {
				return nil, fmt.Errorf("table %s has no automatic keys left", t.name)
			}
			pk = next
			next++
			if t.pk >= 0 {
				row[t.pk] = pk
			}
		default:
			pk = row[t.pk]
		}
		if err := checkRow(t, row); err != nil {
			return nil, err
		}
		if v, ok := pk.(int64); ok && t.pk >= 0 && v >= next && v < math.MaxInt64 {
			next = v + 1
		}
		key := rowKey(t.id, pk)
		if seen[string(key)] {
			return nil, duplicateKey(t, pk)
		}
		if _, found, err := x.tx.Get(key); err != nil {
			return nil, err
		} else if found {
			return nil, duplicateKey(t, pk)
		}
		enc, err := x.encode(key, row)
		if err != nil {
			return nil, err
		}
		seen[string(key)] = true
		keys, rows = append(keys, key), append(rows, enc)
	}
	for i := range keys {
		if err := x.tx.Put(keys[i], rows[i]); err != nil {
			return nil, err
		}
	}
	if next != t.nextRowID {
		t.nextRowID = next
		if err := putTable(x.tx, t); err != nil {
			return nil, err
		}
	}
	return &Result{RowsAffected: len(keys)}, nil
}

// insertTargets maps the values of each VALUES row to table columns.
func insertTargets(t *table, names []string) ([]int, error) {
	var targets []int
	if names == nil {
		for i := range t.cols {
			targets = append(targets, i)
		}
		return targets, nil
	}
	listed := map[int]bool{}
	for _, name := range names {
		i, ok := t.column(name)
		if !ok {
			return nil, fmt.Errorf("no such column: %s", name)
		}
		if listed[i] {
			return nil, fmt.Errorf("column %s is listed twice", name)
		}
		listed[i] = true
		targets = append(targets, i)
	}
	return targets, nil
}

func hasColumnRef(e sql.Expr) bool {
	found := false
	walkExpr(e, func(e sql.Expr) {
		if _, ok := e.(*sql.ColumnRef); ok {
			found = true
		}
	})
	return found
}

// checkRow checks the values of a row against the column types and the NOT
// NULL constraints. A primary key is never NULL.
func checkRow(t *table, row []interface{}) error {
	for i, c := range t.cols {
		v := row[i]
		if v == nil {
			if c.notNull || i == t.pk {
				return fmt.Errorf("NOT NULL constraint failed: %s.%s", t.name, c.name)
			}
			continue
		}
		if _, isInt := v.(int64); isInt != (c.typ == sql.TypeInteger) {
			return fmt.Errorf("column %s.%s is %s, got %s %s", t.name, c.name, c.typ, typeName(v), literal(v))
		}
	}
	return nil
}

// encode encodes a row and checks that it fits in the store with its key.
func (x *executor) encode(key []byte, row []interface{}) ([]byte, error) {
	enc := encodeRow(row)
	if n := len(key) + len(enc); n > x.maxEntry {
		return nil, fmt.Errorf("row too large (%d bytes, limit %d)", n, x.maxEntry)
	}
	return enc, nil
}

func duplicateKey(t *table, pk interface{}) error {
	return fmt.Errorf("duplicate primary key: %s.%s = %s", t.name, t.cols[t.pk].name, literal(pk))
}

// literal writes a value the way SQL would.
func literal(v interface{}) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case int64:
		return strconv.FormatInt(v, 10)
	case string:
		return (&sql.StrLit{Value: v}).String()
	}
	return fmt.Sprint(v)
}

// scan calls fn for every row of t from key start on, in key order, until fn
// returns false. fn must not change the tree.
func (x *executor) scan(t *table, start []byte, fn func(key []byte, row []interface{}) (bool, error)) error {
	prefix := tablePrefix(t.id)
	var ferr error
	err := x.tx.ScanFrom(start, func(k, v []byte) bool {
		if !bytes.HasPrefix(k, prefix) {
			return false
		}
		row, err := decodeRow(v)
		if err == nil && len(row) != len(t.cols) {
			err = errBadRow
		}
		if err == nil {
			var more bool
			if more, err = fn(append([]byte(nil), k...), row); err == nil {
				return more
			}
		}
		ferr = err
		return false
	})
	if err == nil {
		err = ferr
	}
	return err
}

// rows calls fn for every row of t that the WHERE clause keeps, in key
// order, until fn returns false. The planner picks which rows to read.
func (x *executor) rows(t *table, where sql.Expr, fn func(key []byte, row []interface{}) (bool, error)) error {
	keep := func(key []byte, row []interface{}) (bool, error) {
		if where != nil {
			v, err := eval(where, &env{t: t, row: row, params: x.params})
			if err != nil {
				return false, err
			}
			if ok, err := truth(v); err != nil || !ok {
				return err == nil, err
			}
		}
		return fn(key, row)
	}
	a := chooseAccess(t, where)
	constant := &env{params: x.params}
	switch a.kind {
	case accessPoint:
		v, err := eval(a.eq, constant)
		if err != nil {
			return err
		}
		ok, none := keyValue(t, v)
		if none {
			return nil
		}
		if !ok {
			break // the type error comes from the WHERE clause in the scan
		}
		key := rowKey(t.id, v)
		b, found, err := x.tx.Get(key)
		if err != nil || !found {
			return err
		}
		row, err := decodeRow(b)
		if err == nil && len(row) != len(t.cols) {
			err = errBadRow
		}
		if err != nil {
			return err
		}
		_, err = keep(key, row)
		return err
	case accessRange:
		var lo, hi interface{}
		for _, b := range []struct {
			e   sql.Expr
			dst *interface{}
		}{{a.lo, &lo}, {a.hi, &hi}} {
			if b.e == nil {
				continue
			}
			v, err := eval(b.e, constant)
			if err != nil {
				return err
			}
			ok, none := keyValue(t, v)
			if none {
				return nil
			}
			if !ok {
				return x.scan(t, tablePrefix(t.id), keep)
			}
			*b.dst = v
		}
		start := tablePrefix(t.id)
		if lo != nil {
			start = rowKey(t.id, lo)
		}
		return x.scan(t, start, func(key []byte, row []interface{}) (bool, error) {
			pk := row[t.pk]
			if lo != nil && !a.loIncl {
				if c, _ := compareValues(pk, lo); c == 0 {
					return true, nil
				}
			}
			if hi != nil {
				if c, _ := compareValues(pk, hi); c > 0 || c == 0 && !a.hiIncl {
					return false, nil // past the upper bound: no later key can match
				}
			}
			return keep(key, row)
		})
	}
	return x.scan(t, tablePrefix(t.id), keep)
}

func (x *executor) selectRows(s *sql.Select) (*Result, error) {
	var t *table
	if s.From != "" {
		var err error
		if t, err = getTable(x.tx, s.From); err != nil {
			return nil, err
		}
	} else if s.Star {
		return nil, errors.New("SELECT * needs a FROM clause")
	}
	res := &Result{Columns: resultColumns(s, t)}
	for _, o := range s.OrderBy {
		if p, ok := o.Expr.(*sql.IntLit); ok && (p.Value < 1 || p.Value > int64(len(res.Columns))) {
			return nil, fmt.Errorf("ORDER BY position %d is out of range", p.Value)
		}
	}
	limit, err := x.bound(s.Limit, "LIMIT")
	if err != nil {
		return nil, err
	}
	offset, err := x.bound(s.Offset, "OFFSET")
	if err != nil {
		return nil, err
	}
	// need is how many rows an unsorted scan has to collect before it can
	// stop, or -1 for all of them (no LIMIT, or one too large to add up).
	need := int64(-1)
	if limit >= 0 && offset <= math.MaxInt64-limit {
		need = offset + limit
	}

	type outRow struct{ vals, keys []interface{} }
	var out []outRow
	sorting := needsSort(s, t)
	emit := func(row []interface{}) (bool, error) {
		en := &env{t: t, row: row, params: x.params}
		vals, err := project(s, en)
		if err != nil {
			return false, err
		}
		var keys []interface{}
		if sorting {
			if keys, err = orderKeys(s, en, vals); err != nil {
				return false, err
			}
		}
		out = append(out, outRow{vals, keys})
		// Unsorted rows arrive in their final order, so the scan can stop
		// as soon as it has enough of them.
		return sorting || need < 0 || int64(len(out)) < need, nil
	}
	if t == nil {
		keep := true
		if s.Where != nil {
			v, err := eval(s.Where, &env{params: x.params})
			if err != nil {
				return nil, err
			}
			if keep, err = truth(v); err != nil {
				return nil, err
			}
		}
		if keep {
			if _, err := emit(nil); err != nil {
				return nil, err
			}
		}
	} else if err := x.rows(t, s.Where, func(_ []byte, row []interface{}) (bool, error) {
		return emit(row)
	}); err != nil {
		return nil, err
	}

	if sorting {
		var serr error
		sort.SliceStable(out, func(i, j int) bool {
			c, err := compareKeys(out[i].keys, out[j].keys, s.OrderBy)
			if err != nil && serr == nil {
				serr = err
			}
			return c < 0
		})
		if serr != nil {
			return nil, serr
		}
	}
	for i, r := range out {
		if int64(i) < offset {
			continue
		}
		if limit >= 0 && int64(len(res.Rows)) >= limit {
			break
		}
		res.Rows = append(res.Rows, r.vals)
	}
	return res, nil
}

// bound evaluates a LIMIT or OFFSET. It returns -1 when there is none.
func (x *executor) bound(e sql.Expr, what string) (int64, error) {
	if e == nil {
		if what == "OFFSET" {
			return 0, nil
		}
		return -1, nil
	}
	v, err := eval(e, &env{params: x.params})
	if err != nil {
		return 0, err
	}
	n, ok := v.(int64)
	if !ok || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer", what)
	}
	return n, nil
}

// resultColumns names the result columns: the alias, the column name, or
// the expression as SQL.
func resultColumns(s *sql.Select, t *table) []string {
	var names []string
	if s.Star {
		for _, c := range t.cols {
			names = append(names, c.name)
		}
		return names
	}
	for _, item := range s.Items {
		switch {
		case item.Alias != "":
			names = append(names, item.Alias)
		case isColumnRef(item.Expr):
			names = append(names, item.Expr.(*sql.ColumnRef).Name)
		default:
			names = append(names, item.Expr.String())
		}
	}
	return names
}

func isColumnRef(e sql.Expr) bool {
	_, ok := e.(*sql.ColumnRef)
	return ok
}

// project computes the result values of a row.
func project(s *sql.Select, en *env) ([]interface{}, error) {
	if s.Star {
		return append([]interface{}(nil), en.row...), nil
	}
	vals := make([]interface{}, len(s.Items))
	for i, item := range s.Items {
		v, err := eval(item.Expr, en)
		if err != nil {
			return nil, err
		}
		vals[i] = v
	}
	return vals, nil
}

// orderKeys computes the ORDER BY values of a row. A number is the position
// of a result column, a name may be the alias of one, and anything else is
// an expression over the table's columns.
func orderKeys(s *sql.Select, en *env, vals []interface{}) ([]interface{}, error) {
	keys := make([]interface{}, len(s.OrderBy))
	for i, o := range s.OrderBy {
		if p, ok := o.Expr.(*sql.IntLit); ok {
			keys[i] = vals[p.Value-1]
			continue
		}
		if c, ok := o.Expr.(*sql.ColumnRef); ok {
			if j := aliasIndex(s, c.Name); j >= 0 {
				keys[i] = vals[j]
				continue
			}
		}
		v, err := eval(o.Expr, en)
		if err != nil {
			return nil, err
		}
		keys[i] = v
	}
	return keys, nil
}

func aliasIndex(s *sql.Select, name string) int {
	for i, item := range s.Items {
		if item.Alias == name {
			return i
		}
	}
	return -1
}

// compareKeys orders two rows by their ORDER BY values. NULL comes first in
// ascending order and last in descending order.
func compareKeys(a, b []interface{}, order []sql.OrderItem) (int, error) {
	for i := range a {
		var c int
		switch {
		case a[i] == nil && b[i] == nil:
		case a[i] == nil:
			c = -1
		case b[i] == nil:
			c = 1
		default:
			var err error
			if c, err = compareValues(a[i], b[i]); err != nil {
				return 0, err
			}
		}
		if order[i].Desc {
			c = -c
		}
		if c != 0 {
			return c, nil
		}
	}
	return 0, nil
}

func (x *executor) update(s *sql.Update) (*Result, error) {
	t, err := getTable(x.tx, s.Table)
	if err != nil {
		return nil, err
	}
	type assignment struct {
		col  int
		expr sql.Expr
	}
	var sets []assignment
	assigned := map[int]bool{}
	for _, a := range s.Set {
		i, ok := t.column(a.Column)
		if !ok {
			return nil, fmt.Errorf("no such column: %s", a.Column)
		}
		if assigned[i] {
			return nil, fmt.Errorf("column %s is assigned twice", a.Column)
		}
		assigned[i] = true
		sets = append(sets, assignment{i, a.Value})
	}

	type change struct {
		oldKey, newKey, row []byte
		pk                  interface{}
	}
	var changes []change
	if err := x.rows(t, s.Where, func(key []byte, row []interface{}) (bool, error) {
		en := &env{t: t, row: row, params: x.params}
		newRow := append([]interface{}(nil), row...)
		for _, a := range sets {
			v, err := eval(a.expr, en) // every SET sees the row as it was
			if err != nil {
				return false, err
			}
			newRow[a.col] = v
		}
		if err := checkRow(t, newRow); err != nil {
			return false, err
		}
		c := change{oldKey: key, newKey: key}
		if t.pk >= 0 {
			c.pk = newRow[t.pk]
			c.newKey = rowKey(t.id, c.pk)
		}
		var err error
		if c.row, err = x.encode(c.newKey, newRow); err != nil {
			return false, err
		}
		changes = append(changes, c)
		return true, nil
	}); err != nil {
		return nil, err
	}

	// No two rows may end up with the same key, and a row may not move onto
	// a row that is not being updated. Moving onto a key that another
	// updated row leaves is fine.
	updated := map[string]bool{}
	for _, c := range changes {
		updated[string(c.oldKey)] = true
	}
	taken := map[string]bool{}
	for _, c := range changes {
		if taken[string(c.newKey)] {
			return nil, duplicateKey(t, c.pk)
		}
		taken[string(c.newKey)] = true
		if bytes.Equal(c.oldKey, c.newKey) || updated[string(c.newKey)] {
			continue
		}
		if _, found, err := x.tx.Get(c.newKey); err != nil {
			return nil, err
		} else if found {
			return nil, duplicateKey(t, c.pk)
		}
	}

	next := t.nextRowID
	for _, c := range changes {
		if !bytes.Equal(c.oldKey, c.newKey) {
			if _, err := x.tx.Delete(c.oldKey); err != nil {
				return nil, err
			}
		}
		if v, ok := c.pk.(int64); ok && v >= next && v < math.MaxInt64 {
			next = v + 1
		}
	}
	for _, c := range changes {
		if err := x.tx.Put(c.newKey, c.row); err != nil {
			return nil, err
		}
	}
	if next != t.nextRowID {
		t.nextRowID = next
		if err := putTable(x.tx, t); err != nil {
			return nil, err
		}
	}
	return &Result{RowsAffected: len(changes)}, nil
}

func (x *executor) delete(s *sql.Delete) (*Result, error) {
	t, err := getTable(x.tx, s.Table)
	if err != nil {
		return nil, err
	}
	var keys [][]byte
	if err := x.rows(t, s.Where, func(key []byte, _ []interface{}) (bool, error) {
		keys = append(keys, key)
		return true, nil
	}); err != nil {
		return nil, err
	}
	for _, k := range keys {
		if _, err := x.tx.Delete(k); err != nil {
			return nil, err
		}
	}
	return &Result{RowsAffected: len(keys)}, nil
}
