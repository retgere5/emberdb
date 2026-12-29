# emberdb, part 3: from SQL text to a tree

Parts [1](01-storage.md) and [2](02-durability.md) built a key-value store
that survives crashes. To turn it into a SQL database, the first step is to
understand what someone types: a string like

    SELECT name FROM users WHERE id >= ? AND name IS NOT NULL ORDER BY name

has to become a structure the database can work with. This part is about that
step, the SQL frontend in `pkg/sql`: a lexer that cuts the text into tokens,
and a parser that builds a syntax tree out of them. Running the tree against
the store is the job of the executor in part 4.

Both are written by hand, in about 1,200 lines with comments. Parser
generators exist, and some large databases use them, but generated code is
hard to read and tends to give poor error messages. A hand-written parser is
easy to follow, and that is the point of this project.

## The language

emberdb speaks a deliberately small dialect:

```sql
CREATE TABLE users (id INTEGER PRIMARY KEY, name TEXT NOT NULL)
INSERT INTO users (id, name) VALUES (1, 'ada'), (2, 'grace')
SELECT id, name AS who FROM users WHERE id > ? ORDER BY name DESC LIMIT 10
UPDATE users SET name = 'Ada' WHERE id = 1
DELETE FROM users WHERE name IS NULL
DROP TABLE IF EXISTS users
CREATE UNIQUE INDEX users_name ON users (name)
BEGIN; COMMIT; ROLLBACK
```

`CREATE TABLE` also takes `IF NOT EXISTS`. IF and EXISTS are not keywords,
only words the parser looks for in that one place, so a table can still be
called `if`. The same goes for INDEX, UNIQUE and ON in `CREATE INDEX`.

Two types, INTEGER and TEXT. Expressions have the usual arithmetic, `||` to
join strings, comparisons, LIKE, IN and BETWEEN (each with NOT), AND, OR,
NOT, IS NULL, and `?`
placeholders for values that are bound when the statement runs. Function
calls such as `count(*)` and `lower(name)`, GROUP BY and HAVING are there too.
There are no joins or subqueries. Each would be a project of its own, and
neither changes how parsing works.

## Cutting text into tokens

A lexer turns the text into a list of tokens, the words of the language.
`Tokenize` returns them with a kind, a text and a position:

```
SELECT name FROM users WHERE id = ?

KEYWORD:SELECT@1:1  IDENT:name@1:8  KEYWORD:FROM@1:13  IDENT:users@1:18
KEYWORD:WHERE@1:24  IDENT:id@1:30   OP:=@1:33          PARAM:?@1:35  EOF@1:36
```

Most of the lexer's work is deciding what counts as one token, and what a
token means:

- Keywords are case-insensitive and reserved. `select`, `Select` and `SELECT`
  are the same token, and a column named `order` has to be written in double
  quotes, `"order"`.
- Unquoted names are folded to lower case and quoted names are kept as they
  are, which is what PostgreSQL does. `Users` and `users` are the same table;
  `"Users"` is a different one.
- Strings use single quotes, and a quote inside a string is written twice:
  `'it''s'`.
- `--` starts a comment that runs to the end of the line, and `/* */` encloses
  one. The lexer drops them. (They matter more than they seem; part 6, on SQL
  injection, comes back to comments.)
- An integer has to fit in 64 bits. `9223372036854775808` is an error at the
  lexer, with its position, rather than a silent overflow later.

The positions count lines and characters, not bytes, so that an error points
at the right place even when the line holds accented letters. They are what
makes the error messages below possible, and they cost almost nothing to keep.

## One function per rule

The parser is a recursive descent parser. Each rule of the grammar becomes a
method that consumes the tokens of that rule, calling the methods of smaller
rules as it goes. A statement starts with a keyword that says which rule
applies:

```go
switch t.Text {
case "SELECT":
	return p.selectStmt()
case "CREATE":
	return p.createTable()
case "INSERT":
	return p.insert()
// ...
}
```

Inside a rule, the code reads almost like the grammar. Here is the part of
`selectStmt` after the result columns:

