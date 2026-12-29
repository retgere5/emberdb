// Package emberdb is an embedded SQL database: tables of INTEGER and TEXT
// columns in a single crash-safe file, with no dependencies outside the
// standard library.
//
//	d, err := emberdb.Open("shop.db")
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer d.Close()
//	_, err = d.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT NOT NULL)")
//	_, err = d.Exec("INSERT INTO items (name) VALUES (?)", "lamp")
//	res, err := d.Exec("SELECT id, name FROM items WHERE id >= ?", 1)
//
// Statements are parsed by package sql and run on the transactions of
// package db. A DB is safe for concurrent use, and each statement run
// through it is a transaction of its own: a SELECT reads a snapshot and
// never waits, and statements that write take turns. A transaction that
// spans several statements runs on a Conn, a session for one goroutine:
//
//	c := d.Conn()
//	defer c.Close()
//	_, err = c.Exec("BEGIN")
//	_, err = c.Exec("UPDATE items SET name = ? WHERE id = ?", "desk lamp", 1)
//	_, err = c.Exec("COMMIT")
package emberdb

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

// DB is an open database. It is safe for concurrent use by many goroutines.
type DB struct {
	kv *db.DB
}

var (
	// ErrConflict is the error of a statement that writes in a transaction
	// that began before another transaction committed: what it read may be
	// out of date. Roll the transaction back and run it again.
	ErrConflict = db.ErrConflict
	// ErrBusy is the error of a statement that waited too long for another
	// write transaction to end.
	ErrBusy = db.ErrBusy
	// ErrLocked is returned by Open when the database is already open, in
	// this process or another.
	ErrLocked = db.ErrLocked
)

var (
	errNeedConn   = errors.New("BEGIN, COMMIT and ROLLBACK need a Conn: use DB.Conn")
	errScriptOpen = errors.New("the script ended inside a transaction, which was rolled back")
)

// Result is what a statement gives back: the columns and rows of a SELECT,
// or the number of rows an INSERT, UPDATE or DELETE changed. Values are nil
// for NULL, int64 or string.
type Result struct {
	Columns      []string
	Rows         [][]interface{}
	RowsAffected int
}

// Open opens the database at path, creating it if it does not exist. It fails
// with ErrLocked while another DB, in this process or another, has it open.
func Open(path string) (*DB, error) { return OpenWith(path, nil) }

// OpenWith is Open with options, such as the size of the page cache. A field
// left at zero, or no options at all, means the default.
func OpenWith(path string, opts *db.Options) (*DB, error) {
	kv, err := db.Open(path, opts)
	if err != nil {
		return nil, err
	}
	return &DB{kv: kv}, nil
}

// Close closes the database. A transaction still open on a Conn is not
// committed.
func (d *DB) Close() error { return d.kv.Close() }

// Exec runs one statement in a transaction of its own. Each ? in it takes
// the next value from args: an integer, a string, or nil for NULL.
func (d *DB) Exec(query string, args ...interface{}) (*Result, error) {
	st, err := sql.Parse(query)
	if err != nil {
		return nil, err
	}
	params, err := bindParams(st, args)
	if err != nil {
		return nil, err
	}
	return d.run(st, params)
}

// ExecScript runs statements separated by semicolons, which take no
// parameters, on a Conn of its own, so BEGIN and COMMIT work inside it. It
// stops at the first error; the statements before it keep their effect. A
// transaction the script leaves open is rolled back, and that is an error.
func (d *DB) ExecScript(script string) error {
	c := d.Conn()
	err := c.ExecScript(script)
	if c.tx != nil && err == nil {
		err = errScriptOpen
	}
	c.Close()
	return err
}

// Tables returns the names of the tables, sorted.
func (d *DB) Tables() ([]string, error) { return tableNames(d.kv.View) }

// Schema returns the CREATE TABLE statement of a table, followed by a CREATE
// INDEX statement for each of its indexes, separated by semicolons and
// newlines.
func (d *DB) Schema(name string) (string, error) { return tableSchema(d.kv.View, name) }

func tableNames(read func(func(tx *db.Tx) error) error) ([]string, error) {
	var names []string
	err := read(func(tx *db.Tx) error {
		tables, err := listTables(tx)
		for _, t := range tables {
			names = append(names, t.name)
		}
		return err
	})
	return names, err
}

func tableSchema(read func(func(tx *db.Tx) error) error, name string) (string, error) {
	var s string
	err := read(func(tx *db.Tx) error {
		t, err := getTable(tx, name)
		if err != nil {
			return err
		}
		parts := []string{t.createSQL()}
		for _, ix := range t.indexes {
			parts = append(parts, ix.createSQL(t))
		}
		s = strings.Join(parts, ";\n")
		return nil
	})
	return s, err
}

