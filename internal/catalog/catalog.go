// Package catalog holds the facts about a database that its query log lacks:
// what views read, what triggers and cascades write, and which columns are unique.
package catalog

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ForeignKey is a cascade: deleting a parent row changes the child table.
type ForeignKey struct {
	Child     string `json:"child"`
	ChildCol  string `json:"child_col"`
	ParentCol string `json:"parent_col"`
	Delete    bool   `json:"delete"` // on delete cascade, set null or set default
	Update    bool   `json:"update"`
}

// Catalog is safe to store: it holds names, never rows.
type Catalog struct {
	Columns   map[string][]string           `json:"columns"`
	Unique    map[string][]string           `json:"unique"` // single-column unique keys
	Views     map[string][]string           `json:"views"`
	Cascades  map[string][]ForeignKey       `json:"cascades"`
	Triggers  map[string][]string           `json:"triggers"` // table -> tables its triggers write; "?" when unclear
	Functions map[string]string             `json:"functions"`
	Serial    map[string][]string           `json:"serial"`   // keys numbered upwards by a sequence
	Rows      map[string]float64            `json:"rows"`     // planner's row estimates
	Distinct  map[string]map[string]float64 `json:"distinct"` // planner's distinct value estimates

	cols map[string]map[string]bool
}

const name = `case when n.nspname='public' then c.relname else n.nspname||'.'||c.relname end`

