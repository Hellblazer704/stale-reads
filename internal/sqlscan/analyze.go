package sqlscan

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Schema answers questions that SQL text alone cannot. A nil Schema is allowed.
type Schema interface {
	// ViewTables returns the tables behind a view, or nil if name is no view.
	ViewTables(name string) []string
	// HasColumn reports whether a table has a column; known is false for a
	// table the schema does not hold.
	HasColumn(table, col string) (has, known bool)
	// FuncVolatility returns 'i', 's' or 'v', or 0 if the function is unknown.
	FuncVolatility(name string) byte
}

// Options adjusts the analysis.
type Options struct {
	Schema   Schema
	AllowFns map[string]bool // functions the user vouches for
}

// Analyze parses sql, which may hold several statements.
func Analyze(sql string, opt Options) ([]Stmt, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, err
	}
	out := make([]Stmt, 0, len(tree.Stmts))
	for _, raw := range tree.Stmts {
		a := &analysis{opt: opt}
		a.top(raw.Stmt)
		for _, r := range a.reads {
			a.st.Reads = append(a.st.Reads, *r)
		}
		out = append(out, a.st)
	}
	return out, nil
}

type analysis struct {
	opt   Options
	st    Stmt
	reads []*TableRead // copied to st at the end, since outer queries refine inner ones
}

type source struct {
	name string     // alias, or the table's own name
	read *TableRead // nil for subqueries, CTEs, functions and views

	inner []*TableRead      // the tables of a subquery
	out   map[string]colref // which of their columns it returns unchanged
}

type edge struct{ from, to colref }
type colref struct {
	r   *TableRead
	col string
}

type scope struct {
	parent  *scope
	ctes    map[string]bool
	sources []source
	edges   []edge
	limited bool // this query or one around it has a LIMIT
}

// inexact notes that more than its equalities decides which rows are shown.
func (s source) inexact() {
	if s.read != nil {
		s.read.Exact = false
	}
	for _, r := range s.inner {
		r.Exact = false
	}
}

func (s *scope) isCTE(name string) bool {
	for ; s != nil; s = s.parent {
		if s.ctes[name] {
			return true
		}
	}
	return false
}

func tableName(r *pg.RangeVar) string {
	if r.Schemaname == "" || r.Schemaname == "public" {
		return r.Relname
	}
	return r.Schemaname + "." + r.Relname
}

func (a *analysis) pin(why string, args ...any) {
	if a.st.Pinned == "" {
		a.st.Pinned = fmt.Sprintf(why, args...)
	}
}

func (a *analysis) write(w TableWrite) {
	a.st.Kind = Write
	a.st.Writes = append(a.st.Writes, w)
}

