package sqlscan

import (
	_ "embed"
	"strings"
)

// Kind says what a statement does, as far as routing is concerned.
type Kind uint8

const (
	Other     Kind = iota // SET, SHOW, EXPLAIN: neither moves nor writes
	Read                  // a SELECT that writes nothing
	Write                 // changes rows or structure
	Begin                 // opens a transaction
	Commit                // ends one
	Rollback              // abandons one
	Savepoint             // SAVEPOINT, RELEASE, ROLLBACK TO
	Opaque                // CALL and DO: may write anything
)

// Operand is a value in a statement: a parameter number, or a literal.
type Operand struct {
	Param int
	Text  string
	Array bool // the operand holds a list, as in = ANY($1)
}

// TableRead is one use of a table by a query.
type TableRead struct {
	Table string
	Eq    map[string][]Operand // column must equal one of these
	Cols  map[string]bool      // columns the query looks at
	All   bool                 // looks at every column
	Exact bool                 // the equalities are the only filter on this table
	Joins []Join               // equalities with columns of other tables, not pinned to a value

	Partners []Partner // tables whose rows decide which rows of this one appear
	Limited  bool      // a LIMIT may hide matching rows
	Limit    Operand   // how many rows it lets through, if Limited and known
	Newest   string    // the column that a descending ORDER BY sorts by first
}

// Join says Col equals a column of another table, whose filter is Other.
type Join struct {
	Col   string
	Other *TableRead
}

// Partner says that a row appears only with a row of another table whose column
// Their equals its Col. Other is nil for a subquery, CTE or view.
type Partner struct {
	Col   string
	Other *TableRead
	Their string
}

// TableWrite is one table changed by a statement.
type TableWrite struct {
	Table string
	Op    Op
	Old   map[string][]Operand // known values of the row before the change
	New   map[string][]Operand // known values after it
	Set   map[string]bool      // columns an UPDATE assigns

	// INSERT ... ON CONFLICT changes the row that is there, or inserts one, and
	// the log does not say which.
	Conflict bool
	Target   []string    // the conflict columns
	Else     *TableWrite // DO UPDATE; nil for DO NOTHING
}

// Op is the kind of a write.
type Op uint8

const (
	Insert Op = iota
	Update
	Delete
	Whole // TRUNCATE, COPY, DDL: treat as touching everything
)

// Stmt is what the analyser learned from one statement.
type Stmt struct {
	Kind       Kind
	Reads      []TableRead
	Writes     []TableWrite
	Pinned     string // why a Read must stay on the primary; empty if it may move
	Unstable   bool   // the result depends on the clock or on chance
	ReadOnly   bool   // BEGIN READ ONLY
	TempTables []string
}

//go:embed builtins.txt
var builtinText string

var builtins = func() map[string]byte {
	m := make(map[string]byte, 2800)
	for _, l := range strings.Split(strings.TrimSpace(builtinText), "\n") {
		name, vol, _ := strings.Cut(l, " ")
		m[name] = vol[0]
	}
	return m
}()

// volatile built-ins that a replica can run without harm.
var harmless = map[string]bool{
	"random": true, "random_normal": true, "clock_timestamp": true, "timeofday": true,
	"gen_random_uuid": true, "pg_sleep": true, "pg_sleep_for": true, "pg_sleep_until": true,
	"pg_relation_size": true, "pg_table_size": true, "pg_indexes_size": true,
	"pg_total_relation_size": true, "pg_database_size": true, "pg_partition_tree": true,
	"pg_partition_ancestors": true, "current_query": true,
}

var unstable = map[string]bool{
	"random": true, "random_normal": true, "clock_timestamp": true, "timeofday": true,
	"gen_random_uuid": true, "now": true, "statement_timestamp": true, "transaction_timestamp": true,
	"age": true, "pg_relation_size": true, "pg_table_size": true, "pg_indexes_size": true,
	"pg_total_relation_size": true, "pg_database_size": true, "pg_backend_pid": true,
	"inet_server_addr": true, "inet_server_port": true, "pg_postmaster_start_time": true,
}
