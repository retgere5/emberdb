package emberdb

import (
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/retgere5/emberdb/pkg/sql"
)

// function describes a function emberdb knows: the range of argument counts
// it accepts (no upper bound when maxArgs is zero), and whether it is an
// aggregate, computed over many rows rather than one.
type function struct {
	minArgs, maxArgs int
	aggregate        bool
}

var functions = map[string]function{
	"count": {minArgs: 1, maxArgs: 1, aggregate: true},
	"sum":   {minArgs: 1, maxArgs: 1, aggregate: true},
	"min":   {minArgs: 1, maxArgs: 1, aggregate: true},
	"max":   {minArgs: 1, maxArgs: 1, aggregate: true},

	"length":   {minArgs: 1, maxArgs: 1},
	"lower":    {minArgs: 1, maxArgs: 1},
	"upper":    {minArgs: 1, maxArgs: 1},
	"trim":     {minArgs: 1, maxArgs: 1},
	"ltrim":    {minArgs: 1, maxArgs: 1},
	"rtrim":    {minArgs: 1, maxArgs: 1},
	"instr":    {minArgs: 2, maxArgs: 2},
	"replace":  {minArgs: 3, maxArgs: 3},
	"substr":   {minArgs: 2, maxArgs: 3},
	"abs":      {minArgs: 1, maxArgs: 1},
	"coalesce": {minArgs: 1},
}

// maxGrowth caps how many bytes one call of replace can add to a text. Calls
// inside each other multiply its length, so without a cap a short statement
// could ask for more memory than there is.
const maxGrowth = 1 << 20

func isAggregate(e sql.Expr) bool {
	c, ok := e.(*sql.FuncCall)
	return ok && functions[c.Name].aggregate
}

// checkCalls checks every function call of a statement before anything
// runs: that the function exists, that it gets the arguments it takes, and
// that aggregates appear only where a SELECT can compute them.
func checkCalls(st sql.Stmt) error {
	if e, ok := st.(*sql.Explain); ok {
		st = e.Stmt
	}
	var err error
	eachExpr(st, func(e sql.Expr, place string) {
		if err == nil {
			err = checkExpr(e, place, false)
		}
	})
	return err
}

func checkExpr(e sql.Expr, place string, inAggregate bool) error {
	if c, ok := e.(*sql.FuncCall); ok {
		f, known := functions[c.Name]
		switch {
		case !known:
			return fmt.Errorf("no such function: %s", c.Name)
		case c.Star && c.Name != "count":
			return errors.New("only count can take *")
		case c.Star:
		case c.Name == "count" && len(c.Args) != 1:
			return errors.New("count takes one argument, or *")
		case len(c.Args) < f.minArgs || f.maxArgs != 0 && len(c.Args) > f.maxArgs:
			if f.maxArgs == 0 {
				return fmt.Errorf("%s takes at least one argument", c.Name)
			}
			if f.minArgs != f.maxArgs {
				return fmt.Errorf("%s takes two or three arguments", c.Name)
			}
			switch f.minArgs {
			case 2:
				return fmt.Errorf("%s takes two arguments", c.Name)
			case 3:
				return fmt.Errorf("%s takes three arguments", c.Name)
			}
			return fmt.Errorf("%s takes one argument", c.Name)
		}
		if f.aggregate {
			if place != "" {
				return fmt.Errorf("aggregate functions are not allowed in %s", place)
			}
			if inAggregate {
				return errors.New("aggregate functions cannot be nested")
			}
			inAggregate = true
		}
	}
	for _, c := range children(e) {
		if err := checkExpr(c, place, inAggregate); err != nil {
			return err
		}
	}
	return nil
}

