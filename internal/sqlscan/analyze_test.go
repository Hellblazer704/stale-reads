package sqlscan

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

func show(st Stmt) string {
	var b strings.Builder
	kinds := []string{"other", "read", "write", "begin", "commit", "rollback", "savepoint", "opaque"}
	b.WriteString(kinds[st.Kind])
	if st.Pinned != "" {
		b.WriteString(" pinned")
	}
	if st.Unstable {
		b.WriteString(" unstable")
	}
	for _, r := range st.Reads {
		fmt.Fprintf(&b, " | %s eq%s", r.Table, showEq(r.Eq))
		if r.All {
			b.WriteString(" cols*")
		} else {
			b.WriteString(" cols" + keys(r.Cols))
		}
		if r.Exact {
			b.WriteString(" exact")
		}
	}
	for _, w := range st.Writes {
		fmt.Fprintf(&b, " | %s %s old%s new%s set%s", []string{"INS", "UPD", "DEL", "ALL"}[w.Op], w.Table, showEq(w.Old), showEq(w.New), keys(w.Set))
	}
	return b.String()
}

func keys(m map[string]bool) string {
	var k []string
	for c := range m {
		k = append(k, c)
	}
	sort.Strings(k)
	return "[" + strings.Join(k, ",") + "]"
}

func showEq(m map[string][]Operand) string {
	var k []string
	for c, vs := range m {
		var t []string
		for _, v := range vs {
			x := v.Text
			if v.Param > 0 {
				x = fmt.Sprintf("$%d", v.Param)
			}
			if v.Array {
				x += "[]"
			}
			t = append(t, x)
		}
		k = append(k, c+"="+strings.Join(t, "/"))
	}
	sort.Strings(k)
	return "[" + strings.Join(k, ",") + "]"
}

func TestAnalyze(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{"select v from a where id=$1", "read | a eq[id=$1] cols[id,v] exact"},
		{"select * from s.a where id=5 and v > 3", "read | s.a eq[id=5] cols*"},
		{"select v from a where id in (1,2)", "read | a eq[id=1/2] cols[id,v] exact"},
		{"select v from a where id = any($1)", "read | a eq[id=$1[]] cols[id,v] exact"},
		{"select v from a where id=1 or id=2", "read | a eq[] cols[id,v]"},
		{"select x.v, y.w from a x join b y on y.a_id=x.id where x.id=$1", "read | a eq[id=$1] cols[id,v] exact | b eq[a_id=$1] cols[a_id,w] exact"},
		// The ON clause of a left join filters the right side only.
		{"select x.v, y.w from a x left join b y on y.a_id=x.id and x.k=1 where x.id=$1", "read | a eq[id=$1] cols[id,k,v] | b eq[a_id=$1] cols[a_id,w]"},
		{"select x.v from a x left join b y on y.a_id=x.id where y.a_id=3", "read | a eq[] cols[id,v] exact | b eq[a_id=3] cols[a_id]"},
		{"select count(*) from a", "read | a eq[] cols[] exact"},
		{"select 1 from a where id=1 for update", "read pinned | a eq[id=1] cols[id] exact"},
		{"select nextval('s')", "read pinned"},
		{"select my_fn(1)", "read pinned"},
		{"select now(), v from a", "read unstable | a eq[] cols[v] exact"},
		{"with d as (delete from a where id=1 returning *) select * from d", "write | a eq[id=1] cols[id] exact | DEL a old[id=1] new[] set[]"},
		{"with d as (select v from a where id=1) select * from d", "read | a eq[id=1] cols[id,v] exact"},
		{"select v from a where exists (select 1 from b where b.a_id=a.id and b.k=2)", "read | b eq[k=2] cols[a_id,k] | a eq[] cols[id,v]"},
		{"select a.* from a union all select b.* from b where k=1", "read | a eq[] cols* exact | b eq[k=1] cols* exact"},
		{"insert into a(id,v) values (1,'x'),(2,'y')", "write | INS a old[] new[id=1/2,v=x/y] set[]"},
		{"insert into a(id,v) values ($1, now())", "write unstable | INS a old[] new[id=$1] set[]"},
		{"insert into a(id,v) values (1,'x') on conflict (id) do update set v=excluded.v", "write | INS a old[] new[id=1] set[]"},
		{"insert into a(id,v) select $1, f.v from b f where f.id=2", "write | b eq[id=2] cols[id,v] exact | INS a old[] new[id=$1] set[]"},
		{"update a set v='x', n=n+1 where id=1", "write | a eq[id=1] cols[id,n] exact | UPD a old[id=1] new[v=x] set[n,v]"},
		{"delete from a where id=1", "write | a eq[id=1] cols[id] exact | DEL a old[id=1] new[] set[]"},
		{"truncate a, b", "write | ALL a old[] new[] set[] | ALL b old[] new[] set[]"},
		{"begin read only", "begin"},
		{"rollback to savepoint x", "savepoint"},
		{"do $$begin end$$", "opaque"},
		{"set search_path=x", "other"},
		{"create temp table zz(a int)", "other"},
	} {
		got, err := Analyze(c.sql, Options{})
		if err != nil {
			t.Errorf("%s: %v", c.sql, err)
			continue
		}
		if s := show(got[0]); s != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.sql, s, c.want)
		}
	}
	if st, _ := Analyze("begin transaction read only", Options{}); !st[0].ReadOnly {
		t.Error("read only not seen")
	}
}

func TestTemplate(t *testing.T) {
	got := MakeTemplate("SELECT  'it''s', E'a\\'b', $tag$x$tag$, 1.5e-3, \"C 1\", c1 /*user='42'*/ FROM t WHERE x=$2 -- hi\n;")
	if want := `SELECT $3, $4, $5, $6, "C 1", c1 FROM t WHERE x=$2`; got.SQL != want {
		t.Errorf("got %s", got.SQL)
	}
	if want := "it's|a\\'b|x|1.5e-3"; strings.Join(got.Literals, "|") != want {
		t.Errorf("literals %v", got.Literals)
	}
	if len(got.Comments) != 2 || got.Comments[0] != "user='42'" {
		t.Errorf("comments %q", got.Comments)
	}
}

func FuzzTemplate(f *testing.F) {
	for _, s := range []string{"select 1", "'", "$a$", "/*/*", "e'\\", "$1$2", "\"", "1e+", "--"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		x := MakeTemplate(s)
		// A template holds no literals, so a second pass finds nothing.
		if y := MakeTemplate(x.SQL); len(y.Literals) > 0 && !strings.ContainsAny(s, "$") {
			t.Fatalf("%q -> %q still has literals %q", s, x.SQL, y.Literals)
		}
	})
}

func BenchmarkAnalyze(b *testing.B) {
	for i := 0; i < b.N; i++ {
		if _, err := Analyze("SELECT e.id, f.title FROM entries e JOIN feeds f ON f.id=e.feed_id WHERE e.user_id=$1 AND e.status=$2", Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
