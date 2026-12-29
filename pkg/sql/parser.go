package sql

import (
	"fmt"
	"strconv"
	"strings"
)

// Limits on expressions. maxHeight caps the height of an expression tree,
// counted in operators, as SQLite does. A long chain such as 1 + 1 + ... + 1
// is parsed in a loop but still builds a deep tree, and the cap keeps the
// code that walks the tree (printing it, or evaluating it) from recursing
// without bound. maxDepth caps the parser's own recursion, which nested
// parentheses drive even when the tree stays flat. It leaves room for two
// levels per operator, which is what parsing a printed tree takes.
const (
	maxHeight = 1000
	maxDepth  = 2*maxHeight + 100
)

// Parse parses a single statement. One semicolon may follow it.
func Parse(src string) (Stmt, error) {
	toks, err := Tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	if t := p.peek(); t.Kind == TokEOF || p.isOp(";") {
		return nil, p.errorAt(t, "empty statement")
	}
	s, err := p.statement()
	if err != nil {
		return nil, err
	}
	semicolon := p.acceptOp(";")
	if t := p.peek(); t.Kind != TokEOF {
		if semicolon {
			return nil, p.errorAt(t, "expected end of statement, found %s (use ParseAll for several statements)", describe(t))
		}
		return nil, p.unexpected("end of statement")
	}
	return s, nil
}