func (a *analysis) top(n *pg.Node) {
	switch {
	case n.GetSelectStmt() != nil:
		a.st.Kind = Read
		a.selectStmt(n.GetSelectStmt(), nil)
	case n.GetInsertStmt() != nil:
		a.insert(n.GetInsertStmt(), nil)
	case n.GetUpdateStmt() != nil:
		a.update(n.GetUpdateStmt(), nil)
	case n.GetDeleteStmt() != nil:
		a.delete(n.GetDeleteStmt(), nil)
	case n.GetMergeStmt() != nil:
		a.write(TableWrite{Table: tableName(n.GetMergeStmt().Relation), Op: Whole})
	case n.GetTransactionStmt() != nil:
		t := n.GetTransactionStmt()
		switch t.Kind {
		case pg.TransactionStmtKind_TRANS_STMT_BEGIN, pg.TransactionStmtKind_TRANS_STMT_START:
			a.st.Kind = Begin
			for _, o := range t.Options {
				d := o.GetDefElem()
				if d.GetDefname() == "transaction_read_only" && d.GetArg().GetAConst().GetIval().GetIval() == 1 {
					a.st.ReadOnly = true
				}
			}
		case pg.TransactionStmtKind_TRANS_STMT_COMMIT, pg.TransactionStmtKind_TRANS_STMT_COMMIT_PREPARED,
			pg.TransactionStmtKind_TRANS_STMT_PREPARE:
			a.st.Kind = Commit
		case pg.TransactionStmtKind_TRANS_STMT_ROLLBACK, pg.TransactionStmtKind_TRANS_STMT_ROLLBACK_PREPARED:
			a.st.Kind = Rollback
		default:
			a.st.Kind = Savepoint
		}
	case n.GetTruncateStmt() != nil:
		for _, r := range n.GetTruncateStmt().Relations {
			a.write(TableWrite{Table: tableName(r.GetRangeVar()), Op: Whole})
		}
	case n.GetCopyStmt() != nil:
		if c := n.GetCopyStmt(); c.IsFrom && c.Relation != nil {
			a.write(TableWrite{Table: tableName(c.Relation), Op: Whole})
		}
	case n.GetCreateStmt() != nil:
		r := n.GetCreateStmt().Relation
		if r.Relpersistence == "t" {
			a.st.TempTables = append(a.st.TempTables, tableName(r))
			return
		}
		a.write(TableWrite{Table: tableName(r), Op: Whole})
	case n.GetCreateTableAsStmt() != nil:
		r := n.GetCreateTableAsStmt().Into.Rel
		if r.Relpersistence == "t" {
			a.st.TempTables = append(a.st.TempTables, tableName(r))
			return
		}
		a.write(TableWrite{Table: tableName(r), Op: Whole})
	case n.GetRefreshMatViewStmt() != nil:
		a.write(TableWrite{Table: tableName(n.GetRefreshMatViewStmt().Relation), Op: Whole})
	case n.GetAlterTableStmt() != nil:
		a.write(TableWrite{Table: tableName(n.GetAlterTableStmt().Relation), Op: Whole})
	case n.GetDropStmt() != nil:
		if n.GetDropStmt().RemoveType == pg.ObjectType_OBJECT_TABLE {
			for _, o := range n.GetDropStmt().Objects {
				parts := strs(o.GetList().GetItems())
				if len(parts) == 0 {
					continue
				}
				r := &pg.RangeVar{Relname: parts[len(parts)-1]}
				if len(parts) > 1 {
					r.Schemaname = parts[len(parts)-2]
				}
				a.write(TableWrite{Table: tableName(r), Op: Whole})
			}
		}
	case n.GetCallStmt() != nil, n.GetDoStmt() != nil:
		a.st.Kind = Opaque
	}
}

func strs(ns []*pg.Node) []string {
	var out []string
	for _, n := range ns {
		if s := n.GetString_(); s != nil {
			out = append(out, s.Sval)
		}
	}
	return out
}

func (a *analysis) with(w *pg.WithClause, s *scope) {
	if w == nil {
		return
	}
	s.ctes = map[string]bool{}
	if w.Recursive {
		for _, c := range w.Ctes {
			s.ctes[c.GetCommonTableExpr().GetCtename()] = true
		}
	}
	for _, c := range w.Ctes {
		cte := c.GetCommonTableExpr()
		a.query(cte.Ctequery, s)
		s.ctes[cte.Ctename] = true
	}
}

// query analyses a statement nested in another one.
func (a *analysis) query(n *pg.Node, s *scope) {
	switch {
	case n.GetSelectStmt() != nil:
		a.nested(n.GetSelectStmt(), s)
	case n.GetInsertStmt() != nil:
		a.insert(n.GetInsertStmt(), s)
	case n.GetUpdateStmt() != nil:
		a.update(n.GetUpdateStmt(), s)
	case n.GetDeleteStmt() != nil:
		a.delete(n.GetDeleteStmt(), s)
	case n.GetMergeStmt() != nil:
		a.write(TableWrite{Table: tableName(n.GetMergeStmt().Relation), Op: Whole})
	}
}