```go
if p.acceptKeyword("FROM") {
	if s.From, err = p.name("a table name"); err != nil {
		return nil, err
	}
}
if s.Where, err = p.where(); err != nil {
	return nil, err
}
if p.acceptKeyword("ORDER") {
	if err := p.expectKeyword("BY"); err != nil {
		return nil, err
	}
	// ... one or more expressions, each with an optional ASC or DESC
}
```

`acceptKeyword` takes the next token if it is that keyword and reports whether
it did; `expectKeyword` insists on it and produces an error otherwise. With a
handful of helpers like these, every statement is a page of plain code.

## Expressions and precedence

Statements are the easy part. Expressions are where a parser has to think,
because `1 + 2 * 3` is not `(1 + 2) * 3`. Operators bind with different
strength, and emberdb uses nine levels, loosest first:

```
level  operators                example
1      OR                       a OR b
2      AND                      a AND b
3      NOT (prefix)             NOT a
4      IS NULL, IS NOT NULL     a IS NULL
5      = != <> < <= > >=        a = b
       LIKE, NOT LIKE           a LIKE 'b%'
       IN, NOT IN               a IN (1, 2)
       BETWEEN, NOT BETWEEN     a BETWEEN 1 AND 9
6      + -                      a + b
7      * / %                    a * b
8      ||                       a || b
9      - (prefix)               -a
```

One way to parse this is to write a function per level, each calling the next
one up. emberdb uses precedence climbing instead, which handles all the
binary operators with one function and a table. With the error handling and
the limits described further down taken out, it comes to this:

```go
// exprAbove parses an expression whose operators all bind at least as
// tightly as level min.
func (p *parser) exprAbove(min int) Expr {
	left := p.operand() // a literal, a name, (expr), or a prefix operator
	for {
		b, ok := binary(p.peek())
		if !ok || b.prec < min {
			return left
		}
		p.next()
		right := p.exprAbove(b.prec + 1)
		left = &Binary{Op: b.op, L: left, R: right}
	}
}
```

Follow it on `1 + 2 * 3`. The call starts at level 1 and reads the operand
`1`. Then it sees `+`, at level 6, which is high enough, so it parses the right
side with `exprAbove(7)`. That call reads `2`, sees `*`, at level 7, which is
still high enough, so it takes `3` as well and returns `2 * 3`. Back at the
top, the result is `1 + (2 * 3)`.

Now follow `1 - 2 - 3`. The right side of the first `-` is parsed at level 7,
so it stops before the second `-`, which is only at level 6, and returns just
`2`. The loop at the top then takes the second `-`, and the result is
`(1 - 2) - 3`. Parsing the right side one level up is what makes operators of
the same level group to the left.

Prefix operators fit in at the start. `NOT` parses its operand at level 3, so
`NOT a = b` is `NOT (a = b)`; unary minus parses its operand at level 9, so
`-a * b` is `(-a) * b`. `IS NULL` is a postfix operator, checked in the same
loop as the binary ones.

## Comparisons do not chain

In SQLite, `1 < 2 < 3` is legal. It means `(1 < 2) < 3`, which compares the
result of the first comparison, a truth value, with 3. That is almost never
what the person meant. PostgreSQL refuses it, and so does emberdb:

```
SELECT 1 < 2 < 3
line 1, column 14: comparison operators cannot be chained
```

Parentheses, `(1 < 2) < 3`, still work for anyone who means it.

`LIKE` and `NOT LIKE` bind like other comparisons. Patterns are case
sensitive, as in PostgreSQL: `%` matches zero or more characters and `_`
matches one Unicode code point. With `ESCAPE`, the character after the
escape character stands for itself. For example, `price LIKE '100!%' ESCAPE '!'`
matches only `100%`, and `!!` in the same pattern would match one `!`.
The operands must be TEXT, and a NULL in any of them gives NULL. The
escape character must be exactly one Unicode code point. Leaving it at the
end of the pattern with nothing to escape is an error.