// evalScalar calls a function that is not an aggregate. COALESCE stops at
// its first argument that is not NULL, so the arguments after it are not
// evaluated, as with AND and OR. Every other function evaluates all of its
// arguments, and is NULL if one of them is.
func evalScalar(c *sql.FuncCall, en *env) (interface{}, error) {
	if c.Name == "coalesce" {
		for _, a := range c.Args {
			v, err := eval(a, en)
			if err != nil || v != nil {
				return v, err
			}
		}
		return nil, nil
	}
	args := make([]interface{}, len(c.Args))
	null := false
	for i, a := range c.Args {
		v, err := eval(a, en)
		if err != nil {
			return nil, err
		}
		args[i] = v
		null = null || v == nil
	}
	if null {
		return nil, nil
	}
	x := args[0]
	switch c.Name {
	case "instr":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply instr to %s", typeName(x))
		}
		part, ok := args[1].(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply instr to %s", typeName(args[1]))
		}
		i := strings.Index(s, part)
		if i < 0 {
			return int64(0), nil
		}
		// Index returns a byte offset; SQL positions count characters from 1.
		return int64(utf8.RuneCountInString(s[:i])) + 1, nil
	case "substr":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply substr to %s", typeName(x))
		}
		start, ok := args[1].(int64)
		if !ok {
			return nil, fmt.Errorf("cannot apply substr to %s", typeName(args[1]))
		}
		if len(args) == 2 {
			return substr(s, start), nil
		}
		count, ok := args[2].(int64)
		if !ok {
			return nil, fmt.Errorf("cannot apply substr to %s", typeName(args[2]))
		}
		return substr(s, start, count), nil
	case "replace":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply replace to %s", typeName(x))
		}
		from, ok := args[1].(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply replace to %s", typeName(args[1]))
		}
		to, ok := args[2].(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply replace to %s", typeName(args[2]))
		}
		if from == "" {
			return s, nil
		}
		if add := len(to) - len(from); add > 0 && strings.Count(s, from) > maxGrowth/add {
			return nil, fmt.Errorf("replace makes the text too long (more than %d bytes added)", maxGrowth)
		}
		return strings.ReplaceAll(s, from, to), nil
	case "length", "lower", "upper", "trim", "ltrim", "rtrim":
		s, ok := x.(string)
		if !ok {
			return nil, fmt.Errorf("cannot apply %s to %s", c.Name, typeName(x))
		}
		switch c.Name {
		case "length":
			return int64(utf8.RuneCountInString(s)), nil
		case "lower":
			return strings.ToLower(s), nil
		case "trim":
			return strings.Trim(s, " "), nil
		case "ltrim":
			return strings.TrimLeft(s, " "), nil
		case "rtrim":
			return strings.TrimRight(s, " "), nil
		}
		return strings.ToUpper(s), nil
	case "abs":
		n, ok := x.(int64)
		if !ok {
			return nil, fmt.Errorf("cannot apply abs to %s", typeName(x))
		}
		if n == math.MinInt64 {
			return nil, errOverflow
		}
		if n < 0 {
			return -n, nil
		}
		return n, nil
	}
	return nil, fmt.Errorf("no such function: %s", c.Name)
}

// substr counts characters from 1, or from the right when start is negative.
func substr(s string, start int64, length ...int64) string {
	if start < 0 {
		start += int64(utf8.RuneCountInString(s))
	} else {
		start-- // zero is one position before the text
	}
	if len(length) == 0 {
		return s[byteOffset(s, max(int64(0), start)):]
	}
	count := length[0]
	if count < 0 {
		// Take the characters preceding start. Clip before subtracting so
		// even the most negative INTEGER need not be negated.
		if start <= 0 {
			return ""
		}
		end := start
		start = max(int64(0), start+count)
		count = end - start
	} else if start < 0 {
		count += start
		start = 0
	}
	if count <= 0 {
		return ""
	}
	tail := s[byteOffset(s, start):]
	return tail[:byteOffset(tail, count)]
}

// byteOffset skips up to n characters without allocating a rune slice.
func byteOffset(s string, n int64) int {
	for i := range s {
		if n == 0 {
			return i
		}
		n--
	}
	return len(s)
}

// isAggregateQuery reports whether a SELECT works on groups of rows: it has
// GROUP BY or HAVING, or an aggregate function in its results or ORDER BY.
// Without GROUP BY, all its rows form one group.
func isAggregateQuery(s *sql.Select) bool {
	if len(s.GroupBy) > 0 || s.Having != nil {
		return true
	}
	found := false
	visit := func(e sql.Expr) {
		walkExpr(e, func(e sql.Expr) {
			if isAggregate(e) {
				found = true
			}
		})
	}
	for _, item := range s.Items {
		visit(item.Expr)
	}
	for _, o := range s.OrderBy {
		visit(o.Expr)
	}
	return found
}

// checkGrouping checks that an aggregate query only uses columns in ways
// that have one value per group: inside an aggregate function, or as part of
// an expression that matches one of GROUP BY. Every expression of a group is
// then evaluated on the group's first row.
func checkGrouping(s *sql.Select, t *table) error {
	keys := map[string]bool{}
	for _, g := range s.GroupBy {
		keys[g.String()] = true
	}
	var check func(e sql.Expr) error
	check = func(e sql.Expr) error {
		if e == nil || keys[e.String()] || isAggregate(e) {
			return nil
		}
		if c, ok := e.(*sql.ColumnRef); ok {
			if t == nil {
				return fmt.Errorf("no such column: %s", c.Name)
			}
			if _, exists := t.column(c.Name); !exists {
				return fmt.Errorf("no such column: %s", c.Name)
			}
			return fmt.Errorf("column %s must appear in GROUP BY or be used in an aggregate function", c.Name)
		}
		for _, c := range children(e) {
			if err := check(c); err != nil {
				return err
			}
		}
		return nil
	}
	if s.Star {
		for _, c := range t.cols {
			if err := check(&sql.ColumnRef{Name: c.name}); err != nil {
				return err
			}
		}
	}
	for _, item := range s.Items {
		if err := check(item.Expr); err != nil {
			return err
		}
	}
	if err := check(s.Having); err != nil {
		return err
	}
	for _, o := range s.OrderBy {
		if _, ok := o.Expr.(*sql.IntLit); ok {
			continue // a position in the results, which are checked above
		}
		if c, ok := o.Expr.(*sql.ColumnRef); ok && aliasIndex(s, c.Name) >= 0 {
			continue
		}
		if err := check(o.Expr); err != nil {
			return err
		}
	}
	return nil
}

