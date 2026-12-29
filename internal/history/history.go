// Package history turns log entries into committed writes and routable reads.
package history

import (
	"fmt"
	"hash/maphash"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/Hellblazer704/stale-reads/internal/catalog"
	"github.com/Hellblazer704/stale-reads/internal/pglog"
	"github.com/Hellblazer704/stale-reads/internal/sqlscan"
)

// Unknown marks a read or write whose user the log does not reveal.
const Unknown = int32(-1)

// Cond says a column holds one of a few values, kept as salted hashes.
type Cond struct {
	Col  int32
	Vals []uint64
	Key  bool    // the column identifies a row on its own
	Num  int64   // the value as a number, for keys numbered by a sequence
	Odds float64 // share of the table's rows one such condition picks; 1 if unknown
}

// Ref is one table use of a read.
type Ref struct {
	Table      int32
	Conds      []Cond
	Cols       map[int32]bool
	All        bool
	Exact      bool
	FirstSeen  int64   // when the log first showed this unique key; 0 if not applicable
	Serial     bool    // FirstSeen comes from a sequence, so an unseen key means a new row
	JoinOdds   float64 // share of the rows that joins to other tables pick; 1 if unknown
	Limited    bool    // a LIMIT may hide a matching row
	Limit      float64 // how many rows it returns at most; 0 if unknown
	Shown      float64 // if so, the share of the matching rows it lets through; 1 if unknown
	Newest     int32   // the column it sorts by, last first; 0 if none
	NeedsChild bool    // shown only once another table has a row that refers to it
	joins      []join
}

// Read is a query that ran outside any writing transaction, or was pinned.
type Read struct {
	T, Dur   int64 // start time and cost, microseconds
	Query    int32
	User     int32
	Session  int32
	Order    int32 // position in the log, which is exact within a session
	Seq      int32 // position among the session's successful statements
	Key      uint64
	Refs     []Ref
	Pinned   int32 // index into Pins; 0 means free to move
	Unstable bool
	InTxn    bool
}

// Write is one table change, stamped with its commit time.
type Write struct {
	T              int64
	Table          int32
	User           int32
	Query          int32
	Session, Order int32
	Op             sqlscan.Op
	Set            map[int32]bool // columns an UPDATE assigned; nil means all
	Conds          []Cond         // values known for the row, before or after
	Newer          float64        // rows created after the one an UPDATE changes, by then; -1 if unknown

	// INSERT ... ON CONFLICT: the row was inserted, or was there already.
	Conflict bool
	Existed  bool   // an earlier INSERT in the log had the same key
	Else     *Write // what DO UPDATE changed if it was there; nil for DO NOTHING
	target   uint64 // hash of the conflict key; 0 if unknown

	assigned map[int32]uint64 // exact new values of an UPDATE
}

// Query is a group of statements that differ only in literals.
type Query struct {
	Fingerprint string
	SQL         string
	Tables      []string
}

// History is the input of the replay.
type History struct {
	Reads           []Read
	Writes          []Write
	Queries         []Query
	Pins            []string
	Tables          []string
	Users           int
	Sessions        int
	Start, End      int64
	Busy            int64 // total statement time
	Statements      int
	Unparsed        int
	Opaque          int
	OpenTxns        int
	Unattributed    int
	GuessedTriggers bool
	PIDs            []int // by session
}

// Options controls Build.
type Options struct {
	Catalog   *catalog.Catalog
	AllowFns  map[string]bool
	Identity  string // none, session, app, tag:KEY or column:NAME
	SkipApps  map[string]bool
	Databases map[string]bool
}

type stmtInfo struct {
	stmts []sqlscan.Stmt
	query int32
	err   bool
}

type builder struct {
	opt      Options
	h        *History
	seed     maphash.Seed
	names    map[string]int32
	tables   map[string]int32
	users    map[string]int32
	pins     map[string]int32
	queries  map[string]int32
	info     map[string]*stmtInfo // by template
	exact    map[string]cached    // by raw text, for prepared statements
	sessions map[string]*session
	seen     map[seenKey]int64
	order    int32
	idMode   string
	idArg    string
	setIDs   map[*sqlscan.TableRead]map[int32]bool
	upIDs    map[*sqlscan.TableWrite]map[int32]bool
}

type cached struct {
	tmpl sqlscan.Template
	info *stmtInfo
}

type seenKey struct {
	table, col int32
	val        uint64
}