// run runs a statement in a transaction of its own: a read transaction for
// one that only reads, a write transaction committed if the statement
// succeeds for one that writes.
func (d *DB) run(st sql.Stmt, params []interface{}) (*Result, error) {
	switch st.(type) {
	case *sql.Begin, *sql.Commit, *sql.Rollback:
		return nil, errNeedConn
	}
	x := &executor{params: params, maxEntry: d.kv.MaxEntrySize()}
	if !writes(st) {
		tx, err := d.kv.BeginRead()
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		x.tx = tx
		return x.exec(st)
	}
	tx, err := d.kv.Begin()
	if err != nil {
		return nil, err
	}
	x.tx = tx
	res, err := x.exec(st)
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		tx.Rollback() // a commit that stopped early still holds the writer role
		return nil, err
	}
	return res, nil
}

// writes reports whether a statement changes the database.
func writes(st sql.Stmt) bool {
	switch st.(type) {
	case *sql.Insert, *sql.Update, *sql.Delete, *sql.CreateTable, *sql.DropTable, *sql.CreateIndex, *sql.DropIndex:
		return true
	}
	return false
}

// bindParams checks that args has a value for every ? of the statement and
// converts the values to int64, string or nil.
func bindParams(st sql.Stmt, args []interface{}) ([]interface{}, error) {
	if n := countParams(st); n != len(args) {
		noun := "parameters"
		if n == 1 {
			noun = "parameter"
		}
		return nil, fmt.Errorf("statement needs %d %s, got %d", n, noun, len(args))
	}
	params := make([]interface{}, len(args))
	for i, a := range args {
		switch v := a.(type) {
		case nil, string, int64:
			params[i] = v
		case int:
			params[i] = int64(v)
		case int8:
			params[i] = int64(v)
		case int16:
			params[i] = int64(v)
		case int32:
			params[i] = int64(v)
		case uint8:
			params[i] = int64(v)
		case uint16:
			params[i] = int64(v)
		case uint32:
			params[i] = int64(v)
		case uint:
			if uint64(v) > math.MaxInt64 {
				return nil, fmt.Errorf("parameter %d is too large", i+1)
			}
			params[i] = int64(v)
		case uint64:
			if v > math.MaxInt64 {
				return nil, fmt.Errorf("parameter %d is too large", i+1)
			}
			params[i] = int64(v)
		default:
			return nil, fmt.Errorf("unsupported parameter type %T (use an integer, a string or nil)", a)
		}
	}
	return params, nil
}

// countParams returns how many ? placeholders a statement has. They are
// numbered from 1 in order, so this is the highest number.
func countParams(st sql.Stmt) int {
	n := 0
	// EXPLAIN does not run its statement, so it takes no values.
	eachExpr(st, func(e sql.Expr, _ string) {
		walkExpr(e, func(e sql.Expr) {
			if p, ok := e.(*sql.Param); ok && p.Index > n {
				n = p.Index
			}
		})
	})
	return n
}

// eachExpr calls fn for every expression a statement has at the top of a
// clause, with the clause's name. The name is empty where an aggregate
// function may stand: the results, HAVING and ORDER BY of a SELECT.
func eachExpr(st sql.Stmt, fn func(e sql.Expr, place string)) {
	switch s := st.(type) {
	case *sql.Select:
		for _, item := range s.Items {
			fn(item.Expr, "")
		}
		fn(s.Where, "WHERE")
		for _, g := range s.GroupBy {
			fn(g, "GROUP BY")
		}
		fn(s.Having, "")
		for _, o := range s.OrderBy {
			fn(o.Expr, "")
		}
		fn(s.Limit, "LIMIT")
		fn(s.Offset, "OFFSET")
	case *sql.Insert:
		for _, row := range s.Rows {
			for _, e := range row {
				fn(e, "INSERT")
			}
		}
	case *sql.Update:
		for _, a := range s.Set {
			fn(a.Value, "UPDATE")
		}
		fn(s.Where, "WHERE")
	case *sql.Delete:
		fn(s.Where, "WHERE")
	}
}

// walkExpr calls fn for e and every expression inside it.
func walkExpr(e sql.Expr, fn func(sql.Expr)) {
	if e == nil {
		return
	}
	fn(e)
	for _, c := range children(e) {
		walkExpr(c, fn)
	}
}

// children returns the expressions directly inside e.
func children(e sql.Expr) []sql.Expr {
	switch e := e.(type) {
	case *sql.Unary:
		return []sql.Expr{e.X}
	case *sql.Binary:
		return []sql.Expr{e.L, e.R}
	case *sql.LikeEscape:
		return []sql.Expr{e.X, e.Pattern, e.Escape}
	case *sql.IsNull:
		return []sql.Expr{e.X}
	case *sql.In:
		return append([]sql.Expr{e.X}, e.List...)
	case *sql.Between:
		return []sql.Expr{e.X, e.Lo, e.Hi}
	case *sql.FuncCall:
		return e.Args
	}
	return nil
}