// nested analyses a CTE or a subquery in an expression. What the query around it
// does with the rows is not followed.
func (a *analysis) nested(q *pg.SelectStmt, s *scope) {
	start := len(a.reads)
	a.selectStmt(q, s)
	for _, r := range a.reads[start:] {
		r.Exact = false
	}
}

// selectStmt returns the columns that a filter on the result may be applied to
// just as well inside, by output name.
func (a *analysis) selectStmt(q *pg.SelectStmt, parent *scope) map[string]colref {
	limit := q.LimitCount != nil || q.LimitOffset != nil
	s := &scope{parent: parent, limited: limit || parent != nil && parent.limited}
	a.with(q.WithClause, s)
	if q.Larg != nil {
		a.selectStmt(q.Larg, s)
		a.selectStmt(q.Rarg, s)
		// ORDER BY and LIMIT of a set operation can only name output columns.
		return nil
	}
	if q.IntoClause != nil {
		a.write(TableWrite{Table: tableName(q.IntoClause.Rel), Op: Whole})
	}
	if len(q.LockingClause) > 0 {
		a.pin("takes row locks")
	}
	for _, f := range q.FromClause {
		left := s.sources[:len(s.sources):len(s.sources)]
		restrict(left, a.from(f, s))
	}
	a.conjuncts(q.WhereClause, s, nil)
	if s.limited && !(len(q.GroupClause) == 0 && aggregates(q.TargetList)) {
		a.limit(q, s)
	}
	for _, group := range [][]*pg.Node{q.TargetList, q.GroupClause, q.SortClause, q.DistinctClause, q.WindowClause} {
		for _, n := range group {
			a.expr(n, s)
		}
	}
	for _, v := range q.ValuesLists {
		a.expr(v, s)
	}
	for _, n := range []*pg.Node{q.HavingClause, q.LimitCount, q.LimitOffset} {
		a.expr(n, s)
	}
	a.finish(s)
	if limit || len(q.GroupClause) > 0 || q.HavingClause != nil || len(q.DistinctClause) > 0 {
		return nil
	}
	out := map[string]colref{}
	for _, t := range q.TargetList {
		rt := t.GetResTarget()
		if calls(rt.ProtoReflect()) { // maybe an aggregate or a window function, which see all rows
			return nil
		}
		if c := a.column(rt.Val, s); c.r != nil && rt.Val.GetColumnRef() != nil {
			name := rt.Name
			if name == "" {
				name = c.col
			}
			out[name] = c
		}
	}
	return out
}

func calls(m protoreflect.Message) bool {
	if _, ok := m.Interface().(*pg.FuncCall); ok {
		return true
	}
	found := false
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() == protoreflect.MessageKind {
			if fd.IsList() {
				for i := 0; i < v.List().Len() && !found; i++ {
					found = calls(v.List().Get(i).Message())
				}
			} else {
				found = calls(v.Message())
			}
		}
		return !found
	})
	return found
}

// limit marks the tables of a query that shows only some of its matching rows.
func (a *analysis) limit(q *pg.SelectStmt, s *scope) {
	n, known := Operand{}, false
	if q.LimitCount != nil && len(q.GroupClause) == 0 {
		n, known = operand(q.LimitCount)
	}
	for _, src := range s.sources {
		if src.read != nil {
			src.read.Limited = true
			if known {
				src.read.Limit = n
			}
		}
	}
	for _, o := range q.SortClause {
		by := o.GetSortBy()
		what := by.GetNode()
		if name := strs(what.GetColumnRef().GetFields()); len(name) == 1 { // an output name comes first
			for _, t := range q.TargetList {
				if t.GetResTarget().Name == name[0] {
					what = t.GetResTarget().Val
				}
			}
		}
		c := a.column(what, s)
		if c.r == nil {
			continue // a constant or an expression, such as CASE WHEN x IS NULL
		}
		if by.SortbyDir == pg.SortByDir_SORTBY_DESC {
			c.r.Newest = c.col
		}
		return
	}
}