type session struct {
	id       int32
	inTxn    bool
	failed   bool
	readOnly bool
	user     int32
	reads    []int // of the open transaction
	writes   []Write
	setup    int64
	prevEnd  int64
	seq      int32
	temp     map[string]bool
}

// ParseIdentity checks an identity option.
func ParseIdentity(s string) (mode, arg string, err error) {
	mode, arg, _ = strings.Cut(s, ":")
	switch mode {
	case "", "none", "session", "app":
		if arg == "" {
			return mode, "", nil
		}
	case "tag", "column":
		if arg != "" {
			return mode, arg, nil
		}
	}
	return "", "", fmt.Errorf("unknown identity %q; use none, session, app, tag:KEY or column:NAME", s)
}

// Build assembles a history from time-ordered entries.
func Build(entries []pglog.Entry, opt Options) (*History, error) {
	mode, arg, err := ParseIdentity(opt.Identity)
	if err != nil {
		return nil, err
	}
	b := &builder{opt: opt, h: &History{Pins: []string{""}}, seed: maphash.MakeSeed(),
		names: map[string]int32{"": 0}, tables: map[string]int32{}, users: map[string]int32{}, pins: map[string]int32{},
		queries: map[string]int32{}, info: map[string]*stmtInfo{}, exact: map[string]cached{},
		sessions: map[string]*session{}, seen: map[seenKey]int64{}, idMode: mode, idArg: arg,
		setIDs: map[*sqlscan.TableRead]map[int32]bool{}, upIDs: map[*sqlscan.TableWrite]map[int32]bool{}}
	for i := range entries {
		e := &entries[i]
		if opt.SkipApps[e.App] || len(opt.Databases) > 0 && !opt.Databases[e.DB] {
			continue
		}
		if b.h.Start == 0 || e.T-e.Dur < b.h.Start {
			b.h.Start = e.T - e.Dur
		}
		b.h.End = max(b.h.End, e.T)
		b.entry(e)
	}
	for _, s := range b.sessions {
		if s.inTxn && (len(s.reads) > 0 || len(s.writes) > 0) {
			b.h.OpenTxns++
			b.finishTxn(s, false, 0)
		}
	}
	h := b.h
	h.Users, h.Sessions = len(b.users), len(b.sessions)
	if mode == "" || mode == "none" {
		h.Users = 0
	}
	sort.SliceStable(h.Writes, func(i, j int) bool { return h.Writes[i].T < h.Writes[j].T })
	b.dropNoOps()
	sort.SliceStable(h.Reads, func(i, j int) bool { return h.Reads[i].T < h.Reads[j].T })
	for i := range h.Reads {
		if h.Reads[i].User == Unknown {
			h.Unattributed++
		}
	}
	b.firstSeen()
	b.newer()
	b.observedOdds()
	return h, nil
}

func intern(m map[string]int32, s string) int32 {
	id, ok := m[s]
	if !ok {
		id = int32(len(m))
		m[s] = id
	}
	return id
}

func (b *builder) table(s string) int32 {
	id, ok := b.tables[s]
	if !ok {
		id = int32(len(b.tables))
		b.tables[s] = id
		b.h.Tables = append(b.h.Tables, s)
	}
	return id
}

func (b *builder) pin(why string) int32 {
	id, ok := b.pins[why]
	if !ok {
		id = int32(len(b.h.Pins))
		b.pins[why] = id
		b.h.Pins = append(b.h.Pins, why)
	}
	return id
}

func (b *builder) analyse(sql string, extended bool) (sqlscan.Template, *stmtInfo) {
	if extended {
		if c, ok := b.exact[sql]; ok {
			return c.tmpl, c.info
		}
	}
	t := sqlscan.MakeTemplate(sql)
	info, ok := b.info[t.SQL]
	if !ok {
		info = b.parse(t.SQL)
		b.info[t.SQL] = info
	}
	if info.err { // a literal the grammar insists on, such as INTERVAL '1 day'
		raw, ok := b.info[sql]
		if !ok {
			raw = b.parse(sql)
			if len(b.info) < 1_000_000 {
				b.info[sql] = raw
			}
		}
		info, t.Literals, t.First = raw, nil, 1<<30
	}
	if extended && len(b.exact) < 100_000 {
		b.exact[sql] = cached{t, info}
	}
	return t, info
}

