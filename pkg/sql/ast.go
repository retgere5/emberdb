package sql

import (
	"strconv"
	"strings"
)

// Stmt is a parsed statement. Its String method gives SQL that parses back
// to the same statement.
type Stmt interface {
	String() string
	stmt()
}

// Expr is a parsed expression. Its String method puts parentheses around
// every operator, so the shape of the tree shows in the text.
type Expr interface {
	String() string
	expr()
}

// Type is the type of a column.
type Type int

// Column types.
const (
	TypeInteger Type = iota
	TypeText
)

func (t Type) String() string {
	if t == TypeText {
		return "TEXT"
	}
	return "INTEGER"
}

// CreateTable is CREATE TABLE.
type CreateTable struct {
	Name        string
	Columns     []ColumnDef
	IfNotExists bool
}

// ColumnDef is one column of a CREATE TABLE.
type ColumnDef struct {
	Name       string
	Type       Type
	PrimaryKey bool
	NotNull    bool
}

// CreateIndex is CREATE INDEX, on one column.
type CreateIndex struct {
	Name, Table, Column string
	Unique, IfNotExists bool
}

// DropIndex is DROP INDEX.
type DropIndex struct {
	Name     string
	IfExists bool
}

// DropTable is DROP TABLE.
type DropTable struct {
	Name     string
	IfExists bool
}

// Insert is INSERT INTO. Columns is nil when the statement names no columns,
// which means all of them, in table order.
type Insert struct {
	Table   string
	Columns []string
	Rows    [][]Expr
}

// Select is SELECT. Star is set for SELECT *, and Items is then empty. From
// is empty for a SELECT without a table, such as SELECT 1 + 2. Where, Limit
// and Offset are nil when the statement has none.
type Select struct {
	Star    bool
	Items   []SelectItem
	From    string
	Where   Expr
	GroupBy []Expr
	Having  Expr
	OrderBy []OrderItem
	Limit   Expr
	Offset  Expr
}

// SelectItem is one result column. Alias is empty without AS.
type SelectItem struct {
	Expr  Expr
	Alias string
}

// OrderItem is one ORDER BY term.
type OrderItem struct {
	Expr Expr
	Desc bool
}

// Update is UPDATE. Where is nil when the statement has none.
type Update struct {
	Table string
	Set   []Assignment
	Where Expr
}

// Assignment is one column = value of an UPDATE.
type Assignment struct {
	Column string
	Value  Expr
}

// Delete is DELETE FROM. Where is nil when the statement has none.
type Delete struct {
	Table string
	Where Expr
}

// Begin, Commit and Rollback control transactions.
type (
	Begin    struct{}
	Commit   struct{}
	Rollback struct{}
)

// Explain asks how a statement would run instead of running it.
type Explain struct{ Stmt Stmt }

// IntLit is an integer literal.
type IntLit struct{ Value int64 }

// StrLit is a string literal.
type StrLit struct{ Value string }

// NullLit is NULL.
type NullLit struct{}

// ColumnRef names a column.
type ColumnRef struct{ Name string }

// Param is a ? placeholder. Index counts the placeholders of a statement
// from 1, in the order they appear.
type Param struct{ Index int }

// Unary is NOT x or -x.
type Unary struct {
	Op Op // OpNot or OpNeg
	X  Expr
}

// Binary is an expression with an operator between two operands.
type Binary struct {
	Op   Op
	L, R Expr
}

// LikeEscape is x [NOT] LIKE pattern ESCAPE escape. Without ESCAPE, LIKE
// and NOT LIKE are ordinary binary operators.
type LikeEscape struct {
	Op                 Op
	X, Pattern, Escape Expr
}

// IsNull is x IS NULL, or x IS NOT NULL when Not is set.
type IsNull struct {
	X   Expr
	Not bool
}

// FuncCall is a call of a function: name(args), or name(*) when Star is set.
type FuncCall struct {
	Name string
	Args []Expr
	Star bool
}

// In is x IN (a, b, ...), or x NOT IN (...) when Not is set.
type In struct {
	X    Expr
	List []Expr
	Not  bool
}

// Between is x BETWEEN lo AND hi, or x NOT BETWEEN lo AND hi when Not is set.
type Between struct {
	X, Lo, Hi Expr
	Not       bool
}

