package emberdb

import (
	"errors"

	"github.com/retgere5/emberdb/pkg/db"
	"github.com/retgere5/emberdb/pkg/sql"
)

// Conn is a session on a database. It runs statements one at a time, and
// BEGIN, COMMIT and ROLLBACK open and end a transaction that spans several of
// them. A Conn is for one goroutine at a time; give each goroutine its own.
//
// BEGIN starts a read transaction on a snapshot of the database. The first
// statement that writes turns it into a write transaction, which first waits
// for any other write transaction to end. If another transaction committed
// after BEGIN, what this one read may be out of date, so that statement
// fails with ErrConflict: roll back and try again.
type Conn struct {
	d  *DB
	tx *db.Tx // the transaction BEGIN opened, if any
}

// Conn opens a session on the database.
func (d *DB) Conn() *Conn { return &Conn{d: d} }

// Exec runs one statement, in the open transaction if there is one. Each ?
// in it takes the next value from args: an integer, a string, or nil for
// NULL.
func (c *Conn) Exec(query string, args ...interface{}) (*Result, error) {
	st, err := sql.Parse(query)
	if err != nil {
		return nil, err
	}
	params, err := bindParams(st, args)
	if err != nil {
		return nil, err
	}
	return c.run(st, params)
}

// ExecScript runs statements separated by semicolons, which take no
// parameters. It stops at the first error; the statements before it keep
// their effect.
func (c *Conn) ExecScript(script string) error {
	stmts, err := sql.ParseAll(script)
	if err != nil {
		return err
	}
	for _, st := range stmts {
		if _, err := bindParams(st, nil); err != nil {
			return err
		}
		if _, err := c.run(st, nil); err != nil {
			return err
		}
	}
	return nil
}

// Tables returns the names of the tables, sorted, as the open transaction
// sees them.
func (c *Conn) Tables() ([]string, error) { return tableNames(c.read) }

// Schema returns the CREATE TABLE and CREATE INDEX statements of a table, as
// the open transaction sees them.
func (c *Conn) Schema(name string) (string, error) { return tableSchema(c.read, name) }

// Close rolls back the open transaction, if there is one.
func (c *Conn) Close() error {
	if c.tx != nil {
		tx := c.tx
		c.tx = nil
		tx.Rollback()
	}
	return nil
}

// read runs fn in the open transaction, or in a read transaction of its own.
func (c *Conn) read(fn func(tx *db.Tx) error) error {
	if c.tx != nil {
		return fn(c.tx)
	}
	return c.d.kv.View(fn)
}

func (c *Conn) run(st sql.Stmt, params []interface{}) (*Result, error) {
	switch st.(type) {
	case *sql.Begin:
		if c.tx != nil {
			return nil, errors.New("a transaction is already open")
		}
		tx, err := c.d.kv.BeginRead()
		if err != nil {
			return nil, err
		}
		c.tx = tx
		return &Result{}, nil
	case *sql.Commit, *sql.Rollback:
		if c.tx == nil {
			return nil, errors.New("no transaction is open")
		}
		tx := c.tx
		c.tx = nil
		if _, ok := st.(*sql.Commit); !ok {
			return &Result{}, tx.Rollback()
		}
		if err := tx.Commit(); err != nil {
			tx.Rollback() // a commit that stopped early still holds the writer role
			return nil, err
		}
		return &Result{}, nil
	}
	if c.tx == nil {
		return c.d.run(st, params)
	}
	if writes(st) {
		if err := c.tx.Upgrade(); err != nil {
			return nil, err
		}
	}
	// A statement checks everything before it writes, so one that fails
	// leaves the transaction as it was. An error from storage aborts the
	// transaction instead, and it has to be rolled back.
	x := &executor{tx: c.tx, params: params, maxEntry: c.d.kv.MaxEntrySize()}
	return x.exec(st)
}