func (b *builder) parse(sql string) *stmtInfo {
	opt := sqlscan.Options{AllowFns: b.opt.AllowFns}
	if b.opt.Catalog != nil {
		opt.Schema = b.opt.Catalog
	}
	stmts, err := sqlscan.Analyze(sql, opt)
	info := &stmtInfo{stmts: stmts, err: err != nil}
	if err != nil {
		info.query = b.query("unparsed", "(statements this tool could not parse)", nil)
		return info
	}
	fp, err := pgquery.Fingerprint(sql)
	if err != nil {
		fp = fmt.Sprintf("%016x", maphash.String(b.seed, sql))
	}
	set := map[string]bool{}
	for _, s := range stmts {
		for _, r := range s.Reads {
			set[r.Table] = true
		}
		for _, w := range s.Writes {
			set[w.Table] = true
		}
	}
	var tables []string
	for t := range set {
		tables = append(tables, t)
	}
	sort.Strings(tables)
	info.query = b.query(fp, sql, tables)
	return info
}

func (b *builder) query(fp, sql string, tables []string) int32 {
	id, ok := b.queries[fp]
	if !ok {
		id = int32(len(b.h.Queries))
		b.queries[fp] = id
		b.h.Queries = append(b.h.Queries, Query{fp, sql, tables})
	}
	return id
}

func (b *builder) session(e *pglog.Entry) *session {
	s := b.sessions[e.Session]
	if s == nil {
		s = &session{id: int32(len(b.sessions)), user: Unknown, temp: map[string]bool{}}
		b.sessions[e.Session] = s
		b.h.PIDs = append(b.h.PIDs, e.PID)
	}
	return s
}

func (b *builder) entry(e *pglog.Entry) {
	s := b.session(e)
	switch e.Phase {
	case pglog.Setup:
		s.setup += e.Dur
		b.h.Busy += e.Dur
		return
	case pglog.Failed:
		s.failed = s.inTxn
		s.setup = 0
		return
	case pglog.End:
		b.finishTxn(s, false, 0)
		return
	}
	b.h.Statements++
	b.order++
	b.h.Busy += e.Dur
	s.seq++
	sql, params := e.SQL, pglog.Params(e.Detail)
	if e.Prep != "" {
		sql, params = b.sqlExecute(e)
	}
	t, info := b.analyse(sql, params != nil)
	start := e.T - e.Dur
	// Log times are rounded to a millisecond, so one session's statements can
	// seem to overlap. They cannot, in fact.
	start = max(start, s.prevEnd)
	s.prevEnd = max(e.T, start)
	cost := e.Dur + s.setup
	s.setup = 0
	bind := func(op sqlscan.Operand) (string, bool) {
		if op.Param == 0 {
			return op.Text, true
		}
		if op.Param >= t.First {
			if i := op.Param - t.First; i < len(t.Literals) {
				return t.Literals[i], true
			}
			return "", false
		}
		v, ok := params[op.Param]
		return v, ok
	}
	if info.err {
		b.h.Unparsed++
		b.h.Reads = append(b.h.Reads, Read{T: start, Dur: cost, Query: info.query, User: Unknown, Session: s.id, Order: b.order, Seq: s.seq,
			Pinned: b.pin("could not be parsed")})
		return
	}
	user := b.identify(e, s, t.Comments, info.stmts, bind)
	if user != Unknown {
		s.user = user
	}
	multi := len(info.stmts) > 1
	for i := range info.stmts {
		st := &info.stmts[i]
		c := cost
		if i > 0 {
			c = 0
		}
		b.stmt(st, s, info.query, user, start, s.prevEnd, c, bind, multi)
	}
	if multi && !s.inTxn {
		b.finishTxn(s, !s.failed, s.prevEnd)
	}
}

func (b *builder) stmt(st *sqlscan.Stmt, s *session, query, user int32, start, end, cost int64, bind binder, multi bool) {
	for _, t := range st.TempTables {
		s.temp[t] = true
	}
	switch st.Kind {
	case sqlscan.Begin:
		if !s.inTxn {
			s.inTxn, s.failed, s.readOnly, s.user = true, false, st.ReadOnly, user
		}
	case sqlscan.Commit:
		b.finishTxn(s, !s.failed, end)
	case sqlscan.Rollback:
		b.finishTxn(s, false, end)
	case sqlscan.Savepoint:
		s.failed = false // ROLLBACK TO revives a transaction; its writes are kept, which errs on the safe side
	case sqlscan.Opaque:
		b.h.Opaque++
	case sqlscan.Read:
		r := Read{T: start, Dur: cost, Query: query, User: user, Session: s.id, Order: b.order, Seq: s.seq, Unstable: st.Unstable, InTxn: s.inTxn}
		if st.Pinned != "" {
			r.Pinned = b.pin(st.Pinned)
		}
		r.Key = maphash.Comparable(b.seed, uint64(query))
		for i := range st.Reads {
			tr := &st.Reads[i]
			if s.temp[tr.Table] {
				r.Pinned = b.pin("reads a temporary table")
			}
			r.Refs = append(r.Refs, b.ref(tr, bind))
		}
		for i := range r.Refs {
			for _, c := range r.Refs[i].Conds {
				for _, v := range c.Vals {
					r.Key = maphash.Comparable(b.seed, [3]uint64{r.Key, uint64(c.Col), v})
				}
			}
		}
		b.h.Reads = append(b.h.Reads, r)
		if s.inTxn || multi {
			s.reads = append(s.reads, len(b.h.Reads)-1)
		}
	case sqlscan.Write:
		for i := range st.Writes {
			if !s.temp[st.Writes[i].Table] {
				b.write(&st.Writes[i], s, query, user, bind)
			}
		}
		if !s.inTxn && !multi {
			b.finishTxn(s, true, end)
		}
	}
}

