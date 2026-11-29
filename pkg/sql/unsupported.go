package sql

import "strings"

// When parsing stops at SQL that emberdb does not support yet, such as GROUP
// BY or a function call, the error says so instead of only naming the token
// it did not expect. The hints here replace the message of an error the
// parser reports anyway, so the statements it accepts are the same with or
// without them. Since none of these words are keywords, they still work as
// names: a column can be called "group" or "left".

// notYet names the pieces of SQL that a single word starts.
var notYet = map[string]string{
	"having": "HAVING", "union": "UNION", "intersect": "INTERSECT", "except": "EXCEPT",
	"like": "LIKE", "glob": "GLOB", "regexp": "REGEXP", "between": "BETWEEN",
	"returning": "RETURNING", "collate": "COLLATE", "default": "DEFAULT",
	"check": "CHECK", "references": "REFERENCES", "unique": "UNIQUE",
	"constraint": "CONSTRAINT",
}

// statementsNotYet gives the message for statements emberdb does not have.
var statementsNotYet = map[string]string{
	"alter":    "ALTER TABLE is not supported yet",
	"with":     "WITH is not supported yet",
	"replace":  "REPLACE is not supported yet",
	"truncate": "TRUNCATE is not supported; use DELETE FROM to empty a table",
}

// joinWords can start a join: LEFT JOIN, NATURAL JOIN, LEFT OUTER JOIN.
var joinWords = map[string]bool{
	"inner": true, "left": true, "right": true, "full": true, "cross": true, "natural": true,
}

// negatable are the operators that NOT can come before: NOT IN, NOT LIKE.
var negatable = map[string]bool{"in": true, "like": true, "glob": true, "regexp": true, "between": true}

// hint looks at the next token, where parsing has stopped. When the token
// starts a piece of SQL that emberdb does not support, hint returns the token
// to point at and a message saying so. Otherwise the message is empty.
func (p *parser) hint() (Token, string) {
	t, prev, next := p.at(0), p.at(-1), p.at(1)
	switch t.Kind {
	case TokOp:
		switch {
		case t.Text == "." && prev.Kind == TokInt:
			return prev, "decimal numbers are not supported, only integers"
		case t.Text == "." && next.Kind == TokInt:
			return t, "decimal numbers are not supported, only integers"
		case t.Text == "." && prev.Kind == TokIdent && (next.Kind == TokIdent || next.is(TokOp, "*")):
			return prev, "qualified names such as " + QuoteIdent(prev.Text) + "." + nameText(next) + " are not supported yet"
		case t.Text == "," && prev.Kind == TokIdent && p.at(-2).is(TokKeyword, "FROM"):
			return t, "joins are not supported yet"
		case t.Text == "(" && (prev.is(TokIdent, "unique") || prev.is(TokIdent, "check")):
			return prev, notYet[prev.Text] + " is not supported yet" // UNIQUE (a) after the columns
		}
	case TokKeyword:
		switch {
		case t.Text == "NOT" && prev.is(TokIdent, "if") && next.is(TokIdent, "exists"):
			return prev, "IF NOT EXISTS is not supported yet"
		case t.Text == "NOT" && next.Kind == TokIdent && negatable[next.Text]:
			return t, "NOT " + strings.ToUpper(next.Text) + " is not supported yet"
		case t.Text == "OR" && prev.is(TokKeyword, "INSERT") && next.Kind == TokIdent:
			return t, "INSERT OR " + strings.ToUpper(next.Text) + " is not supported yet"
		case t.Text == "KEY" && prev.is(TokIdent, "foreign"):
			return prev, "FOREIGN KEY is not supported yet"
		case t.Text == "PRIMARY" && next.is(TokKeyword, "KEY") && p.at(2).is(TokOp, "("):
			return t, "a separate PRIMARY KEY (...) is not supported yet; write PRIMARY KEY after the column's type"
		case t.Text == "AS" && p.afterTable():
			return t, "table aliases are not supported yet"
		}
	case TokIdent:
		w := t.Text
		if prev.Kind == TokEOF || prev.is(TokOp, ";") || prev.is(TokKeyword, "EXPLAIN") {
			if msg, ok := statementsNotYet[w]; ok {
				return t, msg
			}
		}
		switch {
		case w == "group" && next.is(TokKeyword, "BY"):
			return t, "GROUP BY is not supported yet"
		case w == "join" || joinWords[w] && (next.is(TokIdent, "join") || next.is(TokIdent, "outer") && p.at(2).is(TokIdent, "join")):
			return t, "joins are not supported yet"
		case w == "in" && next.is(TokOp, "("):
			return t, "IN is not supported yet"
		case w == "on" && next.is(TokIdent, "conflict"):
			return t, "ON CONFLICT is not supported yet"
		case w == "exists" && prev.is(TokIdent, "if"):
			return prev, "IF EXISTS is not supported yet"
		case w == "autoincrement":
			return t, "AUTOINCREMENT is not needed: an INTEGER PRIMARY KEY is numbered automatically"
		case (w == "index" || w == "view" || w == "trigger") && (prev.is(TokKeyword, "CREATE") || prev.is(TokKeyword, "DROP")):
			return t, prev.Text + " " + strings.ToUpper(w) + " is not supported yet"
		case w == "unique" && prev.is(TokKeyword, "CREATE"):
			return t, "CREATE UNIQUE INDEX is not supported yet"
		case prev.is(TokIdent, "constraint"):
			return prev, "CONSTRAINT is not supported yet" // CONSTRAINT name ... after the columns
		case notYet[w] != "":
			return t, notYet[w] + " is not supported yet"
		case p.afterTable() && (next.is(TokIdent, "join") || next.Kind == TokIdent && joinWords[next.Text]):
			return next, "joins are not supported yet" // FROM a x JOIN b y: the join matters more
		case p.afterTable():
			return t, "table aliases are not supported yet"
		}
	}
	return Token{}, ""
}

// afterTable reports whether the next token follows FROM and a table name.
func (p *parser) afterTable() bool {
	return p.at(-1).Kind == TokIdent && p.at(-2).is(TokKeyword, "FROM")
}

// at returns the token i places after the next one, or before it for a
// negative i. Past either end it returns a token of kind TokEOF.
func (p *parser) at(i int) Token {
	if j := p.pos + i; j >= 0 && j < len(p.toks) {
		return p.toks[j]
	}
	return Token{Kind: TokEOF}
}

// nameText writes the name or star after a dot the way it was meant.
func nameText(t Token) string {
	if t.Kind == TokIdent {
		return QuoteIdent(t.Text)
	}
	return t.Text
}

// is reports whether t is of the given kind and has the given text.
func (t Token) is(kind TokenKind, text string) bool { return t.Kind == kind && t.Text == text }