// ParseAll parses a script of statements separated by semicolons. Empty
// statements are skipped, so an empty script gives no statements.
func ParseAll(src string) ([]Stmt, error) {
	toks, err := Tokenize(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	var stmts []Stmt
	for {
		for p.acceptOp(";") {
		}
		if p.peek().Kind == TokEOF {
			return stmts, nil
		}
		s, err := p.statement()
		if err != nil {
			return nil, err
		}
		stmts = append(stmts, s)
		if !p.acceptOp(";") && p.peek().Kind != TokEOF {
			return nil, p.unexpected("; or end of input")
		}
	}
}

// parser builds statements from tokens by recursive descent: one method per
// grammar rule, each consuming the tokens of its rule.
type parser struct {
	toks   []Token
	pos    int
	params int // placeholders numbered so far in this statement
	depth  int // nesting of expressions being parsed
}

func (p *parser) peek() Token { return p.toks[p.pos] }

func (p *parser) next() Token {
	t := p.toks[p.pos]
	if t.Kind != TokEOF {
		p.pos++
	}
	return t
}

func (p *parser) isKeyword(kw string) bool {
	t := p.peek()
	return t.Kind == TokKeyword && t.Text == kw
}

func (p *parser) acceptKeyword(kw string) bool {
	if p.isKeyword(kw) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expectKeyword(kw string) error {
	if !p.acceptKeyword(kw) {
		return p.unexpected(kw)
	}
	return nil
}

func (p *parser) isOp(op string) bool {
	t := p.peek()
	return t.Kind == TokOp && t.Text == op
}

func (p *parser) acceptOp(op string) bool {
	if p.isOp(op) {
		p.next()
		return true
	}
	return false
}

func (p *parser) expectOp(op string) error {
	if !p.acceptOp(op) {
		return p.unexpected(op)
	}
	return nil
}

func (p *parser) errorAt(t Token, format string, args ...interface{}) error {
	return &Error{Line: t.Line, Col: t.Col, Msg: fmt.Sprintf(format, args...)}
}

// unexpected reports that the next token is not the expected one, or, when
// the token starts SQL that emberdb does not support, says that instead.
func (p *parser) unexpected(expected string) error {
	if t, msg := p.hint(); msg != "" {
		return p.errorAt(t, "%s", msg)
	}
	t := p.peek()
	return p.errorAt(t, "expected %s, found %s", expected, describe(t))
}

// describe names a token for an error message.
func describe(t Token) string {
	switch t.Kind {
	case TokEOF:
		return "end of input"
	case TokKeyword:
		return "keyword " + t.Text
	case TokIdent:
		return QuoteIdent(t.Text)
	case TokString:
		return (&StrLit{Value: t.Text}).String()
	}
	return t.Text
}

// name reads an identifier. A keyword in its place gets a hint, since using
// a reserved word as a name is an easy mistake to make.
func (p *parser) name(what string) (string, error) {
	t := p.peek()
	if t.Kind == TokIdent {
		p.next()
		return t.Text, nil
	}
	if t.Kind == TokKeyword {
		if at, msg := p.hint(); msg != "" {
			return "", p.errorAt(at, "%s", msg)
		}
		return "", p.errorAt(t, "expected %s, found keyword %s (write %q to use it as a name)",
			what, t.Text, strings.ToLower(t.Text))
	}
	return "", p.unexpected(what)
}

// statement parses one statement, chosen by its first keyword.
func (p *parser) statement() (Stmt, error) {
	p.params = 0
	if t := p.peek(); t.Kind == TokKeyword {
		switch t.Text {
		case "SELECT":
			return p.selectStmt()
		case "CREATE":
			if t := p.at(1); t.is(TokIdent, "index") || t.is(TokIdent, "unique") {
				return p.createIndex()
			}
			return p.createTable()
		case "DROP":
			if p.at(1).is(TokIdent, "index") {
				return p.dropIndex()
			}
			return p.dropTable()
		case "INSERT":
			return p.insert()
		case "UPDATE":
			return p.update()
		case "DELETE":
			return p.deleteStmt()
		case "BEGIN":
			p.next()
			return &Begin{}, nil
		case "COMMIT":
			p.next()
			return &Commit{}, nil
		case "ROLLBACK":
			p.next()
			return &Rollback{}, nil
		case "EXPLAIN":
			p.next()
			if p.isKeyword("EXPLAIN") {
				return nil, p.unexpected("a statement to explain")
			}
			inner, err := p.statement()
			if err != nil {
				return nil, err
			}
			return &Explain{Stmt: inner}, nil
		}
	}
	return nil, p.unexpected("a statement")
}

// createIndex parses CREATE [UNIQUE] INDEX [IF NOT EXISTS] name ON table
// (column). INDEX, UNIQUE and ON are not keywords, so each can still be a
// name.
func (p *parser) createIndex() (Stmt, error) {
	p.next() // CREATE
	s := &CreateIndex{}
	if p.peek().is(TokIdent, "unique") {
		p.next()
		s.Unique = true
	}
	if !p.peek().is(TokIdent, "index") {
		return nil, p.unexpected("INDEX")
	}
	p.next()
	if p.peek().is(TokIdent, "if") && p.at(1).is(TokKeyword, "NOT") && p.at(2).is(TokIdent, "exists") {
		p.pos += 3
		s.IfNotExists = true
	}
	var err error
	if s.Name, err = p.name("an index name"); err != nil {
		return nil, err
	}
	if !p.peek().is(TokIdent, "on") {
		return nil, p.unexpected("ON")
	}
	p.next()
	if s.Table, err = p.name("a table name"); err != nil {
		return nil, err
	}
	if err := p.expectOp("("); err != nil {
		return nil, err
	}
	if s.Column, err = p.name("a column name"); err != nil {
		return nil, err
	}
	if p.isOp(",") {
		return nil, p.errorAt(p.peek(), "an index on more than one column is not supported yet")
	}
	if err := p.expectOp(")"); err != nil {
		return nil, err
	}
	return s, nil
}

// dropIndex parses DROP INDEX [IF EXISTS] name.
func (p *parser) dropIndex() (Stmt, error) {
	p.pos += 2 // DROP INDEX
	s := &DropIndex{}
	if p.peek().is(TokIdent, "if") && p.at(1).is(TokIdent, "exists") {
		p.pos += 2
		s.IfExists = true
	}
	var err error
	if s.Name, err = p.name("an index name"); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *parser) createTable() (Stmt, error) {
	p.next() // CREATE
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	s := &CreateTable{}
	// IF and EXISTS are contextual; a table can still be named "if".
	if p.peek().is(TokIdent, "if") && p.at(1).is(TokKeyword, "NOT") && p.at(2).is(TokIdent, "exists") {
		p.pos += 3
		s.IfNotExists = true
	}
	var err error
	if s.Name, err = p.name("a table name"); err != nil {
		return nil, err
	}
	if err := p.expectOp("("); err != nil {
		return nil, err
	}
	for {
		c, err := p.columnDef()
		if err != nil {
			return nil, err
		}
		s.Columns = append(s.Columns, c)
		if !p.acceptOp(",") {
			break
		}
	}
	if err := p.expectOp(")"); err != nil {
		return nil, err
	}
	return s, nil
}

// columnDef parses a column name, its type, and any constraints, which may
// come in either order but only once each.
func (p *parser) columnDef() (ColumnDef, error) {
	var c ColumnDef
	var err error
	if c.Name, err = p.name("a column name"); err != nil {
		return c, err
	}
	switch {
	case p.acceptKeyword("INTEGER"), p.acceptKeyword("INT"):
		c.Type = TypeInteger
	case p.acceptKeyword("TEXT"):
		c.Type = TypeText
	default:
		return c, p.unexpected("INTEGER or TEXT")
	}
	for {
		t := p.peek()
		switch {
		case p.acceptKeyword("PRIMARY"):
			if err := p.expectKeyword("KEY"); err != nil {
				return c, err
			}
			if c.PrimaryKey {
				return c, p.errorAt(t, "duplicate PRIMARY KEY")
			}
			c.PrimaryKey = true
		case p.acceptKeyword("NOT"):
			if err := p.expectKeyword("NULL"); err != nil {
				return c, err
			}
			if c.NotNull {
				return c, p.errorAt(t, "duplicate NOT NULL")
			}
			c.NotNull = true
		default:
			return c, nil
		}
	}
}

func (p *parser) dropTable() (Stmt, error) {
	p.next() // DROP
	if err := p.expectKeyword("TABLE"); err != nil {
		return nil, err
	}
	s := &DropTable{}
	if p.peek().is(TokIdent, "if") && p.at(1).is(TokIdent, "exists") {
		p.pos += 2
		s.IfExists = true
	}
	var err error
	if s.Name, err = p.name("a table name"); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *parser) insert() (Stmt, error) {
	p.next() // INSERT
	if err := p.expectKeyword("INTO"); err != nil {
		return nil, err
	}
	s := &Insert{}
	var err error
	if s.Table, err = p.name("a table name"); err != nil {
		return nil, err
	}
	if p.acceptOp("(") {
		s.Columns = []string{}
		for {
			c, err := p.name("a column name")
			if err != nil {
				return nil, err
			}
			s.Columns = append(s.Columns, c)
			if !p.acceptOp(",") {
				break
			}
		}
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
	}
	if err := p.expectKeyword("VALUES"); err != nil {
		return nil, err
	}
	for {
		if err := p.expectOp("("); err != nil {
			return nil, err
		}
		var row []Expr
		for {
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			row = append(row, e)
			if !p.acceptOp(",") {
				break
			}
		}
		if err := p.expectOp(")"); err != nil {
			return nil, err
		}
		s.Rows = append(s.Rows, row)
		if !p.acceptOp(",") {
			return s, nil
		}
	}
}

func (p *parser) update() (Stmt, error) {
	p.next() // UPDATE
	s := &Update{}
	var err error
	if s.Table, err = p.name("a table name"); err != nil {
		return nil, err
	}
	if err := p.expectKeyword("SET"); err != nil {
		return nil, err
	}
	for {
		a := Assignment{}
		if a.Column, err = p.name("a column name"); err != nil {
			return nil, err
		}
		if err := p.expectOp("="); err != nil {
			return nil, err
		}
		if a.Value, err = p.expr(); err != nil {
			return nil, err
		}
		s.Set = append(s.Set, a)
		if !p.acceptOp(",") {
			break
		}
	}
	if s.Where, err = p.where(); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *parser) deleteStmt() (Stmt, error) {
	p.next() // DELETE
	if err := p.expectKeyword("FROM"); err != nil {
		return nil, err
	}
	s := &Delete{}
	var err error
	if s.Table, err = p.name("a table name"); err != nil {
		return nil, err
	}
	if s.Where, err = p.where(); err != nil {
		return nil, err
	}
	return s, nil
}

func (p *parser) selectStmt() (Stmt, error) {
	p.next() // SELECT
	s := &Select{}
	var err error
	if p.acceptOp("*") {
		s.Star = true
		if p.isOp(",") {
			return nil, p.errorAt(p.peek(), "SELECT * cannot be combined with other result columns")
		}
	} else {
		if t := p.peek(); t.is(TokIdent, "distinct") && p.startsResult(1) {
			return nil, p.errorAt(t, "DISTINCT is not supported yet")
		}
		for {
			item := SelectItem{}
			if item.Expr, err = p.expr(); err != nil {
				return nil, err
			}
			if p.acceptKeyword("AS") {
				if item.Alias, err = p.name("an alias"); err != nil {
					return nil, err
				}
			}
			s.Items = append(s.Items, item)
			if !p.acceptOp(",") {
				break
			}
		}
	}
	if p.acceptKeyword("FROM") {
		if s.From, err = p.name("a table name"); err != nil {
			return nil, err
		}
	}
	if s.Where, err = p.where(); err != nil {
		return nil, err
	}
	// GROUP and HAVING are not keywords, so a column can still be called
	// either.
	if p.peek().is(TokIdent, "group") && p.at(1).is(TokKeyword, "BY") {
		p.pos += 2
		for {
			e, err := p.expr()
			if err != nil {
				return nil, err
			}
			s.GroupBy = append(s.GroupBy, e)
			if !p.acceptOp(",") {
				break
			}
		}
	}
	if p.peek().is(TokIdent, "having") {
		p.next()
		if s.Having, err = p.expr(); err != nil {
			return nil, err
		}
	}
	if p.acceptKeyword("ORDER") {
		if err := p.expectKeyword("BY"); err != nil {
			return nil, err
		}
		for {
			item := OrderItem{}
			if item.Expr, err = p.expr(); err != nil {
				return nil, err
			}
			if p.acceptKeyword("DESC") {
				item.Desc = true
			} else {
				p.acceptKeyword("ASC")
			}
			s.OrderBy = append(s.OrderBy, item)
			if !p.acceptOp(",") {
				break
			}
		}
	}
	if p.acceptKeyword("LIMIT") {
		if s.Limit, err = p.expr(); err != nil {
			return nil, err
		}
		if p.acceptKeyword("OFFSET") {
			if s.Offset, err = p.expr(); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// startsResult reports whether the token i places ahead begins a result
// column. DISTINCT is not a keyword, so it reads as a column named distinct,
// which is fine before a comma, AS, FROM or an operator. Before the start of
// another result column, it can only have been meant as DISTINCT.
func (p *parser) startsResult(i int) bool {
	switch t := p.at(i); t.Kind {
	case TokIdent, TokInt, TokString, TokParam:
		return true
	case TokKeyword:
		return t.Text == "NULL" || t.Text == "NOT"
	case TokOp:
		if t.Text == "(" {
			return true
		}
		// SELECT DISTINCT * FROM t, but not SELECT distinct * 2 FROM t
		after := p.at(i + 1)
		return t.Text == "*" && (after.Kind == TokEOF || after.is(TokKeyword, "FROM") || after.is(TokOp, ";") || after.is(TokOp, ","))
	}
	return false
}

// where reads an optional WHERE clause; it returns nil when there is none.
func (p *parser) where() (Expr, error) {
	if !p.acceptKeyword("WHERE") {
		return nil, nil
	}
	return p.expr()
}

// Precedence levels, from the loosest to the tightest binding. Prefix NOT,
// postfix IS [NOT] NULL and prefix minus have levels of their own.
const (
	precOr = iota + 1
	precAnd
	precNot
	precIs
	precCompare
	precAdd
	precMul
	precConcat // Match SQLite: concatenation binds more tightly than multiplication.
	precNeg
)

type binaryOp struct {
	op   Op
	prec int
}

// binaryOps maps operator tokens (operators, or keywords for AND and OR) to
// their operator and level.
var binaryOps = map[string]binaryOp{
	"OR": {OpOr, precOr}, "AND": {OpAnd, precAnd},
	"=": {OpEq, precCompare}, "!=": {OpNe, precCompare}, "<>": {OpNe, precCompare},
	"<": {OpLt, precCompare}, "<=": {OpLe, precCompare},
	">": {OpGt, precCompare}, ">=": {OpGe, precCompare},
	"+": {OpAdd, precAdd}, "-": {OpSub, precAdd},
	"*": {OpMul, precMul}, "/": {OpDiv, precMul}, "%": {OpMod, precMul},
	"||": {OpConcat, precConcat},
}

// binary returns the binary operator the token stands for, if any.
func binary(t Token) (binaryOp, bool) {
	if t.Kind != TokOp && t.Kind != TokKeyword {
		return binaryOp{}, false
	}
	b, ok := binaryOps[t.Text]
	return b, ok
}

// peekBinary also recognizes contextual LIKE without reserving the name.
func (p *parser) peekBinary() (binaryOp, int) {
	switch {
	case p.peek().is(TokIdent, "like"):
		return binaryOp{OpLike, precCompare}, 1
	case p.isKeyword("NOT") && p.at(1).is(TokIdent, "like"):
		return binaryOp{OpNotLike, precCompare}, 2
	}
	if b, ok := binary(p.peek()); ok {
		return b, 1
	}
	return binaryOp{}, 0
}

// peekSetTest recognizes contextual [NOT] IN and [NOT] BETWEEN, which, like
// LIKE, stay ordinary names everywhere else. It returns the word and how
// many tokens the operator takes.
func (p *parser) peekSetTest() (word string, not bool, width int) {
	i := 0
	if p.isKeyword("NOT") {
		not, i = true, 1
	}
	if t := p.at(i); t.is(TokIdent, "in") || t.is(TokIdent, "between") {
		return t.Text, not, i + 1
	}
	return "", false, 0
}

// comparisonNext reports whether the next tokens start an operator of the
// comparison level, which may not follow another one.
func (p *parser) comparisonNext() bool {
	if b, width := p.peekBinary(); width != 0 && b.prec == precCompare {
		return true
	}
	_, _, width := p.peekSetTest()
	return width != 0
}

// inList parses the parenthesized list after IN: one expression or more.
func (p *parser) inList() ([]Expr, int, error) {
	if err := p.expectOp("("); err != nil {
		return nil, 0, err
	}
	var list []Expr
	height := 0
	for {
		e, h, err := p.exprAbove(precOr)
		if err != nil {
			return nil, 0, err
		}
		list = append(list, e)
		height = max(height, h)
		if !p.acceptOp(",") {
			break
		}
	}
	if err := p.expectOp(")"); err != nil {
		return nil, 0, err
	}
	return list, height, nil
}

func (p *parser) expr() (Expr, error) {
	e, _, err := p.exprAbove(precOr)
	return e, err
}

// exprAbove parses an expression whose operators all bind at least as
// tightly as level min, and returns it with its height. This is precedence
// climbing: parse one operand, then keep taking operators for as long as
// they bind tightly enough, parsing each right-hand side one level up so
// that operators of the same level group to the left.
func (p *parser) exprAbove(min int) (Expr, int, error) {
	p.depth++
	defer func() { p.depth-- }()
	if p.depth > maxDepth {
		return nil, 0, p.errorAt(p.peek(), "expression nested too deeply")
	}

	var left Expr
	var height int
	var err error
	start := p.peek()
	switch {
	case p.acceptKeyword("NOT"):
		var x Expr
		if x, height, err = p.exprAbove(precNot); err != nil {
			return nil, 0, err
		}
		left, height = &Unary{Op: OpNot, X: x}, height+1
	case p.acceptOp("-"):
		var x Expr
		if x, height, err = p.exprAbove(precNeg); err != nil {
			return nil, 0, err
		}
		left, height = &Unary{Op: OpNeg, X: x}, height+1
	default:
		if left, height, err = p.primary(); err != nil {
			return nil, 0, err
		}
	}

	for {
		if height > maxHeight {
			return nil, 0, p.errorAt(start, "expression tree is too deep (more than %d operators)", maxHeight)
		}
		if p.isKeyword("IS") && precIs >= min {
			p.next()
			not := p.acceptKeyword("NOT")
			if err := p.expectKeyword("NULL"); err != nil {
				return nil, 0, err
			}
			left, height = &IsNull{X: left, Not: not}, height+1
			continue
		}
		if word, not, width := p.peekSetTest(); width != 0 && precCompare >= min {
			p.pos += width
			if word == "in" {
				list, lh, err := p.inList()
				if err != nil {
					return nil, 0, err
				}
				left, height = &In{X: left, List: list, Not: not}, max(height, lh)+1
			} else {
				// The bounds bind more tightly than comparisons, so the AND
				// that follows the upper bound is an ordinary AND again.
				lo, loh, err := p.exprAbove(precCompare + 1)
				if err != nil {
					return nil, 0, err
				}
				if err := p.expectKeyword("AND"); err != nil {
					return nil, 0, err
				}
				hi, hih, err := p.exprAbove(precCompare + 1)
				if err != nil {
					return nil, 0, err
				}
				left, height = &Between{X: left, Lo: lo, Hi: hi, Not: not}, max(height, loh, hih)+1
			}
			if p.comparisonNext() {
				return nil, 0, p.errorAt(p.peek(), "comparison operators cannot be chained")
			}
			continue
		}
		b, width := p.peekBinary()
		if width == 0 || b.prec < min {
			return left, height, nil
		}
		p.pos += width
		right, rh, err := p.exprAbove(b.prec + 1)
		if err != nil {
			return nil, 0, err
		}
		if (b.op == OpLike || b.op == OpNotLike) && p.peek().is(TokIdent, "escape") {
			p.next()
			escape, eh, err := p.exprAbove(precCompare + 1)
			if err != nil {
				return nil, 0, err
			}
			left = &LikeEscape{Op: b.op, X: left, Pattern: right, Escape: escape}
			height = max(height, rh, eh) + 1
		} else {
			left, height = &Binary{Op: b.op, L: left, R: right}, max(height, rh)+1
		}
		// a < b < c reads like a range test but would compare a boolean
		// with c, so comparisons do not chain.
		if b.prec == precCompare && p.comparisonNext() {
			return nil, 0, p.errorAt(p.peek(), "comparison operators cannot be chained")
		}
	}
}

// call parses the arguments of a call of the named function: (*), or one
// expression or more. Function names are not keywords: a name is a function
// only when a parenthesis follows it.
func (p *parser) call(name string) (Expr, int, error) {
	p.next() // (
	f := &FuncCall{Name: name}
	if p.isOp("*") && p.at(1).is(TokOp, ")") {
		p.pos += 2
		f.Star = true
		return f, 1, nil
	}
	if d := p.peek(); d.is(TokIdent, "distinct") && p.startsResult(1) {
		return nil, 0, p.errorAt(d, "DISTINCT inside a function is not supported yet")
	}
	height := 0
	for {
		e, h, err := p.exprAbove(precOr)
		if err != nil {
			return nil, 0, err
		}
		f.Args = append(f.Args, e)
		height = max(height, h)
		if !p.acceptOp(",") {
			break
		}
	}
	if err := p.expectOp(")"); err != nil {
		return nil, 0, err
	}
	return f, height + 1, nil
}

// primary parses a literal, a column name, a placeholder or a parenthesized
// expression, and returns it with its height.
func (p *parser) primary() (Expr, int, error) {
	t := p.peek()
	switch {
	case t.Kind == TokInt:
		p.next()
		v, err := strconv.ParseInt(t.Text, 10, 64)
		if err != nil {
			return nil, 0, p.errorAt(t, "integer out of range")
		}
		return &IntLit{Value: v}, 0, nil
	case t.Kind == TokString:
		p.next()
		return &StrLit{Value: t.Text}, 0, nil
	case t.Kind == TokParam:
		p.next()
		p.params++
		return &Param{Index: p.params}, 0, nil
	case t.Kind == TokIdent:
		p.next()
		if p.isOp("(") {
			return p.call(t.Text)
		}
		return &ColumnRef{Name: t.Text}, 0, nil
	case p.acceptKeyword("NULL"):
		return &NullLit{}, 0, nil
	case p.acceptOp("("):
		e, height, err := p.exprAbove(precOr)
		if err != nil {
			return nil, 0, err
		}
		if err := p.expectOp(")"); err != nil {
			return nil, 0, err
		}
		return e, height, nil
	}
	return nil, 0, p.unexpected("an expression")
}