type binder func(sqlscan.Operand) (string, bool)

// finishTxn publishes or drops the writes of a transaction and settles whether
// its reads could have moved.
func (b *builder) finishTxn(s *session, commit bool, t int64) {
	if len(s.writes) > 0 {
		p := b.pin("inside a transaction that writes")
		for _, i := range s.reads {
			b.h.Reads[i].Pinned = p
		}
	}
	for _, i := range s.reads {
		if b.h.Reads[i].User == Unknown {
			b.h.Reads[i].User = s.user
		}
	}
	if commit {
		for _, w := range s.writes {
			w.T, w.Session, w.Order = t, s.id, b.order
			if w.User == Unknown {
				w.User = s.user
			}
			b.h.Writes = append(b.h.Writes, w)
		}
	}
	s.inTxn, s.failed, s.reads, s.writes, s.user = false, false, s.reads[:0], s.writes[:0], Unknown
}

func (b *builder) identify(e *pglog.Entry, s *session, comments []string, stmts []sqlscan.Stmt, bind binder) int32 {
	switch b.idMode {
	case "", "none":
		return intern(b.users, "")
	case "session":
		return intern(b.users, e.Session)
	case "app":
		if e.App == "" {
			return Unknown
		}
		return intern(b.users, e.App)
	case "tag":
		for _, c := range comments {
			for _, m := range tagRE.FindAllStringSubmatch(c, -1) {
				if k, _ := url.QueryUnescape(m[1]); k == b.idArg {
					return intern(b.users, m[2])
				}
			}
		}
	case "column":
		for i := range stmts {
			for _, r := range stmts[i].Reads {
				if u := b.single(r.Eq[b.idArg], bind); u != Unknown {
					return u
				}
			}
			for _, w := range stmts[i].Writes {
				for _, m := range []map[string][]sqlscan.Operand{w.Old, w.New} {
					if u := b.single(m[b.idArg], bind); u != Unknown {
						return u
					}
				}
			}
		}
	}
	return Unknown
}

// sqlcommenter tags look like key='value', URL encoded.
var tagRE = regexp.MustCompile(`([\w%.-]+)='([^']*)'`)

func (b *builder) single(ops []sqlscan.Operand, bind binder) int32 {
	if len(ops) == 1 && !ops[0].Array {
		if v, ok := bind(ops[0]); ok {
			return intern(b.users, v)
		}
	}
	return Unknown
}

func (b *builder) unique(table, col string) bool {
	if b.opt.Catalog == nil {
		return col == "id" || col == "uuid"
	}
	for _, c := range b.opt.Catalog.Unique[table] {
		if c == col {
			return true
		}
	}
	return false
}

// hash returns the salted hashes of the values, or nil if any is not usable for
// telling rows apart.
func (b *builder) hash(ops []sqlscan.Operand, bind binder) []uint64 {
	out := make([]uint64, 0, len(ops))
	for _, op := range ops {
		v, ok := bind(op)
		if !ok {
			return nil
		}
		vals := []string{v}
		if op.Array {
			if vals, ok = parseArray(v); !ok {
				return nil
			}
		}
		for _, v := range vals {
			n, ok := normal(v)
			if !ok {
				return nil
			}
			out = append(out, maphash.String(b.seed, n))
		}
	}
	return out
}

func parseArray(s string) ([]string, bool) {
	if len(s) < 2 || s[0] != '{' || s[len(s)-1] != '}' || strings.ContainsAny(s, `\`) {
		return nil, false
	}
	parts := strings.Split(s[1:len(s)-1], ",")
	for i, p := range parts {
		parts[i] = strings.Trim(p, `"`)
	}
	return parts, true
}