// aggregates reports whether a select list without GROUP BY folds all rows into one.
func aggregates(list []*pg.Node) bool {
	for _, t := range list {
		n := t.GetResTarget().GetVal()
		for n.GetTypeCast() != nil {
			n = n.GetTypeCast().Arg
		}
		if f := n.GetFuncCall(); f != nil && f.Over == nil {
			if parts := strs(f.Funcname); f.AggStar || len(parts) > 0 && folds[parts[len(parts)-1]] {
				return true
			}
		}
		if n.GetCoalesceExpr() != nil && aggregates(wrap(n.GetCoalesceExpr().Args)) {
			return true
		}
	}
	return false
}

func wrap(ns []*pg.Node) []*pg.Node {
	out := make([]*pg.Node, len(ns))
	for i, n := range ns {
		out[i] = &pg.Node{Node: &pg.Node_ResTarget{ResTarget: &pg.ResTarget{Val: n}}}
	}
	return out
}

var folds = map[string]bool{"count": true, "sum": true, "min": true, "max": true, "avg": true, "array_agg": true, "string_agg": true,
	"json_agg": true, "jsonb_agg": true, "bool_or": true, "bool_and": true}

// restrict notes that rows of one side appear only if the other side has a match.
// What a subquery or view returns is not known, so no filter is the whole story.
func restrict(left, right []source) {
	for _, p := range [][2][]source{{left, right}, {right, left}} {
		for _, other := range p[1] {
			if other.read != nil {
				continue
			}
			for _, src := range p[0] {
				src.inexact()
			}
		}
	}
}

// finish spreads equalities along joins: a.id = 5 and b.a_id = a.id give
// b.a_id = 5. Then it publishes the reads of the scope.
func (a *analysis) finish(s *scope) {
	for changed := true; changed; {
		changed = false
		for _, e := range s.edges {
			v, ok := e.from.r.Eq[e.from.col]
			if !ok {
				continue
			}
			if _, have := e.to.r.Eq[e.to.col]; !have {
				e.to.r.Eq[e.to.col] = v
				changed = true
			}
		}
	}
	for _, e := range s.edges {
		e.to.r.Partners = append(e.to.r.Partners, Partner{e.to.col, e.from.r, e.from.col})
		if _, have := e.to.r.Eq[e.to.col]; !have {
			e.to.r.Joins = append(e.to.r.Joins, Join{e.to.col, e.from.r})
			if len(e.to.r.Eq) == 0 { // only the join says which rows matter
				e.to.r.Exact = false
			}
		}
	}
	for _, src := range s.sources {
		if src.read != nil {
			a.reads = append(a.reads, src.read)
		}
	}
}

func newRead(table string) *TableRead {
	return &TableRead{Table: table, Eq: map[string][]Operand{}, Cols: map[string]bool{}, Exact: true}
}