// Op is an operator.
type Op int

// Operators. OpSub is binary minus and OpNeg is unary minus.
const (
	OpOr Op = iota
	OpAnd
	OpNot
	OpEq
	OpNe
	OpLt
	OpLe
	OpGt
	OpGe
	OpAdd
	OpSub
	OpMul
	OpDiv
	OpMod
	OpNeg
	OpConcat
	OpLike
	OpNotLike
)

var opText = [...]string{"OR", "AND", "NOT", "=", "!=", "<", "<=", ">", ">=", "+", "-", "*", "/", "%", "-", "||", "LIKE", "NOT LIKE"}

func (o Op) String() string {
	if o < 0 || int(o) >= len(opText) {
		return "Op(" + strconv.Itoa(int(o)) + ")"
	}
	return opText[o]
}

func (*CreateTable) stmt() {}
func (*DropTable) stmt()   {}
func (*Insert) stmt()      {}
func (*Select) stmt()      {}
func (*Update) stmt()      {}
func (*Delete) stmt()      {}
func (*Begin) stmt()       {}
func (*Commit) stmt()      {}
func (*Rollback) stmt()    {}
func (*Explain) stmt()     {}

func (*IntLit) expr()     {}
func (*StrLit) expr()     {}
func (*NullLit) expr()    {}
func (*ColumnRef) expr()  {}
func (*Param) expr()      {}
func (*Unary) expr()      {}
func (*Binary) expr()     {}
func (*LikeEscape) expr() {}
func (*IsNull) expr()     {}
func (*In) expr()         {}
func (*FuncCall) expr()   {}
func (*Between) expr()    {}

func (s *CreateTable) String() string {
	cols := make([]string, len(s.Columns))
	for i, c := range s.Columns {
		cols[i] = QuoteIdent(c.Name) + " " + c.Type.String()
		if c.PrimaryKey {
			cols[i] += " PRIMARY KEY"
		}
		if c.NotNull {
			cols[i] += " NOT NULL"
		}
	}
	prefix := "CREATE TABLE "
	if s.IfNotExists {
		prefix += "IF NOT EXISTS "
	}
	return prefix + QuoteIdent(s.Name) + " (" + strings.Join(cols, ", ") + ")"
}

func (*CreateIndex) stmt() {}
func (*DropIndex) stmt()   {}

func (s *CreateIndex) String() string {
	b := "CREATE "
	if s.Unique {
		b += "UNIQUE "
	}
	b += "INDEX "
	if s.IfNotExists {
		b += "IF NOT EXISTS "
	}
	return b + QuoteIdent(s.Name) + " ON " + QuoteIdent(s.Table) + " (" + QuoteIdent(s.Column) + ")"
}

func (s *DropIndex) String() string {
	b := "DROP INDEX "
	if s.IfExists {
		b += "IF EXISTS "
	}
	return b + QuoteIdent(s.Name)
}

func (s *DropTable) String() string {
	prefix := "DROP TABLE "
	if s.IfExists {
		prefix += "IF EXISTS "
	}
	return prefix + QuoteIdent(s.Name)
}

func (s *Insert) String() string {
	var b strings.Builder
	b.WriteString("INSERT INTO " + QuoteIdent(s.Table))
	if s.Columns != nil {
		names := make([]string, len(s.Columns))
		for i, c := range s.Columns {
			names[i] = QuoteIdent(c)
		}
		b.WriteString(" (" + strings.Join(names, ", ") + ")")
	}
	b.WriteString(" VALUES ")
	for i, row := range s.Rows {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("(" + joinExprs(row) + ")")
	}
	return b.String()
}