var (
	dateRE    = regexp.MustCompile(`^\d{4}-\d\d-\d\d`)
	uuidRE    = regexp.MustCompile(`^\{?[0-9a-fA-F]{8}-?([0-9a-fA-F]{4}-?){3}[0-9a-fA-F]{12}\}?$`)
	floatRE   = regexp.MustCompile(`^[+-]?\d*\.?\d*[eE][+-]?\d+$`)
	decimalRE = regexp.MustCompile(`^[+-]?\d+(\.\d+)?$`)
)

// normal gives equal values equal text. It refuses values that PostgreSQL can
// print in several ways, because a false difference would hide a conflict.
func normal(v string) (string, bool) {
	switch v {
	case "t", "true", "TRUE":
		return "true", true
	case "f", "false", "FALSE":
		return "false", true
	}
	switch {
	case dateRE.MatchString(v) && !uuidRE.MatchString(v):
		return "", false
	case uuidRE.MatchString(v):
		return strings.ToLower(strings.NewReplacer("-", "", "{", "", "}", "").Replace(v)), true
	case decimalRE.MatchString(v):
		v = strings.TrimPrefix(v, "+")
		if strings.Contains(v, ".") {
			v = strings.TrimRight(strings.TrimRight(v, "0"), ".")
		}
		return v, true
	case floatRE.MatchString(v), v == pglog.Null:
		return "", false
	}
	return strings.ToLower(v), true // case may not matter to a citext column
}

func (b *builder) cols(m map[string]bool) map[int32]bool {
	out := make(map[int32]bool, len(m))
	for c := range m {
		out[intern(b.names, c)] = true
	}
	return out
}

func (b *builder) ref(tr *sqlscan.TableRead, bind binder) Ref {
	cols, ok := b.setIDs[tr]
	if !ok {
		cols = b.cols(tr.Cols)
		b.setIDs[tr] = cols
	}
	r := Ref{Table: b.table(tr.Table), Cols: cols, All: tr.All, Exact: tr.Exact, JoinOdds: 1, joins: b.joins(tr),
		Limited: tr.Limited, Shown: 1, Newest: intern(b.names, tr.Newest)}
	for _, p := range tr.Partners {
		if p.Other != nil && b.unique(p.Other.Table, p.Their) {
			if !p.Other.Exact || len(p.Other.Eq) > 1 {
				r.Exact = false // the row it refers to may be filtered out
			}
			continue
		}
		r.Exact = false // a row without such a partner is not shown
		if b.unique(tr.Table, p.Col) {
			r.NeedsChild = true
		}
	}
	if tr.Limited {
		r.Limit, r.Shown = b.shown(tr, bind)
	}
	for col, ops := range tr.Eq {
		if vals := b.hash(ops, bind); vals != nil {
			r.Conds = append(r.Conds, b.cond(tr.Table, col, vals, ops, bind))
		} else {
			r.Exact = false
		}
	}
	sort.Slice(r.Conds, func(i, j int) bool { return r.Conds[i].Col < r.Conds[j].Col })
	return r
}

// shown is the share of its matching rows that a query with a LIMIT returns, going
// by the planner's statistics.
func (b *builder) shown(tr *sqlscan.TableRead, bind binder) (limit, share float64) {
	text, ok := bind(tr.Limit)
	limit, err := strconv.ParseFloat(text, 64)
	if !ok || err != nil {
		return 0, 1
	}
	if b.opt.Catalog == nil || b.opt.Catalog.Rows[tr.Table] <= 0 {
		return limit, 1
	}
	rows := b.opt.Catalog.Rows[tr.Table]
	for col := range tr.Eq {
		if d := b.distinct(tr.Table, col); d > 0 {
			rows /= d
		}
	}
	return limit, min(1, limit/max(1, rows))
}

func (b *builder) write(tw *sqlscan.TableWrite, s *session, query, user int32, bind binder) {
	w := b.change(tw, query, user, bind)
	if tw.Conflict {
		w.Conflict = true
		if tw.Else != nil {
			up := b.change(tw.Else, query, user, bind)
			for col, ops := range tw.Else.New {
				// The row now holds this value whichever way it went only if an
				// insert would have stored it too.
				was, ok := tw.New[col]
				if ok && len(was) == 1 {
					x, _ := bind(was[0])
					y, _ := bind(ops[0])
					ok = x == y
				}
				if !ok || len(was) != 1 {
					delete(up.assigned, intern(b.names, col))
				}
			}
			w.Else = &up
		}
		if w.target = uint64(w.Table) + 1; len(tw.Target) == 0 {
			w.target = 0
		}
		for _, col := range tw.Target {
			vals := b.hash(tw.New[col], bind)
			if len(vals) != 1 {
				w.target = 0
				break
			}
			w.target = maphash.Comparable(b.seed, [2]uint64{w.target, vals[0]})
		}
	}
	s.writes = append(s.writes, w)
	b.sideEffects(tw.Table, tw.Op, w.Conds, s, query, user, 0)
}