// from adds the sources of a FROM item to the scope and returns them.
func (a *analysis) from(n *pg.Node, s *scope) []source {
	start := len(s.sources)
	switch {
	case n.GetRangeVar() != nil:
		r := n.GetRangeVar()
		a.table(r, s)
	case n.GetJoinExpr() != nil:
		j := n.GetJoinExpr()
		left := a.from(j.Larg, s)
		right := a.from(j.Rarg, s)
		var target []source // whose rows the ON clause may filter
		switch j.Jointype {
		case pg.JoinType_JOIN_INNER:
			target = nil // both
			restrict(left, right)
		case pg.JoinType_JOIN_LEFT:
			target = right
		case pg.JoinType_JOIN_RIGHT:
			target = left
		default:
			target = []source{}
		}
		if len(j.UsingClause) > 0 {
			for _, col := range strs(j.UsingClause) {
				a.using(col, left, right, s, target)
			}
		}
		if j.IsNatural {
			for _, src := range append(append([]source{}, left...), right...) {
				if src.read != nil {
					src.read.All, src.read.Exact = true, false
				}
			}
		}
		a.conjuncts(j.Quals, s, &joinSide{target: target, all: j.Jointype == pg.JoinType_JOIN_INNER})
		if j.Jointype != pg.JoinType_JOIN_INNER {
			for _, src := range append(append([]source{}, left...), right...) {
				if len(s.sources) > 1 && !(src.read != nil && inSources(left, src.read)) {
					src.inexact()
				}
			}
		}
	case n.GetRangeSubselect() != nil:
		r := n.GetRangeSubselect()
		start := len(a.reads)
		out := a.selectStmt(r.Subquery.GetSelectStmt(), s)
		s.sources = append(s.sources, source{name: r.GetAlias().GetAliasname(), inner: a.reads[start:len(a.reads):len(a.reads)], out: out})
	case n.GetRangeFunction() != nil:
		r := n.GetRangeFunction()
		for _, f := range r.Functions {
			a.expr(f, s)
		}
		s.sources = append(s.sources, source{name: r.GetAlias().GetAliasname()})
	case n.GetRangeTableSample() != nil:
		a.st.Unstable = true
		return a.from(n.GetRangeTableSample().Relation, s)
	case n != nil:
		a.expr(n, s)
		s.sources = append(s.sources, source{})
	}
	return s.sources[start:len(s.sources):len(s.sources)]
}

func inSources(list []source, r *TableRead) bool {
	for _, s := range list {
		if s.read == r {
			return true
		}
	}
	return false
}

func (a *analysis) table(r *pg.RangeVar, s *scope) *TableRead {
	name := tableName(r)
	alias := r.GetAlias().GetAliasname()
	if alias == "" {
		alias = r.Relname
	}
	if r.Schemaname == "" && s.isCTE(r.Relname) {
		s.sources = append(s.sources, source{name: alias})
		return nil
	}
	if a.opt.Schema != nil {
		if base := a.opt.Schema.ViewTables(name); base != nil {
			for _, b := range base {
				a.reads = append(a.reads, &TableRead{Table: b, All: true})
			}
			s.sources = append(s.sources, source{name: alias})
			return nil
		}
	}
	read := newRead(name)
	s.sources = append(s.sources, source{name: alias, read: read})
	return read
}

func (a *analysis) using(col string, left, right []source, s *scope, target []source) {
	for _, l := range left {
		for _, r := range right {
			for _, x := range []source{l, r} {
				if x.read != nil {
					x.read.Cols[col] = true
				}
			}
			// With one table on each side the column's owner is certain.
			if len(left) == 1 && len(right) == 1 && l.read != nil && r.read != nil {
				a.link(colref{l.read, col}, colref{r.read, col}, s, &joinSide{target: target, all: target == nil})
			}
		}
	}
}

type joinSide struct {
	target []source
	all    bool
}

func (j *joinSide) filters(r *TableRead) bool {
	if j == nil || j.all || inSources(j.target, r) {
		return true
	}
	for _, s := range j.target {
		if slices.Contains(s.inner, r) {
			return true
		}
	}
	return false
}

func (a *analysis) link(x, y colref, s *scope, side *joinSide) {
	if side.filters(y.r) {
		s.edges = append(s.edges, edge{x, y})
	}
	if side.filters(x.r) {
		s.edges = append(s.edges, edge{y, x})
	}
}