// aggregation sorts the rows of a SELECT into groups and computes the
// aggregate functions of each.
type aggregation struct {
	s      *sql.Select
	calls  []*sql.FuncCall // the aggregate calls of the results, HAVING and ORDER BY
	groups map[string]*group
}

type group struct {
	keys  []interface{} // the values of the GROUP BY expressions
	row   []interface{} // the group's first row
	state []aggState    // one per call
}

// aggState is one aggregate function partway through a group: the number of
// values it has counted, and the sum, minimum or maximum so far.
type aggState struct {
	n   int64
	val interface{}
}

func newAggregation(s *sql.Select) *aggregation {
	a := &aggregation{s: s, groups: map[string]*group{}}
	collect := func(e sql.Expr) {
		walkExpr(e, func(e sql.Expr) {
			if isAggregate(e) {
				a.calls = append(a.calls, e.(*sql.FuncCall))
			}
		})
	}
	for _, item := range s.Items {
		collect(item.Expr)
	}
	collect(s.Having)
	for _, o := range s.OrderBy {
		collect(o.Expr)
	}
	return a
}

// add puts a row into its group.
func (a *aggregation) add(en *env) error {
	keys := make([]interface{}, len(a.s.GroupBy))
	for i, g := range a.s.GroupBy {
		v, err := eval(g, en)
		if err != nil {
			return err
		}
		keys[i] = v
	}
	id := string(encodeRow(keys))
	g := a.groups[id]
	if g == nil {
		g = &group{keys: keys, row: en.row, state: make([]aggState, len(a.calls))}
		a.groups[id] = g
	}
	for i, c := range a.calls {
		if err := g.state[i].add(c, en); err != nil {
			return err
		}
	}
	return nil
}

func (s *aggState) add(c *sql.FuncCall, en *env) error {
	if c.Star {
		s.n++
		return nil
	}
	v, err := eval(c.Args[0], en)
	if err != nil || v == nil {
		return err // aggregates skip NULLs
	}
	s.n++
	switch c.Name {
	case "sum":
		n, ok := v.(int64)
		if !ok {
			return fmt.Errorf("cannot apply sum to %s", typeName(v))
		}
		if s.val == nil {
			s.val = n
			return nil
		}
		sum, err := arith(sql.OpAdd, s.val.(int64), n)
		if err != nil {
			return err
		}
		s.val = sum
	case "min", "max":
		if s.val == nil {
			s.val = v
			return nil
		}
		cmp, err := compareValues(v, s.val)
		if err != nil {
			return err
		}
		if c.Name == "min" && cmp < 0 || c.Name == "max" && cmp > 0 {
			s.val = v
		}
	}
	return nil
}

// result returns the groups ordered by their GROUP BY values, with NULL
// first, and each group's environment for evaluating expressions on it.
// Without GROUP BY there is always one group, even without rows, since
// SELECT count(*) of nothing is a row that says 0.
func (a *aggregation) result(t *table, params []interface{}) []*env {
	if len(a.s.GroupBy) == 0 && len(a.groups) == 0 {
		a.groups[""] = &group{state: make([]aggState, len(a.calls))}
	}
	list := make([]*group, 0, len(a.groups))
	for _, g := range a.groups {
		list = append(list, g)
	}
	sort.Slice(list, func(i, j int) bool {
		for k := range list[i].keys {
			if c := orderValues(list[i].keys[k], list[j].keys[k]); c != 0 {
				return c < 0
			}
		}
		return false
	})
	envs := make([]*env, len(list))
	for i, g := range list {
		vals := make(map[*sql.FuncCall]interface{}, len(a.calls))
		for k, c := range a.calls {
			if c.Name == "count" {
				vals[c] = g.state[k].n
			} else {
				vals[c] = g.state[k].val
			}
		}
		envs[i] = &env{t: t, row: g.row, params: params, aggs: vals}
	}
	return envs
}

// orderValues orders any two values: NULL first, then integers, then text.
func orderValues(a, b interface{}) int {
	rank := func(v interface{}) int {
		switch v.(type) {
		case nil:
			return 0
		case int64:
			return 1
		}
		return 2
	}
	if ra, rb := rank(a), rank(b); ra != rb || ra == 0 {
		return ra - rb
	}
	c, _ := compareValues(a, b)
	return c
}