// change resolves one table write to column numbers and hashed values.
func (b *builder) change(tw *sqlscan.TableWrite, query, user int32, bind binder) Write {
	set, ok := b.upIDs[tw]
	if !ok && tw.Op == sqlscan.Update {
		set = b.cols(tw.Set)
		b.upIDs[tw] = set
	}
	w := Write{Table: b.table(tw.Table), Query: query, User: user, Op: tw.Op, Set: set}
	add := func(col string, vals []uint64, ops []sqlscan.Operand) {
		if vals != nil {
			w.Conds = append(w.Conds, b.cond(tw.Table, col, vals, ops, bind))
		}
	}
	if tw.Op == sqlscan.Insert {
		for col, ops := range tw.New {
			add(col, b.hash(ops, bind), ops)
		}
	}
	if tw.Op == sqlscan.Update {
		w.assigned = map[int32]uint64{}
		for col, ops := range tw.New {
			if v, ok := bind(ops[0]); ok && len(ops) == 1 {
				w.assigned[intern(b.names, col)] = maphash.String(b.seed, v)
			}
		}
	}
	for col, ops := range tw.Old {
		vals := b.hash(ops, bind)
		if tw.Set[col] { // the column moves from an old value to a new one
			next := b.hash(tw.New[col], bind)
			if len(next) == 0 {
				vals = nil
			}
			if vals != nil {
				vals = append(vals, next...)
			}
		}
		add(col, vals, ops)
	}
	return w
}

// sideEffects adds the writes that cascades and triggers make unseen.
func (b *builder) sideEffects(table string, op sqlscan.Op, conds []Cond, s *session, query, user int32, depth int) {
	c := b.opt.Catalog
	if c == nil || depth > 5 {
		return
	}
	for _, fk := range c.Cascades[table] {
		if op == sqlscan.Insert || op == sqlscan.Update || op == sqlscan.Delete && !fk.Delete {
			continue
		}
		w := Write{Table: b.table(fk.Child), Query: query, User: user, Op: sqlscan.Delete}
		for _, k := range conds {
			if k.Col == intern(b.names, fk.ParentCol) {
				w.Conds = []Cond{{Col: intern(b.names, fk.ChildCol), Vals: k.Vals, Key: b.unique(fk.Child, fk.ChildCol), Odds: 1}}
			}
		}
		s.writes = append(s.writes, w)
		b.sideEffects(fk.Child, sqlscan.Delete, w.Conds, s, query, user, depth+1)
	}
	for _, t := range c.Triggers[table] {
		if t == "?" {
			b.h.GuessedTriggers = true
			continue
		}
		s.writes = append(s.writes, Write{Table: b.table(t), Query: query, User: user, Op: sqlscan.Whole})
	}
}

// cond packs an equality with what the catalog knows about its column.
func (b *builder) cond(table, col string, vals []uint64, ops []sqlscan.Operand, bind binder) Cond {
	c := Cond{Col: intern(b.names, col), Vals: vals, Key: b.unique(table, col), Odds: 1}
	if n := b.distinct(table, col); n > 0 {
		c.Odds = min(1, float64(len(vals))/n)
	}
	if b.serial(table, col) && len(ops) == 1 && !ops[0].Array {
		if v, ok := bind(ops[0]); ok {
			c.Num, _ = strconv.ParseInt(v, 10, 64)
		}
	}
	return c
}

func (b *builder) distinct(table, col string) float64 {
	if b.opt.Catalog == nil {
		return 0
	}
	if b.unique(table, col) {
		return b.opt.Catalog.Rows[table]
	}
	return b.opt.Catalog.Distinct[table][col]
}

func (b *builder) serial(table, col string) bool {
	return b.opt.Catalog != nil && slices.Contains(b.opt.Catalog.Serial[table], col)
}

// join is a join column with the planner's distinct values for it, and the rows
// the other table contributes. Zero distinct values means unknown.
type join struct {
	col            int32
	distinct, rows float64
}

