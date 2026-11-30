// Command emberdb is an interactive SQL shell for an emberdb database.
//
//	go run ./cmd/emberdb shop.db
//
// Statements end with a semicolon and may span several lines. Lines that
// start with a dot are shell commands: .tables, .schema, .help and .quit.
// When the input is not a terminal the shell prints no prompts, so a script
// can be piped in:
//
//	go run ./cmd/emberdb shop.db < setup.sql
package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/retgere5/emberdb"
	"github.com/retgere5/emberdb/pkg/sql"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: emberdb FILE")
		os.Exit(2)
	}
	d, err := emberdb.Open(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	interactive := isTerminal(os.Stdin)
	if interactive {
		fmt.Printf("emberdb %s. Statements end with ';'. Type .help for commands.\n", os.Args[1])
	}
	c := d.Conn()
	err = run(c, os.Stdin, os.Stdout, interactive)
	c.Close()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// run reads statements and commands from in and writes their results to
// out, until the input ends or .quit.
func run(d *emberdb.Conn, in io.Reader, out io.Writer, interactive bool) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	var pending string // text of a statement that has not ended yet
	prompt := func() {
		if !interactive {
			return
		}
		if strings.TrimSpace(pending) == "" {
			fmt.Fprint(out, "emberdb> ")
		} else {
			fmt.Fprint(out, "   ...> ")
		}
	}
	prompt()
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(pending) == "" && strings.HasPrefix(strings.TrimSpace(line), ".") {
			if command(d, strings.Fields(line), out) {
				return nil
			}
			pending = ""
			prompt()
			continue
		}
		pending += line + "\n"
		for {
			stmt, rest, done := nextStatement(pending)
			if !done {
				break
			}
			execute(d, stmt, out)
			// Error positions count from the start of the statement, so
			// the next one starts at its first character.
			pending = strings.TrimLeft(rest, " \t\r\n")
		}
		if strings.TrimSpace(pending) == "" {
			pending = ""
		}
		prompt()
	}
	if err := sc.Err(); err != nil {
		return err
	}
	execute(d, pending, out) // a last statement may lack its semicolon
	return nil
}

// nextStatement finds the first statement that ends with a semicolon in
// text, and returns it and the text after it. It uses the SQL lexer, so a
// semicolon inside a string or a comment does not count. When text holds no
// complete statement yet, done is false. Text the lexer rejects outright is
// returned whole, so that running it reports the error.
func nextStatement(text string) (stmt, rest string, done bool) {
	toks, err := sql.Tokenize(text)
	if err != nil {
		var serr *sql.Error
		if errors.As(err, &serr) && strings.HasPrefix(serr.Msg, "unterminated") {
			return "", text, false // a string or comment goes on in the next line
		}
		return text, "", true
	}
	for _, t := range toks {
		if t.Kind == sql.TokOp && t.Text == ";" {
			off := byteOffset(text, t.Line, t.Col)
			return text[:off], text[off+1:], true
		}
	}
	return "", text, false
}

// byteOffset converts a token position, a line and a column counted in
// characters, into a byte offset in text.
func byteOffset(text string, line, col int) int {
	l, c := 1, 1
	for i, r := range text {
		if l == line && c == col {
			return i
		}
		if r == '\n' {
			l, c = l+1, 1
		} else {
			c++
		}
	}
	return len(text)
}

// execute runs one statement and prints its result. Text that holds nothing
// but white space and comments is skipped.
func execute(d *emberdb.Conn, stmt string, out io.Writer) {
	toks, err := sql.Tokenize(stmt)
	if err == nil && len(toks) == 1 {
		return
	}
	res, err := d.Exec(stmt)
	if err != nil {
		fmt.Fprintf(out, "Error: %v\n", err)
		return
	}
	if res.Columns != nil {
		printTable(out, res)
		return
	}
	switch toks[0].Text {
	case "INSERT", "UPDATE", "DELETE":
		fmt.Fprintf(out, "OK (%s affected)\n", plural(res.RowsAffected, "row"))
	default:
		fmt.Fprintln(out, "OK")
	}
}

// command runs a shell command and reports whether the shell should stop.
func command(d *emberdb.Conn, fields []string, out io.Writer) bool {
	switch fields[0] {
	case ".quit", ".exit":
		return true
	case ".help":
		fmt.Fprint(out, `.tables          list the tables
.schema [TABLE]  show CREATE TABLE and CREATE INDEX statements
.help            show this help
.quit            leave the shell
Statements end with ';' and may span lines.
`)
	case ".tables":
		names, err := d.Tables()
		switch {
		case err != nil:
			fmt.Fprintf(out, "Error: %v\n", err)
		case len(names) == 0:
			fmt.Fprintln(out, "(no tables)")
		default:
			fmt.Fprintln(out, strings.Join(names, "\n"))
		}
	case ".schema":
		names := fields[1:]
		if len(names) == 0 {
			var err error
			if names, err = d.Tables(); err != nil {
				fmt.Fprintf(out, "Error: %v\n", err)
				return false
			}
		}
		for _, name := range names {
			s, err := d.Schema(name)
			if err != nil {
				fmt.Fprintf(out, "Error: %v\n", err)
				continue
			}
			fmt.Fprintln(out, s+";")
		}
	default:
		fmt.Fprintf(out, "Error: unknown command %s (try .help)\n", fields[0])
	}
	return false
}

// printTable prints a result as a table. Numbers are aligned right, text
// and NULL left.
func printTable(out io.Writer, res *emberdb.Result) {
	cells := make([][]string, len(res.Rows))
	widths := make([]int, len(res.Columns))
	for i, c := range res.Columns {
		widths[i] = utf8.RuneCountInString(c)
	}
	for r, row := range res.Rows {
		cells[r] = make([]string, len(row))
		for i, v := range row {
			cells[r][i] = format(v)
			if w := utf8.RuneCountInString(cells[r][i]); w > widths[i] {
				widths[i] = w
			}
		}
	}
	border := "+"
	for _, w := range widths {
		border += strings.Repeat("-", w+2) + "+"
	}
	line := func(vals []string, right func(i int) bool) {
		s := "|"
		for i, v := range vals {
			pad := strings.Repeat(" ", widths[i]-utf8.RuneCountInString(v))
			if right(i) {
				s += " " + pad + v + " |"
			} else {
				s += " " + v + pad + " |"
			}
		}
		fmt.Fprintln(out, s)
	}
	fmt.Fprintln(out, border)
	line(res.Columns, func(int) bool { return false })
	fmt.Fprintln(out, border)
	for r, row := range res.Rows {
		line(cells[r], func(i int) bool { _, isInt := row[i].(int64); return isInt })
	}
	if len(res.Rows) > 0 {
		fmt.Fprintln(out, border)
	}
	fmt.Fprintf(out, "(%s)\n", plural(len(res.Rows), "row"))
}

func format(v interface{}) string {
	switch v := v.(type) {
	case nil:
		return "NULL"
	case int64:
		return strconv.FormatInt(v, 10)
	}
	return fmt.Sprint(v)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.Itoa(n) + " " + word + "s"
}