`IN` and `BETWEEN` are comparisons too, and `BETWEEN` holds the one AND in
the language that is not the logical operator. In `x BETWEEN 1 AND 2 AND
y = 3`, the first AND belongs to BETWEEN and the second joins two
conditions. The parser gets that by reading each bound one level above the
comparisons: the lower bound stops at the AND, which BETWEEN then takes for
itself, and the upper bound stops at the next AND, which is left to the
level that handles AND. A bound can still be `a + 1` but not `a = 1`, unless
it is in parentheses.

## Error messages

Every error carries the position of the token that caused it, and names what
the parser expected and what it found:

```
SELECT name FROM
line 1, column 17: expected a table name, found end of input

INSERT INTO users VALUES ()
line 1, column 27: expected an expression, found )

SELECT * FROM order
line 1, column 15: expected a table name, found keyword ORDER (write "order" to use it as a name)
```

The last one is the most common mistake of all, a reserved word used as a
name, so it gets a hint of its own. A parser that just says "syntax error"
leaves the user to find the problem; one that says where and what usually
saves them the search.

The second most common is SQL from another database. People type what they
know, and when parsing stops at something emberdb does not have yet, the
error says so instead of naming a token:

```
SELECT * FROM users u JOIN orders o ON u.id = o.user_id
line 1, column 23: joins are not supported yet

SELECT * FROM users WHERE id IN (SELECT user_id FROM orders)
line 1, column 34: subqueries are not supported yet
```

The lexer reads `.` even though the parser does not accept it: it can then
tell `users.name` and `1.5` apart and name what each one is. These hints only
replace the message of an error the parser reports anyway, so they cannot
change which statements it accepts. Words like GROUP and LEFT are not
keywords, so a column can still have that name, and the tests check both
sides: every hint has a case with its exact message, and statements that use
those words as names must still parse. LIKE, IN and BETWEEN are not keywords
either. The parser reads them as operators only where an operator can
stand, and never when they are written in double quotes, so `"like"` is
always a name. ESCAPE is special only after a LIKE or NOT LIKE pattern.

## Printing the tree back

Every node of the tree can print itself as SQL. Expressions are printed with
a pair of parentheses around every operator, so the shape of the tree is
visible in the text:

```
SELECT a OR b AND c
SELECT (a OR (b AND c))

SELECT -a * b + c
SELECT (((-a) * b) + c)
```

This is handy in tests, where it says at a glance how something was parsed.
It also gives a property that is easy to check: printing a parsed statement
and parsing the result has to give the same statement again.

## Testing it

The parser has the usual table tests: inputs with the tree they should print,
and broken inputs with the exact error and position they should give. On top
of that, Go's built-in fuzzer feeds it arbitrary text. For every input, the
parser must not panic, and if it accepts the input, the printed statements must
parse again and print the same way. A one-minute run tries about 17 million
inputs.

Thinking through that property found a bug before the fuzzer did. A chain like
`1 + 1 + 1 + ... + 1` is parsed by the loop above, without any recursion, but
it builds a tree as deep as the chain is long. The printed form then has a
pair of parentheses for every operator, nested as deep as the tree, and the
parser's limit on nesting rejected its own output. The fix was to limit what
matters: the height of the tree, at 1000 operators. SQLite has the same limit,
for the same reason: anything that walks the tree recursively, from the
printer to the executor, needs some bound on how deep it can go. A separate
limit on the parser's own recursion stops input like ten thousand opening
parentheses, which would otherwise exhaust the stack without building any tree
at all.

## Placeholders

A `?` in a statement stands for a value supplied when the statement runs, and
the parser numbers them in order:

```sql
SELECT * FROM users WHERE id >= ? AND name = ?   -- ?1 and ?2
```

They are here from the start because the alternative, building statements by
pasting user input into SQL text, is how SQL injection happens.
[Part 6](06-security.md) looks at injection from the parser's side: what an
injected string does to the tree, and why a placeholder cannot do the same.

## What comes next

The parser knows nothing about tables. It accepts
`SELECT nonsense FROM nowhere` without complaint, because whether a table or a
column exists is a question for the catalog, not for the grammar. Part 4 adds
that: a catalog of tables stored in the B+tree, rows encoded as key-value
pairs, and an executor that turns these trees into scans, filters and
results.
