// Package sql turns SQL text into a syntax tree. A lexer cuts the text into
// tokens, and a parser builds statements and expressions from them. The
// package knows nothing about tables or rows; running a statement is the
// executor's job.
package sql

import "fmt"

// TokenKind says what kind of token a Token is.
type TokenKind int

// Token kinds.
const (
	TokEOF TokenKind = iota
	TokIdent
	TokKeyword
	TokInt
	TokString
	TokParam
	TokOp
)

var kindNames = [...]string{"EOF", "IDENT", "KEYWORD", "INT", "STRING", "PARAM", "OP"}

func (k TokenKind) String() string {
	if k < 0 || int(k) >= len(kindNames) {
		return fmt.Sprintf("TokenKind(%d)", int(k))
	}
	return kindNames[k]
}

// Token is one token of SQL text. Text holds the name of an identifier
// (lowercased unless it was quoted), a keyword in upper case, the digits of
// an integer, the value of a string without its quotes, or the operator.
// Line and Col say where the token starts, counting from 1; Col counts
// characters, not bytes.
type Token struct {
	Kind      TokenKind
	Text      string
	Line, Col int
}

// keywords are the reserved words. A name that is one of them has to be
// quoted.
var keywords = map[string]bool{
	"SELECT": true, "FROM": true, "WHERE": true, "INSERT": true, "INTO": true,
	"VALUES": true, "CREATE": true, "TABLE": true, "DROP": true, "DELETE": true,
	"UPDATE": true, "SET": true, "AND": true, "OR": true, "NOT": true,
	"NULL": true, "IS": true, "PRIMARY": true, "KEY": true, "INTEGER": true,
	"INT": true, "TEXT": true, "ORDER": true, "BY": true, "ASC": true,
	"DESC": true, "LIMIT": true, "OFFSET": true, "AS": true, "BEGIN": true,
	"COMMIT": true, "ROLLBACK": true, "EXPLAIN": true,
}

// operators lists the operator tokens, two-character ones first so that the
// lexer takes the longest match. The parser accepts "||" (string join) but not
// ".", which it reads only to explain that it is not supported yet.
var operators = []string{
	"!=", "<>", "<=", ">=", "||",
	"(", ")", ",", ";", "*", "=", "<", ">", "+", "-", "/", "%", ".",
}

// Error is a syntax error at a position in the SQL text.
type Error struct {
	Line, Col int
	Msg       string
}

func (e *Error) Error() string {
	return fmt.Sprintf("line %d, column %d: %s", e.Line, e.Col, e.Msg)
}
