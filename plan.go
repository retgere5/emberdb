package emberdb

import (
	"strings"

	"github.com/retgere5/emberdb/pkg/sql"
)

// The planner decides how a statement reaches the rows of its table. Rows
// are stored in primary key order, so a WHERE clause that pins the key to
// one value needs a single lookup, and one that bounds the key needs only
// the rows between the bounds. Anything else scans the whole table.
//
// The planner only narrows down which rows to look at. The executor still
// checks the whole WHERE clause on every row it gets, so a plan never
// changes which rows come back, only how much work it takes. It can decide
// whether an expression that fails, such as a division by zero, is evaluated
// at all, since expressions only see the rows the plan reads.

// Access paths.
const (
	accessScan   = iota // every row of the table
	accessPoint         // the row whose key equals eq
	accessPoints        // the rows whose keys are in the list
	accessRange         // the rows whose key lies between lo and hi
)

type access struct {
	kind           int
	ix             *index     // the index the path goes through; nil for the primary key
	eq, lo, hi     sql.Expr   // constants; lo and hi may be nil for an open end
	list           []sql.Expr // constants
	loIncl, hiIncl bool
}

// chooseAccess picks the access path for a WHERE clause. It looks at the
// terms joined by AND at the top of the clause that compare the primary key
// or an indexed column with constants. From the best to the worst: one
// primary key, a list of primary keys, one value of an index (a unique one
// first), a range of primary keys, a list of values of an index, a range of
// an index, and a scan of the whole table.
func chooseAccess(t *table, where sql.Expr) access {
	terms := conjuncts(where)
	pk := access{kind: accessScan}
	if t.pk >= 0 {
		pk = columnAccess(t.cols[t.pk].name, terms)
		if pk.kind == accessPoint || pk.kind == accessPoints {
			return pk
		}
	}
	var point, points, rng access
	for _, ix := range t.indexes {
		a := columnAccess(t.cols[ix.col].name, terms)
		a.ix = ix
		switch a.kind {
		case accessPoint:
			if point.ix == nil || ix.unique && !point.ix.unique {
				point = a
			}
		case accessPoints:
			if points.ix == nil {
				points = a
			}
		case accessRange:
			if rng.ix == nil {
				rng = a
			}
		}
	}
	switch {
	case point.ix != nil:
		return point
	case pk.kind == accessRange:
		return pk
	case points.ix != nil:
		return points
	case rng.ix != nil:
		return rng
	}
	return access{kind: accessScan}
}

// columnAccess finds the best way to reach the rows through the named
// column, given the terms of a WHERE clause: one value, a list of values
// from IN, or a range from comparisons and BETWEEN. Only comparisons with
// constants count: expressions without column references, such as 5, ? or
// ? + 1.
func columnAccess(key string, terms []sql.Expr) access {
	a := access{kind: accessScan}
	var list []sql.Expr
	for _, term := range terms {
		switch e := term.(type) {
		case *sql.In:
			if list == nil && !e.Not && isColumn(e.X, key) && constants(e.List...) {
				list = e.List
			}
		case *sql.Between:
			if !e.Not && isColumn(e.X, key) && constants(e.Lo, e.Hi) {
				if a.lo == nil {
					a.lo, a.loIncl = e.Lo, true
				}
				if a.hi == nil {
					a.hi, a.hiIncl = e.Hi, true
				}
			}
		case *sql.Binary:
			op, val, ok := keyComparison(e, key)
			if !ok {
				continue
			}
			switch op {
			case sql.OpEq:
				return access{kind: accessPoint, eq: val}
			case sql.OpGt, sql.OpGe:
				if a.lo == nil {
					a.lo, a.loIncl = val, op == sql.OpGe
				}
			case sql.OpLt, sql.OpLe:
				if a.hi == nil {
					a.hi, a.hiIncl = val, op == sql.OpLe
				}
			}
		}
	}
	if list != nil {
		return access{kind: accessPoints, list: list}
	}
	if a.lo != nil || a.hi != nil {
		a.kind = accessRange
	}
	return a
}

// constants reports whether none of the expressions refers to a column.
func constants(es ...sql.Expr) bool {
	for _, e := range es {
		if hasColumnRef(e) {
			return false
		}
	}
	return true
}