// conjuncts records the equality filters of an AND list and walks the rest.
func (a *analysis) conjuncts(n *pg.Node, s *scope, side *joinSide) {
	if n == nil {
		return
	}
	if b := n.GetBoolExpr(); b != nil && b.Boolop == pg.BoolExprType_AND_EXPR {
		for _, arg := range b.Args {
			a.conjuncts(arg, s, side)
		}
		return
	}
	a.expr(n, s)
	if e := n.GetAExpr(); e != nil && len(e.Name) == 1 && e.Name[0].GetString_().GetSval() == "=" {
		l, r := e.Lexpr, e.Rexpr
		switch e.Kind {
		case pg.A_Expr_Kind_AEXPR_OP:
			lc, rc := a.column(l, s), a.column(r, s)
			if lc.r != nil && rc.r != nil {
				a.link(lc, rc, s, side)
				return
			}
			if lc.r == nil {
				lc, r = rc, l
			}
			if lc.r != nil && side.filters(lc.r) && a.fromSubquery(r, s) {
				lc.r.Partners = append(lc.r.Partners, Partner{Col: lc.col})
			}
			if v, ok := operand(r); ok && lc.r != nil && side.filters(lc.r) {
				a.eq(lc, []Operand{v})
				return
			}
		case pg.A_Expr_Kind_AEXPR_OP_ANY:
			if lc := a.column(l, s); lc.r != nil && side.filters(lc.r) {
				if v, ok := operand(r); ok {
					v.Array = true
					a.eq(lc, []Operand{v})
					return
				}
				if arr := r.GetAArrayExpr(); arr != nil {
					if vs, ok := operands(arr.Elements); ok {
						a.eq(lc, vs)
						return
					}
				}
			}
		case pg.A_Expr_Kind_AEXPR_IN:
			if lc := a.column(l, s); lc.r != nil && side.filters(lc.r) {
				if vs, ok := operands(r.GetList().GetItems()); ok {
					a.eq(lc, vs)
					return
				}
			}
		}
	}
	// Any other filter: the tables it could concern are no longer pinned down
	// by equalities alone.
	for _, src := range s.sources {
		src.inexact()
	}
}

// fromSubquery reports whether n is a column of a subquery, CTE or view of this scope.
func (a *analysis) fromSubquery(n *pg.Node, s *scope) bool {
	parts := strs(n.GetColumnRef().GetFields())
	if len(parts) != 2 {
		return false
	}
	for _, src := range s.sources {
		if src.name == parts[0] {
			return src.read == nil
		}
	}
	return false
}

func (a *analysis) eq(c colref, v []Operand) {
	if _, dup := c.r.Eq[c.col]; dup {
		c.r.Exact = false
		return
	}
	c.r.Eq[c.col] = v
}

func operands(ns []*pg.Node) ([]Operand, bool) {
	out := make([]Operand, 0, len(ns))
	for _, n := range ns {
		v, ok := operand(n)
		if !ok {
			return nil, false
		}
		out = append(out, v)
	}
	return out, len(out) > 0
}

func operand(n *pg.Node) (Operand, bool) {
	for n.GetTypeCast() != nil {
		n = n.GetTypeCast().Arg
	}
	if p := n.GetParamRef(); p != nil {
		return Operand{Param: int(p.Number)}, true
	}
	c := n.GetAConst()
	if c == nil || c.Isnull {
		return Operand{}, false
	}
	switch {
	case c.GetIval() != nil:
		return Operand{Text: strconv.Itoa(int(c.GetIval().Ival))}, true
	case c.GetFval() != nil:
		return Operand{Text: c.GetFval().Fval}, true
	case c.GetSval() != nil:
		return Operand{Text: c.GetSval().Sval}, true
	case c.GetBoolval() != nil:
		return Operand{Text: strconv.FormatBool(c.GetBoolval().Boolval)}, true
	}
	return Operand{}, false
}

// column resolves a column reference to one table of this scope, or to nothing
// when that is not certain.
func (a *analysis) column(n *pg.Node, s *scope) colref {
	for n.GetTypeCast() != nil {
		n = n.GetTypeCast().Arg
	}
	c := n.GetColumnRef()
	if c == nil {
		return colref{}
	}
	parts := strs(c.Fields)
	if len(parts) != len(c.Fields) || len(parts) == 0 {
		return colref{}
	}
	col := parts[len(parts)-1]
	if len(parts) > 1 {
		q := parts[len(parts)-2]
		for _, src := range s.sources {
			if src.name == q {
				if src.read == nil {
					return src.out[col]
				}
				return colref{src.read, col}
			}
		}
		return colref{}
	}
	if len(s.sources) == 1 {
		return colref{s.sources[0].read, col}
	}
	if a.opt.Schema == nil {
		return colref{}
	}
	var found *TableRead
	for _, src := range s.sources {
		if src.read == nil {
			return colref{}
		}
		has, known := a.opt.Schema.HasColumn(src.read.Table, col)
		if !known {
			return colref{}
		}
		if has {
			if found != nil {
				return colref{}
			}
			found = src.read
		}
	}
	return colref{found, col}
}

