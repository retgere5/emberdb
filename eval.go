package emberdb

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/retgere5/emberdb/pkg/sql"
)

// env is what an expression is evaluated against: a row of a table (no
// table for a SELECT without FROM) and the values of the statement's
// parameters.
type env struct {
	t      *table
	row    []interface{}
	params []interface{}
}

var (
	errOverflow = errors.New("integer overflow")
	errDivZero  = errors.New("division by zero")
)

// Values are nil (SQL NULL), int64 and string. Comparisons and logical
// operators give the integers 1 and 0, as in SQLite, or NULL.

func typeName(v interface{}) string {
	switch v.(type) {
	case nil:
		return "NULL"
	case int64:
		return "INTEGER"
	}
	return "TEXT"
}

func boolValue(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// truth decides whether a WHERE clause keeps a row: NULL does not, and
// neither does 0.
func truth(v interface{}) (bool, error) {
	b, _, err := tri(v)
	return b, err
}

// tri reads a value as a truth value of SQL's three-valued logic: true,
// false, or unknown (NULL).
func tri(v interface{}) (val, null bool, err error) {
	switch v := v.(type) {
	case nil:
		return false, true, nil
	case int64:
		return v != 0, false, nil
	}
	return false, false, errors.New("TEXT used as a condition")
}

// compareValues compares two values of the same type. Neither may be NULL.
func compareValues(a, b interface{}) (int, error) {
	switch x := a.(type) {
	case int64:
		if y, ok := b.(int64); ok {
			switch {
			case x < y:
				return -1, nil
			case x > y:
				return 1, nil
			}
			return 0, nil
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y), nil
		}
	}
	return 0, fmt.Errorf("cannot compare %s with %s", typeName(a), typeName(b))
}

func eval(e sql.Expr, en *env) (interface{}, error) {
	switch e := e.(type) {
	case *sql.IntLit:
		return e.Value, nil
	case *sql.StrLit:
		return e.Value, nil
	case *sql.NullLit:
		return nil, nil
	case *sql.Param:
		if e.Index > len(en.params) {
			return nil, fmt.Errorf("missing value for parameter %d", e.Index)
		}
		return en.params[e.Index-1], nil
	case *sql.ColumnRef:
		if en.t != nil {
			if i, ok := en.t.column(e.Name); ok {
				return en.row[i], nil
			}
		}
		return nil, fmt.Errorf("no such column: %s", e.Name)
	case *sql.IsNull:
		x, err := eval(e.X, en)
		if err != nil {
			return nil, err
		}
		return boolValue((x == nil) != e.Not), nil
	case *sql.Unary:
		return evalUnary(e, en)
	case *sql.Binary:
		return evalBinary(e, en)
	}
	return nil, fmt.Errorf("emberdb: cannot evaluate %T", e)
}

func evalUnary(e *sql.Unary, en *env) (interface{}, error) {
	x, err := eval(e.X, en)
	if err != nil || x == nil {
		return nil, err
	}
	if e.Op == sql.OpNot {
		b, err := truth(x)
		if err != nil {
			return nil, err
		}
		return boolValue(!b), nil
	}
	v, ok := x.(int64)
	if !ok {
		return nil, fmt.Errorf("cannot apply - to %s", typeName(x))
	}
	if v == math.MinInt64 {
		return nil, errOverflow
	}
	return -v, nil
}

func evalBinary(e *sql.Binary, en *env) (interface{}, error) {
	l, err := eval(e.L, en)
	if err != nil {
		return nil, err
	}
	if e.Op == sql.OpAnd || e.Op == sql.OpOr {
		return evalLogic(e, l, en)
	}
	r, err := eval(e.R, en)
	if err != nil {
		return nil, err
	}
	if l == nil || r == nil {
		return nil, nil
	}
	switch e.Op {
	case sql.OpConcat, sql.OpLike, sql.OpNotLike:
		a, ok := l.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply %s to %s", e.Op, typeName(l))
		}
		b, ok := r.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply %s to %s", e.Op, typeName(r))
		}
		if e.Op == sql.OpConcat {
			return a + b, nil
		}
		return boolValue(matchLike(a, b) != (e.Op == sql.OpNotLike)), nil
	case sql.OpEq, sql.OpNe, sql.OpLt, sql.OpLe, sql.OpGt, sql.OpGe:
		c, err := compareValues(l, r)
		if err != nil {
			return nil, err
		}
		switch e.Op {
		case sql.OpEq:
			return boolValue(c == 0), nil
		case sql.OpNe:
			return boolValue(c != 0), nil
		case sql.OpLt:
			return boolValue(c < 0), nil
		case sql.OpLe:
			return boolValue(c <= 0), nil
		case sql.OpGt:
			return boolValue(c > 0), nil
		}
		return boolValue(c >= 0), nil
	}
	a, ok := l.(int64)
	if !ok {
		return nil, fmt.Errorf("cannot apply %s to %s", e.Op, typeName(l))
	}
	b, ok := r.(int64)
	if !ok {
		return nil, fmt.Errorf("cannot apply %s to %s", e.Op, typeName(r))
	}
	return arith(e.Op, a, b)
}

// evalLogic does AND and OR in three-valued logic, left to right: a false
// left side decides AND and a true one decides OR without looking at the
// right side, so a guard such as b != 0 AND a / b > 1 works.
func evalLogic(e *sql.Binary, l interface{}, en *env) (interface{}, error) {
	decides := e.Op == sql.OpOr // the truth value that settles the result
	lv, lnull, err := tri(l)
	if err != nil {
		return nil, err
	}
	if !lnull && lv == decides {
		return boolValue(decides), nil
	}
	r, err := eval(e.R, en)
	if err != nil {
		return nil, err
	}
	rv, rnull, err := tri(r)
	if err != nil {
		return nil, err
	}
	if !rnull && rv == decides {
		return boolValue(decides), nil
	}
	if lnull || rnull {
		return nil, nil
	}
	return boolValue(!decides), nil
}

// arith does integer arithmetic and reports overflow instead of wrapping.
func arith(op sql.Op, a, b int64) (interface{}, error) {
	switch op {
	case sql.OpAdd:
		r := a + b
		if (a > 0 && b > 0 && r < 0) || (a < 0 && b < 0 && r >= 0) {
			return nil, errOverflow
		}
		return r, nil
	case sql.OpSub:
		r := a - b
		if (b < 0 && r < a) || (b > 0 && r > a) {
			return nil, errOverflow
		}
		return r, nil
	case sql.OpMul:
		r := a * b
		if a != 0 && (r/a != b || (a == -1 && b == math.MinInt64)) {
			return nil, errOverflow
		}
		return r, nil
	case sql.OpDiv, sql.OpMod:
		if b == 0 {
			return nil, errDivZero
		}
		if op == sql.OpMod {
			return a % b, nil
		}
		if a == math.MinInt64 && b == -1 {
			return nil, errOverflow
		}
		return a / b, nil
	}
	return nil, fmt.Errorf("emberdb: unknown operator %s", op)
}