// Load reads the catalog of a live database.
func Load(ctx context.Context, conn *pgx.Conn) (*Catalog, error) {
	c := &Catalog{Columns: map[string][]string{}, Unique: map[string][]string{}, Views: map[string][]string{},
		Cascades: map[string][]ForeignKey{}, Triggers: map[string][]string{}, Functions: map[string]string{},
		Serial: map[string][]string{}, Rows: map[string]float64{}, Distinct: map[string]map[string]float64{}}
	user := ` n.nspname not in ('pg_catalog','information_schema','pg_toast') `
	pairs := func(into map[string][]string, sql string) error {
		rows, err := conn.Query(ctx, sql)
		if err != nil {
			return err
		}
		var a, b string
		_, err = pgx.ForEachRow(rows, []any{&a, &b}, func() error { into[a] = append(into[a], b); return nil })
		return err
	}
	if err := pairs(c.Columns, `select `+name+`, a.attname from pg_class c join pg_namespace n on n.oid=c.relnamespace
		join pg_attribute a on a.attrelid=c.oid where c.relkind in ('r','p','v','m','f') and a.attnum>0 and not a.attisdropped and`+user+`order by 1,a.attnum`); err != nil {
		return nil, err
	}
	if err := pairs(c.Unique, `select `+name+`, a.attname from pg_index i join pg_class c on c.oid=i.indrelid
		join pg_namespace n on n.oid=c.relnamespace join pg_attribute a on a.attrelid=c.oid and a.attnum=i.indkey[0]
		where i.indisunique and i.indnkeyatts=1 and i.indpred is null and i.indexprs is null and`+user+`order by 1,2`); err != nil {
		return nil, err
	}
	if err := pairs(c.Serial, `select `+name+`, a.attname from pg_attribute a join pg_class c on c.oid=a.attrelid
		join pg_namespace n on n.oid=c.relnamespace left join pg_attrdef d on d.adrelid=c.oid and d.adnum=a.attnum
		where c.relkind in ('r','p') and a.attnum>0 and (a.attidentity<>'' or pg_get_expr(d.adbin, d.adrelid) like 'nextval(%') and`+user+`order by 1,2`); err != nil {
		return nil, err
	}
	stats, err := conn.Query(ctx, `select `+name+`, c.reltuples::float8, coalesce(s.attname,''), coalesce(s.n_distinct,0)::float8
		from pg_class c join pg_namespace n on n.oid=c.relnamespace left join pg_stats s on s.schemaname=n.nspname and s.tablename=c.relname and not s.inherited
		where c.relkind in ('r','p','m') and`+user)
	if err != nil {
		return nil, err
	}
	var st, sc string
	var rowsEst, nd float64
	if _, err := pgx.ForEachRow(stats, []any{&st, &rowsEst, &sc, &nd}, func() error {
		if rowsEst < 0 { // never analyzed
			return nil
		}
		c.Rows[st] = rowsEst
		if nd < 0 { // a share of the rows
			nd = -nd * rowsEst
		}
		if nd > 0 {
			if c.Distinct[st] == nil {
				c.Distinct[st] = map[string]float64{}
			}
			c.Distinct[st][sc] = nd
		}
		return nil
	}); err != nil {
		return nil, err
	}
	// Plain views only: a materialized view is a table that REFRESH writes.
	if err := pairs(c.Views, `with recursive dep(view, rel) as (
		  select r.ev_class, d.refobjid from pg_rewrite r join pg_depend d on d.objid=r.oid and d.classid='pg_rewrite'::regclass
		  join pg_class v on v.oid=r.ev_class where v.relkind='v' and d.refclassid='pg_class'::regclass and d.refobjid<>r.ev_class
		 union select dep.view, d.refobjid from dep join pg_class m on m.oid=dep.rel and m.relkind='v'
		  join pg_rewrite r on r.ev_class=m.oid join pg_depend d on d.objid=r.oid and d.classid='pg_rewrite'::regclass
		  and d.refclassid='pg_class'::regclass and d.refobjid<>r.ev_class)
		select (select `+name+` from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.oid=dep.view), `+name+`
		from dep join pg_class c on c.oid=dep.rel join pg_namespace n on n.oid=c.relnamespace
		join pg_class v on v.oid=dep.view join pg_namespace vn on vn.oid=v.relnamespace
		where c.relkind in ('r','p','m','f') and vn.nspname not in ('pg_catalog','information_schema') group by 1,2 order by 1,2`); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, `select (select `+name+` from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.oid=k.confrelid),
		 (select `+name+` from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.oid=k.conrelid),
		 (select attname from pg_attribute where attrelid=k.conrelid and attnum=k.conkey[1]),
		 (select attname from pg_attribute where attrelid=k.confrelid and attnum=k.confkey[1]),
		 k.confdeltype in ('c','n','d'), k.confupdtype in ('c','n','d')
		from pg_constraint k where k.contype='f' and (k.confdeltype in ('c','n','d') or k.confupdtype in ('c','n','d')) order by 1,2,3`)
	if err != nil {
		return nil, err
	}
	var parent string
	var fk ForeignKey
	if _, err := pgx.ForEachRow(rows, []any{&parent, &fk.Child, &fk.ChildCol, &fk.ParentCol, &fk.Delete, &fk.Update}, func() error {
		c.Cascades[parent] = append(c.Cascades[parent], fk)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = conn.Query(ctx, `select `+name+`, p.prosrc, l.lanname from pg_trigger t join pg_class c on c.oid=t.tgrelid
		join pg_namespace n on n.oid=c.relnamespace join pg_proc p on p.oid=t.tgfoid join pg_language l on l.oid=p.prolang
		where not t.tgisinternal and t.tgenabled<>'D' order by 1`)
	if err != nil {
		return nil, err
	}
	var table, src, lang string
	if _, err := pgx.ForEachRow(rows, []any{&table, &src, &lang}, func() error {
		c.Triggers[table] = append(c.Triggers[table], triggerWrites(src, lang)...)
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = conn.Query(ctx, `select p.proname, case when bool_or(provolatile='v') then 'v' when bool_or(provolatile='s') then 's' else 'i' end
		from pg_proc p join pg_namespace n on n.oid=p.pronamespace where`+user+`group by 1 order by 1`)
	if err != nil {
		return nil, err
	}
	var fn, vol string
	if _, err := pgx.ForEachRow(rows, []any{&fn, &vol}, func() error { c.Functions[fn] = vol; return nil }); err != nil {
		return nil, err
	}
	return c, nil
}

var writesRE = regexp.MustCompile(`(?i)\b(?:insert\s+into|update|delete\s+from)\s+(?:only\s+)?("?[a-z_][\w$]*"?(?:\."?[a-z_][\w$]*"?)?)`)

// triggerWrites guesses the tables a trigger function writes from its source. It
// answers "?" when it cannot tell: dynamic SQL or a language other than PL/pgSQL.
func triggerWrites(src, lang string) []string {
	if lang == "internal" {
		return nil // tsvector_update_trigger and the like change only the row itself
	}
	if lang != "plpgsql" && lang != "sql" || regexp.MustCompile(`(?i)\bexecute\b|\bperform\b`).MatchString(src) {
		return []string{"?"}
	}
	var out []string
	for _, m := range writesRE.FindAllStringSubmatch(src, -1) {
		t := strings.ToLower(strings.TrimPrefix(strings.ReplaceAll(m[1], `"`, ""), "public."))
		if t != "set" { // ON CONFLICT DO UPDATE SET
			out = append(out, t)
		}
	}
	return out
}

// Unanalyzed counts the tables without planner statistics.
func (c *Catalog) Unanalyzed() int {
	n := 0
	for t := range c.Columns {
		if _, ok := c.Rows[t]; !ok && c.Views[t] == nil {
			n++
		}
	}
	return n
}

// ReadFile loads a catalog saved as JSON.
func ReadFile(path string) (*Catalog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Catalog{}
	return c, json.Unmarshal(b, c)
}

// ViewTables implements sqlscan.Schema.
func (c *Catalog) ViewTables(n string) []string { return c.Views[n] }

// HasColumn implements sqlscan.Schema.
func (c *Catalog) HasColumn(table, col string) (has, known bool) {
	if c.cols == nil {
		c.cols = map[string]map[string]bool{}
		for t, cs := range c.Columns {
			c.cols[t] = map[string]bool{}
			for _, x := range cs {
				c.cols[t][x] = true
			}
		}
	}
	m, ok := c.cols[table]
	return m[col], ok
}

// FuncVolatility implements sqlscan.Schema.
func (c *Catalog) FuncVolatility(n string) byte {
	if i := strings.LastIndexByte(n, '.'); i >= 0 {
		n = n[i+1:]
	}
	if v := c.Functions[n]; v != "" {
		return v[0]
	}
	return 0
}