// touch marks the columns that a reference may look at.
func (a *analysis) touch(c *pg.ColumnRef, s *scope) {
	last := c.Fields[len(c.Fields)-1]
	names := strs(c.Fields)
	star := last.GetAStar() != nil
	for ; s != nil; s = s.parent {
		for _, src := range s.sources {
			if src.read == nil {
				continue
			}
			switch {
			case star && len(names) == 0, star && names[len(names)-1] == src.name:
				src.read.All = true
			case star:
			case len(names) == 1:
				if names[0] == src.name { // the whole row as a value
					src.read.All = true
				}
				if a.opt.Schema != nil {
					if has, known := a.opt.Schema.HasColumn(src.read.Table, names[0]); known && !has {
						continue
					}
				}
				src.read.Cols[names[0]] = true
			case names[len(names)-2] == src.name:
				src.read.Cols[names[len(names)-1]] = true
			case names[0] == src.name: // alias.composite.field
				src.read.Cols[names[1]] = true
			}
		}
	}
}

// expr walks an expression, recording columns, functions and subqueries.
func (a *analysis) expr(n *pg.Node, s *scope) {
	if n == nil {
		return
	}
	a.walk(n.ProtoReflect(), s)
}

func (a *analysis) walk(m protoreflect.Message, s *scope) {
	switch v := m.Interface().(type) {
	case *pg.ColumnRef:
		if len(v.Fields) > 0 {
			a.touch(v, s)
		}
		return
	case *pg.SelectStmt:
		a.nested(v, s)
		return
	case *pg.FuncCall:
		a.function(v)
	case *pg.SQLValueFunction:
		switch v.Op {
		case pg.SQLValueFunctionOp_SVFOP_CURRENT_ROLE, pg.SQLValueFunctionOp_SVFOP_CURRENT_USER,
			pg.SQLValueFunctionOp_SVFOP_USER, pg.SQLValueFunctionOp_SVFOP_SESSION_USER,
			pg.SQLValueFunctionOp_SVFOP_CURRENT_CATALOG, pg.SQLValueFunctionOp_SVFOP_CURRENT_SCHEMA:
		default:
			a.st.Unstable = true
		}
	case *pg.A_Const, *pg.ParamRef, *pg.TypeName:
		return
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		if fd.Kind() != protoreflect.MessageKind {
			return true
		}
		if fd.IsList() {
			for i := 0; i < v.List().Len(); i++ {
				a.walk(v.List().Get(i).Message(), s)
			}
		} else {
			a.walk(v.Message(), s)
		}
		return true
	})
}

func (a *analysis) function(f *pg.FuncCall) {
	parts := strs(f.Funcname)
	if len(parts) == 0 {
		return
	}
	name := parts[len(parts)-1]
	if a.opt.AllowFns[name] {
		return
	}
	if len(parts) == 1 || parts[0] == "pg_catalog" {
		if unstable[name] {
			a.st.Unstable = true
		}
		if vol, ok := builtins[name]; ok {
			if vol == 'v' && !harmless[name] {
				a.pin("calls %s", name)
			}
			return
		}
		switch name { // grammar-level functions
		case "coalesce", "greatest", "least", "grouping":
			return
		}
	}
	if a.opt.Schema != nil && a.opt.Schema.FuncVolatility(strings.Join(parts, ".")) == 'i' {
		return
	}
	a.pin("calls user function %s, which may write or read tables the text does not show", name)
}