func (s *Select) String() string {
	var b strings.Builder
	b.WriteString("SELECT ")
	if s.Star {
		b.WriteString("*")
	}
	for i, item := range s.Items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(item.Expr.String())
		if item.Alias != "" {
			b.WriteString(" AS " + QuoteIdent(item.Alias))
		}
	}
	if s.From != "" {
		b.WriteString(" FROM " + QuoteIdent(s.From))
	}
	if s.Where != nil {
		b.WriteString(" WHERE " + s.Where.String())
	}
	for i, g := range s.GroupBy {
		if i == 0 {
			b.WriteString(" GROUP BY ")
		} else {
			b.WriteString(", ")
		}
		b.WriteString(g.String())
	}
	if s.Having != nil {
		b.WriteString(" HAVING " + s.Having.String())
	}
	for i, o := range s.OrderBy {
		if i == 0 {
			b.WriteString(" ORDER BY ")
		} else {
			b.WriteString(", ")
		}
		b.WriteString(o.Expr.String())
		if o.Desc {
			b.WriteString(" DESC")
		}
	}
	if s.Limit != nil {
		b.WriteString(" LIMIT " + s.Limit.String())
	}
	if s.Offset != nil {
		b.WriteString(" OFFSET " + s.Offset.String())
	}
	return b.String()
}

func (s *Update) String() string {
	sets := make([]string, len(s.Set))
	for i, a := range s.Set {
		sets[i] = QuoteIdent(a.Column) + " = " + a.Value.String()
	}
	out := "UPDATE " + QuoteIdent(s.Table) + " SET " + strings.Join(sets, ", ")
	if s.Where != nil {
		out += " WHERE " + s.Where.String()
	}
	return out
}

func (s *Delete) String() string {
	out := "DELETE FROM " + QuoteIdent(s.Table)
	if s.Where != nil {
		out += " WHERE " + s.Where.String()
	}
	return out
}

func (*Begin) String() string     { return "BEGIN" }
func (*Commit) String() string    { return "COMMIT" }
func (*Rollback) String() string  { return "ROLLBACK" }
func (s *Explain) String() string { return "EXPLAIN " + s.Stmt.String() }

func (e *IntLit) String() string    { return strconv.FormatInt(e.Value, 10) }
func (e *StrLit) String() string    { return "'" + strings.ReplaceAll(e.Value, "'", "''") + "'" }
func (*NullLit) String() string     { return "NULL" }
func (e *ColumnRef) String() string { return QuoteIdent(e.Name) }
func (*Param) String() string       { return "?" }

func (e *Unary) String() string {
	if e.Op == OpNot {
		return "(NOT " + e.X.String() + ")"
	}
	return "(-" + e.X.String() + ")"
}

func (e *Binary) String() string {
	return "(" + e.L.String() + " " + e.Op.String() + " " + e.R.String() + ")"
}

func (e *LikeEscape) String() string {
	return "(" + e.X.String() + " " + e.Op.String() + " " + e.Pattern.String() + " ESCAPE " + e.Escape.String() + ")"
}

func (e *IsNull) String() string {
	if e.Not {
		return "(" + e.X.String() + " IS NOT NULL)"
	}
	return "(" + e.X.String() + " IS NULL)"
}

func (e *FuncCall) String() string {
	if e.Star {
		return QuoteIdent(e.Name) + "(*)"
	}
	args := make([]string, len(e.Args))
	for i, a := range e.Args {
		args[i] = a.String()
	}
	return QuoteIdent(e.Name) + "(" + strings.Join(args, ", ") + ")"
}

func (e *In) String() string {
	items := make([]string, len(e.List))
	for i, x := range e.List {
		items[i] = x.String()
	}
	op := " IN ("
	if e.Not {
		op = " NOT IN ("
	}
	return "(" + e.X.String() + op + strings.Join(items, ", ") + "))"
}

func (e *Between) String() string {
	op := " BETWEEN "
	if e.Not {
		op = " NOT BETWEEN "
	}
	return "(" + e.X.String() + op + e.Lo.String() + " AND " + e.Hi.String() + ")"
}

func joinExprs(es []Expr) string {
	parts := make([]string, len(es))
	for i, e := range es {
		parts[i] = e.String()
	}
	return strings.Join(parts, ", ")
}

// QuoteIdent returns a name as it has to be written in SQL: bare when it is a
// lowercase word that is not a keyword, and in double quotes otherwise.
func QuoteIdent(name string) string {
	if isBareName(name) {
		return name
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func isBareName(s string) bool {
	if s == "" || keywords[strings.ToUpper(s)] {
		return false
	}
	for i, r := range s {
		if !(r >= 'a' && r <= 'z' || r == '_' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}