// conjuncts splits a WHERE clause at its top-level ANDs.
func conjuncts(e sql.Expr) []sql.Expr {
	if b, ok := e.(*sql.Binary); ok && b.Op == sql.OpAnd {
		return append(conjuncts(b.L), conjuncts(b.R)...)
	}
	if e == nil {
		return nil
	}
	return []sql.Expr{e}
}

// mirrored gives the operator that holds with the operands swapped: 5 < id
// is id > 5.
var mirrored = map[sql.Op]sql.Op{
	sql.OpEq: sql.OpEq, sql.OpLt: sql.OpGt, sql.OpLe: sql.OpGe, sql.OpGt: sql.OpLt, sql.OpGe: sql.OpLe,
}

// keyComparison recognises key OP constant and constant OP key, and returns
// the comparison as key OP constant.
func keyComparison(b *sql.Binary, key string) (sql.Op, sql.Expr, bool) {
	flipped, ok := mirrored[b.Op]
	if !ok {
		return 0, nil, false
	}
	switch {
	case isColumn(b.L, key) && !hasColumnRef(b.R):
		return b.Op, b.R, true
	case isColumn(b.R, key) && !hasColumnRef(b.L):
		return flipped, b.L, true
	}
	return 0, nil, false
}

func isColumn(e sql.Expr, name string) bool {
	c, ok := e.(*sql.ColumnRef)
	return ok && c.Name == name
}

// describe writes the access path the way EXPLAIN shows it.
func (a access) describe(t *table) string {
	via, key := "PRIMARY KEY", ""
	if a.ix != nil {
		via, key = "INDEX "+sql.QuoteIdent(a.ix.name), sql.QuoteIdent(t.cols[a.ix.col].name)
	} else if a.kind != accessScan {
		key = sql.QuoteIdent(t.cols[t.pk].name)
	}
	switch a.kind {
	case accessPoint:
		return "SEARCH " + t.name + " USING " + via + " (" + key + " = " + a.eq.String() + ")"
	case accessPoints:
		items := make([]string, len(a.list))
		for i, e := range a.list {
			items[i] = e.String()
		}
		return "SEARCH " + t.name + " USING " + via + " (" + key + " IN (" + strings.Join(items, ", ") + "))"
	case accessRange:
		var parts []string
		if a.lo != nil {
			op := " > "
			if a.loIncl {
				op = " >= "
			}
			parts = append(parts, key+op+a.lo.String())
		}
		if a.hi != nil {
			op := " < "
			if a.hiIncl {
				op = " <= "
			}
			parts = append(parts, key+op+a.hi.String())
		}
		return "SEARCH " + t.name + " USING " + via + " (" + strings.Join(parts, " AND ") + ")"
	}
	return "SCAN " + t.name
}

// needsSort reports whether a SELECT has to sort its rows. Every access path
// yields rows in primary key order, so ORDER BY the key, ascending, comes
// for free, unless the name is the alias of some other result column.
func needsSort(s *sql.Select, t *table) bool {
	if len(s.OrderBy) == 0 {
		return false
	}
	if t == nil || t.pk < 0 || len(s.OrderBy) != 1 || s.OrderBy[0].Desc {
		return true
	}
	if chooseAccess(t, s.Where).ix != nil {
		return true // an index yields rows in the order of its values
	}
	c, ok := s.OrderBy[0].Expr.(*sql.ColumnRef)
	if !ok || c.Name != t.cols[t.pk].name {
		return true
	}
	if i := aliasIndex(s, c.Name); i >= 0 && !isColumn(s.Items[i].Expr, c.Name) {
		return true
	}
	return false
}

// keyValue checks that a constant can be a key of t. NULL matches no row;
// a value of the wrong type leaves the plan to a scan, so that evaluating
// the WHERE clause reports the error.
func keyValue(t *table, v interface{}) (ok, none bool) { return colValue(t, t.pk, v) }

// colValue checks a constant against column col in the same way.
func colValue(t *table, col int, v interface{}) (ok, none bool) {
	if v == nil {
		return false, true
	}
	_, isInt := v.(int64)
	return isInt == (t.cols[col].typ == sql.TypeInteger), false
}