func (a *analysis) insert(q *pg.InsertStmt, parent *scope) {
	s := &scope{parent: parent}
	a.with(q.WithClause, s)
	w := TableWrite{Table: tableName(q.Relation), Op: Insert, New: map[string][]Operand{}}
	var cols []string
	for _, c := range q.Cols {
		cols = append(cols, c.GetResTarget().GetName())
	}
	if sel := q.SelectStmt.GetSelectStmt(); sel != nil && len(sel.ValuesLists) > 0 {
		bad := map[string]bool{}
		for _, row := range sel.ValuesLists {
			for i, item := range row.GetList().GetItems() {
				if i >= len(cols) {
					break
				}
				if v, ok := operand(item); ok {
					w.New[cols[i]] = append(w.New[cols[i]], v)
				} else {
					bad[cols[i]] = true
				}
				a.expr(item, s)
			}
		}
		for c := range bad {
			delete(w.New, c)
		}
	} else if sel != nil {
		// INSERT ... SELECT $1, $2 WHERE ... gives the same constants to every row.
		if sel.Larg == nil && len(sel.TargetList) == len(cols) {
			for i, t := range sel.TargetList {
				if v, ok := operand(t.GetResTarget().GetVal()); ok {
					w.New[cols[i]] = []Operand{v}
				}
			}
		}
		a.selectStmt(sel, s)
	}
	if oc := q.OnConflictClause; oc != nil {
		w.Conflict = true
		for _, e := range oc.Infer.GetIndexElems() {
			if c := e.GetIndexElem().GetName(); c != "" { // else an expression
				w.Target = append(w.Target, c)
			}
		}
		if oc.Action == pg.OnConflictAction_ONCONFLICT_UPDATE {
			up := &TableWrite{Table: w.Table, Op: Update, Old: map[string][]Operand{}, New: map[string][]Operand{}, Set: map[string]bool{}}
			for _, c := range w.Target {
				if v, ok := w.New[c]; ok {
					up.Old[c] = v
				}
			}
			for _, t := range oc.TargetList {
				rt := t.GetResTarget()
				up.Set[rt.Name] = true
				if v, ok := operand(rt.Val); ok && len(rt.Indirection) == 0 {
					up.New[rt.Name] = []Operand{v}
				} else if f := strs(rt.Val.GetColumnRef().GetFields()); len(f) == 2 && f[0] == "excluded" {
					if v, ok := w.New[f[1]]; ok {
						up.New[rt.Name] = v
					}
				}
				a.expr(rt.Val, s)
			}
			a.expr(oc.WhereClause, s)
			w.Else = up
		}
	}
	a.write(w)
}

func (a *analysis) update(q *pg.UpdateStmt, parent *scope) {
	s := &scope{parent: parent}
	a.with(q.WithClause, s)
	target := a.table(q.Relation, s)
	for _, f := range q.FromClause {
		a.from(f, s)
	}
	a.conjuncts(q.WhereClause, s, nil)
	w := TableWrite{Table: tableName(q.Relation), Op: Update, New: map[string][]Operand{}, Set: map[string]bool{}}
	for _, t := range q.TargetList {
		rt := t.GetResTarget()
		w.Set[rt.Name] = true
		if v, ok := operand(rt.Val); ok && len(rt.Indirection) == 0 {
			w.New[rt.Name] = []Operand{v}
		}
		a.expr(rt.Val, s)
	}
	a.finish(s)
	if target != nil {
		w.Old = target.Eq
	}
	a.write(w)
}

func (a *analysis) delete(q *pg.DeleteStmt, parent *scope) {
	s := &scope{parent: parent}
	a.with(q.WithClause, s)
	target := a.table(q.Relation, s)
	for _, f := range q.UsingClause {
		a.from(f, s)
	}
	a.conjuncts(q.WhereClause, s, nil)
	a.finish(s)
	w := TableWrite{Table: tableName(q.Relation), Op: Delete}
	if target != nil {
		w.Old = target.Eq
	}
	a.write(w)
}