func (b *builder) joins(tr *sqlscan.TableRead) []join {
	if b.opt.Catalog == nil {
		return nil
	}
	var out []join
	for _, j := range tr.Joins {
		rows, ok := b.opt.Catalog.Rows[j.Other.Table]
		if !ok {
			continue
		}
		for col := range j.Other.Eq {
			if d := b.distinct(j.Other.Table, col); d > 0 {
				rows /= d
			}
		}
		out = append(out, join{intern(b.names, j.Col), b.distinct(tr.Table, j.Col), rows})
	}
	return out
}

// minObserved is how often a column must be compared in the log before its
// observed values replace the planner's statistics.
const minObserved = 20

// observedOdds replaces the planner's odds with those of the log itself. The
// statistics describe every row, but most rows of a grown table are never touched:
// with 10,000 users of whom 12 are active, two random requests concern the same
// user once in 12 times, not once in 10,000.
func (b *builder) observedOdds() {
	type column struct{ table, col int32 }
	type tally struct {
		n     float64
		count map[uint64]float64
	}
	seen := map[column]*tally{}
	add := func(table int32, conds []Cond) {
		for _, c := range conds {
			k := column{table, c.Col}
			t := seen[k]
			if t == nil {
				t = &tally{count: map[uint64]float64{}}
				seen[k] = t
			}
			t.n++
			for _, v := range c.Vals {
				t.count[v] += 1 / float64(len(c.Vals))
			}
		}
	}
	for i := range b.h.Reads {
		for _, r := range b.h.Reads[i].Refs {
			add(r.Table, r.Conds)
		}
	}
	for i := range b.h.Writes {
		add(b.h.Writes[i].Table, b.h.Writes[i].Conds)
	}
	same := map[column]float64{} // odds that two uses of a column name the same value
	for k, t := range seen {
		for _, c := range t.count {
			same[k] += c / t.n * c / t.n
		}
	}
	for i := range b.h.Reads {
		refs := b.h.Reads[i].Refs
		for j := range refs {
			r := &refs[j]
			for n := range r.Conds {
				c := &r.Conds[n]
				if t := seen[column{r.Table, c.Col}]; t.n >= minObserved {
					c.Odds = 0
					for _, v := range c.Vals {
						c.Odds += t.count[v] / t.n
					}
					c.Odds = min(1, c.Odds)
				}
			}
			for _, x := range r.joins {
				one := 0.0
				if x.distinct > 0 {
					one = 1 / x.distinct
				}
				k := column{r.Table, x.col}
				if t := seen[k]; t != nil && t.n >= minObserved {
					one = same[k]
				}
				if one > 0 {
					r.JoinOdds = min(r.JoinOdds, x.rows*one)
				}
			}
		}
	}
}

// dropNoOps removes columns from an UPDATE that sets them to the value the same
// row was last given. Object-relational mappers rewrite whole rows, so most of
// what they assign does not change.
func (b *builder) dropNoOps() {
	type column struct{ table, col int32 }
	type row struct {
		column // the unique column that names the row
		key    uint64
	}
	type value struct {
		hash uint64
		at   int // which write gave it
	}
	const anyRow = -1
	last := map[row]map[int32]value{}
	// The same row can be named by another key, or by none. So a value counts only
	// if no write that named rows differently has touched the column since.
	by := map[column]map[int32]int{} // assigned column -> naming column -> last write
	wiped := map[int32]int{}         // table -> last write that may have replaced rows
	used := map[int32]map[uint64]bool{}
	for i := range b.h.Writes {
		w := &b.h.Writes[i]
		if w.Conflict && w.target != 0 {
			if used[w.Table] == nil {
				used[w.Table] = map[uint64]bool{}
			}
			w.Existed = used[w.Table][w.target]
			used[w.Table][w.target] = true
		}
		up := w
		if w.Op == sqlscan.Insert {
			if up = w.Else; up == nil {
				for _, c := range w.Conds { // a row that an UPDATE looked for in vain may exist now
					if c.Key && !w.Conflict {
						for _, v := range c.Vals {
							delete(last, row{column{w.Table, c.Col}, v})
						}
					}
				}
				continue
			}
		}
		if up.Op != sqlscan.Update {
			wiped[w.Table] = i + 1
			delete(used, w.Table)
			continue
		}
		id, named := row{column: column{w.Table, anyRow}}, false
		for _, c := range up.Conds {
			if c.Key && len(c.Vals) == 1 {
				id, named = row{column{w.Table, c.Col}, c.Vals[0]}, true
				break
			}
		}
		known := last[id]
		if known == nil && named {
			known = map[int32]value{}
			last[id] = known
		}
		fresh := func(c int32, v value) bool {
			if v.at <= wiped[w.Table] {
				return false
			}
			for naming, at := range by[column{w.Table, c}] {
				if naming != id.col && at >= v.at {
					return false
				}
			}
			return true
		}
		var set map[int32]bool
		for c := range up.Set {
			v, ok := up.assigned[c]
			if old, have := known[c]; ok && have && old.hash == v && fresh(c, old) {
				if set == nil {
					set = maps.Clone(up.Set)
				}
				delete(set, c)
				continue
			}
			k := column{w.Table, c}
			if by[k] == nil {
				by[k] = map[int32]int{}
			}
			by[k][id.col] = i + 1
			if ok && named {
				known[c] = value{v, i + 1}
			} else {
				delete(known, c)
			}
		}
		if set != nil {
			up.Set = set
		}
		up.assigned = nil
	}
}

// firstSeen notes, for reads by a unique key, when the log first showed that
// key, or for sequence keys a higher one. A row whose key was already in use
// cannot be the one a later INSERT made.
func (b *builder) firstSeen() {
	if b.opt.Catalog == nil {
		return
	}
	type column struct{ table, col int32 }
	type mark struct{ t, num int64 }
	highest := map[column][]mark{} // rising
	for i := range b.h.Reads {
		r := &b.h.Reads[i]
		for j := range r.Refs {
			ref := &r.Refs[j]
			for _, c := range ref.Conds {
				if !c.Key {
					continue
				}
				if c.Num > 0 {
					k := column{ref.Table, c.Col}
					m := highest[k]
					if n := len(m); n == 0 || c.Num > m[n-1].num {
						m = append(m, mark{r.T, c.Num})
						highest[k] = m
					}
					at := sort.Search(len(m), func(i int) bool { return m[i].num >= c.Num })
					ref.FirstSeen, ref.Serial = m[at].t, true
					break
				}
				last := int64(0)
				for _, v := range c.Vals {
					k := seenKey{ref.Table, c.Col, v}
					t, ok := b.seen[k]
					if !ok {
						t = r.T
						b.seen[k] = t
					}
					last = max(last, t)
				}
				if ref.FirstSeen == 0 || last < ref.FirstSeen {
					ref.FirstSeen = last
				}
			}
		}
	}
}

// newer finds how many rows each UPDATE's row has above it in order of creation:
// those inserted later in the log, or those with a higher sequence number.
func (b *builder) newer() {
	type column struct{ table, col int32 }
	type row struct {
		column
		key uint64
	}
	inserts := map[int32]float64{}
	born := map[row]float64{}
	highest := map[column]int64{}
	note := func(table int32, conds []Cond) {
		for _, c := range conds {
			if k := (column{table, c.Col}); c.Key && c.Num > highest[k] {
				highest[k] = c.Num
			}
		}
	}
	next := 0
	for i := range b.h.Writes {
		w := &b.h.Writes[i]
		for ; next < len(b.h.Reads) && b.h.Reads[next].T <= w.T; next++ {
			for _, r := range b.h.Reads[next].Refs {
				note(r.Table, r.Conds)
			}
		}
		note(w.Table, w.Conds)
		w.Newer = -1
		if w.Op == sqlscan.Insert {
			inserts[w.Table]++
		}
		for _, c := range w.Conds {
			if !c.Key || len(c.Vals) != 1 {
				continue
			}
			id := row{column{w.Table, c.Col}, c.Vals[0]}
			if w.Op == sqlscan.Insert {
				born[id] = inserts[w.Table]
			} else if at, ok := born[id]; ok {
				w.Newer = inserts[w.Table] - at
			} else if c.Num > 0 {
				w.Newer = float64(highest[id.column] - c.Num)
			}
		}
	}
}

// sqlExecute rebuilds PREPARE p AS ...; EXECUTE p(1, 'x') as one statement with
// parameters.
func (b *builder) sqlExecute(e *pglog.Entry) (string, map[int]string) {
	up := strings.ToUpper(e.Prep)
	i := strings.Index(up, " AS ")
	if i < 0 {
		return e.SQL, nil
	}
	params := map[int]string{}
	if strings.Contains(e.SQL, "(") {
		for i, v := range sqlscan.MakeTemplate(e.SQL).Literals {
			params[i+1] = v
		}
	}
	return e.Prep[i+4:], params
}
