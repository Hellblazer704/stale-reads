package predict

import (
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"sort"
	"testing"

	"github.com/Hellblazer704/stale-reads/internal/catalog"
	"github.com/Hellblazer704/stale-reads/internal/history"
	"github.com/Hellblazer704/stale-reads/internal/lag"
	"github.com/Hellblazer704/stale-reads/internal/pglog"
)

const ms = 1000

// script builds entries from "time session sql" lines, one millisecond long.
func script(steps ...[3]any) []pglog.Entry {
	var out []pglog.Entry
	for _, s := range steps {
		out = append(out, pglog.Entry{T: int64(s[0].(int)+1001) * ms, Dur: ms, HasDur: true, Session: s[1].(string), SQL: s[2].(string)})
	}
	return out
}

func build(t testing.TB, e []pglog.Entry, opt history.Options) *history.History {
	t.Helper()
	h, err := history.Build(e, opt)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func outcome(h *history.History, lagMS int64, p Policy) *Result {
	m := lag.Constant(lagMS * ms)
	h.Start = min(h.Start, -1_000_000_000) // these histories are complete from the start
	return Run(h, Scan(h, Keys, m.Max()+1), m, p)
}

func TestKnownAnswers(t *testing.T) {
	bySession := history.Options{Identity: "session"}
	for _, c := range []struct {
		name  string
		steps [][3]any
		stale Range
		own   Range
	}{
		{"own write", [][3]any{{0, "a", "update t set v=1 where id=1"}, {10, "a", "select v from t where id=1"}}, Range{1, 1}, Range{1, 1}},
		{"another's write", [][3]any{{0, "b", "update t set v=1 where id=1"}, {10, "a", "select v from t where id=1"}}, Range{1, 1}, Range{}},
		{"old enough", [][3]any{{0, "a", "update t set v=1 where id=1"}, {150, "a", "select v from t where id=1"}}, Range{}, Range{}},
		{"another row", [][3]any{{0, "a", "update t set v=1 where id=2"}, {10, "a", "select v from t where id=1"}}, Range{}, Range{}},
		{"another column", [][3]any{{0, "a", "update t set w=1 where id=1"}, {10, "a", "select v from t where id=1"}}, Range{}, Range{}},
		{"cannot tell", [][3]any{{0, "a", "update t set v=1 where id=2"}, {10, "a", "select v from t where g=1"}}, Range{0, 1}, Range{0, 1}},
		{"row leaves the filter", [][3]any{{0, "a", "update t set g=2 where id=1 and g=1"}, {10, "a", "select v from t where g=1"}}, Range{1, 1}, Range{1, 1}},
		{"rolled back", [][3]any{{0, "a", "begin"}, {1, "a", "update t set v=1 where id=1"}, {2, "a", "rollback"}, {10, "a", "select v from t where id=1"}}, Range{}, Range{}},
		// The write counts from its commit, not from when it ran.
		{"commit time", [][3]any{{0, "a", "begin"}, {1, "a", "update t set v=1 where id=1"}, {90, "a", "commit"}, {150, "a", "select v from t where id=1"}}, Range{1, 1}, Range{1, 1}},
		{"uncommitted", [][3]any{{0, "b", "begin"}, {1, "b", "update t set v=1 where id=1"}, {10, "a", "select v from t where id=1"}, {20, "b", "commit"}}, Range{}, Range{}},
		{"interval literal", [][3]any{{0, "a", "update t set v=1 where id=1"}, {10, "a", "select v + interval '1 day' from t where id=1"}}, Range{1, 1}, Range{1, 1}},
	} {
		r := outcome(build(t, script(c.steps...), bySession), 100, Policy{Name: "all"})
		if r.Stale != c.stale || r.Own != c.own {
			t.Errorf("%s: stale %v own %v, want %v and %v", c.name, r.Stale, r.Own, c.stale, c.own)
		}
	}
}

func TestPinnedReads(t *testing.T) {
	h := build(t, script(
		[3]any{0, "a", "begin"}, [3]any{1, "a", "select v from t where id=1"}, [3]any{2, "a", "update t set v=1 where id=1"}, [3]any{3, "a", "commit"},
		[3]any{4, "a", "select v from t where id=1 for update"},
		[3]any{5, "a", "select nextval('s')"},
		[3]any{6, "a", "select charge_card(1)"},
		[3]any{7, "a", "begin"}, [3]any{8, "a", "select v from t where id=1"}, [3]any{9, "a", "commit"},
	), history.Options{})
	var why []string
	for _, r := range h.Reads {
		why = append(why, h.Pins[r.Pinned])
	}
	if want := []string{"inside a transaction that writes", "takes row locks", "calls nextval",
		"calls user function charge_card, which may write or read tables the text does not show", ""}; !reflect.DeepEqual(why, want) {
		t.Errorf("%q", why)
	}
}

func TestPolicies(t *testing.T) {
	h := build(t, script(
		[3]any{0, "a", "update t set v=1 where id=1"},
		[3]any{10, "a", "select v from t where id=1"}, // on the primary under sticky 50ms
		[3]any{60, "a", "select v from t where id=1"}, // moved, and now older than what the user saw
		[3]any{200, "a", "select v from t where id=1"},
	), history.Options{Identity: "session"})
	r := outcome(h, 100, Policy{Name: "sticky", Window: 50 * ms})
	if r.Moved != 2 || r.Own.High != 1 || r.Backwards != (Range{1, 1}) || r.UsersOwn.High != 1 {
		t.Errorf("sticky: %+v", r)
	}
	w := outcome(h, 100, Policy{Name: "wait"})
	if w.Moved != 3 || w.Own.High != 0 || w.Waits != (Range{1, 2}) || w.WaitP99 != 91*ms {
		t.Errorf("wait: %+v", w)
	}
	// The user saw the first of two missing writes, but not the second.
	two := build(t, script(
		[3]any{0, "a", "update t set v=1 where id=1"},
		[3]any{10, "a", "select v from t where id=1"},
		[3]any{20, "b", "update t set v=2 where id=1"},
		[3]any{70, "a", "select v from t where id=1"},
	), history.Options{Identity: "session"})
	if r := outcome(two, 100, Policy{Name: "sticky", Window: 50 * ms}); r.Backwards != (Range{1, 1}) {
		t.Errorf("two writes: %+v", r)
	}
	m := lag.Constant(100 * ms)
	win, ok := SmallestWindow(h, Scan(h, Keys, m.Max()+1), m, 0)
	if !ok || win != 60*ms { // the second read starts 59 ms after the commit
		t.Errorf("window %d %v", win, ok)
	}
}

func TestCatalogEffects(t *testing.T) {
	c := &catalog.Catalog{
		Columns:  map[string][]string{"t": {"id", "v"}, "child": {"id", "t_id"}, "audit": {"id"}},
		Unique:   map[string][]string{"t": {"id"}},
		Serial:   map[string][]string{"t": {"id"}},
		Views:    map[string][]string{"tv": {"t"}},
		Cascades: map[string][]catalog.ForeignKey{"t": {{Child: "child", ChildCol: "t_id", ParentCol: "id", Delete: true}}},
		Triggers: map[string][]string{"t": {"audit"}},
	}
	for _, x := range []struct {
		write, read string
		want        Range
	}{
		{"update t set v=1 where id=1", "select * from tv", Range{0, 1}},
		{"delete from t where id=1", "select * from child where t_id=1", Range{1, 1}},
		{"delete from t where id=1", "select * from child where t_id=2", Range{}},
		{"update t set v=1 where id=1", "select * from audit", Range{0, 1}},
		{"insert into t(v) values (1)", "select v from t where id=3", Range{}},     // 5 was seen before
		{"insert into t(v) values (1)", "select v from t where id=9", Range{1, 1}}, // above every known id
	} {
		h := build(t, script([3]any{0, "a", "select v from t where id=5"}, [3]any{200, "a", x.write}, [3]any{210, "a", x.read}), history.Options{Catalog: c})
		if r := outcome(h, 100, Policy{Name: "all"}); r.Stale != x.want {
			t.Errorf("%s; %s: %v, want %v", x.write, x.read, r.Stale, x.want)
		}
	}
}

func TestRepeatedValuesAreNotChanges(t *testing.T) {
	h := build(t, script(
		[3]any{0, "a", "update t set title='x', seen=1 where id=1"},
		[3]any{200, "a", "update t set title='x', seen=2 where id=1"},
		[3]any{210, "a", "select title from t where id=1"},
		[3]any{400, "a", "update t set title='y', seen=2 where id=1"},
		[3]any{410, "a", "select title from t where id=1"},
	), history.Options{})
	if r := outcome(h, 100, Policy{Name: "all"}); r.Stale != (Range{1, 1}) {
		t.Errorf("%v", r.Stale)
	}
}

// An upsert changes a row that may be found by a key it does not mention.
func TestUpserts(t *testing.T) {
	opt := history.Options{Catalog: &catalog.Catalog{Unique: map[string][]string{"p": {"id", "email"}}, Serial: map[string][]string{"p": {"id"}}}}
	put := "insert into p(email,name) values ('a','x') on conflict (email) do update set name=excluded.name"
	for _, c := range []struct {
		write, read string
		want        Range
	}{
		{put, "select name from p where email='a'", Range{1, 1}},
		{put, "select name from p where email='b'", Range{}},
		{put, "select name from p where id=1", Range{0, 1}},
		{put, "select count(*) from p", Range{0, 1}},
		{"insert into p(email,name) values ('a','x') on conflict (email) do nothing", "select name from p where email='a'", Range{0, 1}},
		{"insert into p(email,name) values ('a','x') on conflict (email) do nothing", "select name from p where id=1", Range{}},
	} {
		h := build(t, script([3]any{0, "a", "select name from p where id=1"}, [3]any{200, "a", c.write}, [3]any{210, "a", c.read}), opt)
		if r := outcome(h, 100, Policy{Name: "all"}); r.Stale != c.want {
			t.Errorf("%s; %s: %v, want %v", c.write, c.read, r.Stale, c.want)
		}
	}
	// The upsert changed the name in between, so giving the old one again is a change.
	h := build(t, script(
		[3]any{0, "a", "update p set name='y' where id=1"},
		[3]any{200, "a", put},
		[3]any{400, "a", "update p set name='y' where id=1"},
		[3]any{410, "a", "select name from p where id=1"},
	), opt)
	if r := outcome(h, 100, Policy{Name: "all"}); r.Stale != (Range{1, 1}) {
		t.Errorf("after an upsert: %v", r.Stale)
	}
}

// Rows that a LIMIT, a join or a subquery may hide are no proof of a stale answer.
func TestHiddenRowsAreOnlyPossible(t *testing.T) {
	opt := history.Options{Catalog: &catalog.Catalog{Unique: map[string][]string{"r": {"id"}, "x": {"id"}},
		Rows: map[string]float64{"r": 100}, Distinct: map[string]map[string]float64{"r": {"x_id": 10}}}}
	for _, c := range []struct {
		write, read string
		stale       Range
		odds        float64
	}{
		{"update r set v=1 where id=7 and x_id=1", "select v from r where x_id=1", Range{1, 1}, 1},
		{"update r set v=1 where id=7 and x_id=1", "select v from r where x_id=1 order by v2 limit 2", Range{0, 1}, 0.2},
		{"update r set v=1 where id=7 and x_id=1", "select v from r where x_id=1 order by v desc limit 2", Range{0, 1}, 1},
		{"insert into r(id,x_id) values (7,1)", "select v from r where x_id=1 order by id desc limit 2", Range{0, 1}, 1},
		{"update r set v=1 where id=7 and x_id=1", "select count(v) from r where x_id=1 limit 1", Range{1, 1}, 1},
		{"update r set v=1 where id=7", "select v from r where id=7 limit 1", Range{1, 1}, 1},
		{"insert into r(id,x_id) values (7,1)", "select r.v from r join x on x.id=r.x_id where r.x_id=1", Range{1, 1}, 1},
		{"insert into r(id,x_id) values (7,1)", "select r.v from r join (select r_id from m where val<3) s on s.r_id=r.id where r.x_id=1", Range{0, 1}, 0},
		{"insert into m(r_id,val) values (8,1)", "select r.v from r join (select r_id from m where val<3) s on s.r_id=r.id where r.id=7", Range{}, 0},
	} {
		h := build(t, script([3]any{200, "a", c.write}, [3]any{210, "a", c.read}), opt)
		r := outcome(h, 100, Policy{Name: "all"})
		if r.Stale != c.stale || r.Expected < c.odds-0.001 || r.Expected > c.odds+0.001 {
			t.Errorf("%s; %s: %v about %.2f, want %v about %.2f", c.write, c.read, r.Stale, r.Expected, c.stale, c.odds)
		}
	}
}

// People work on the rows at the top of a list that starts with the newest.
func TestRecentRowsLeadNewestFirstLists(t *testing.T) {
	opt := history.Options{Catalog: &catalog.Catalog{Unique: map[string][]string{"r": {"id"}, "n": {"id"}}, Serial: map[string][]string{"n": {"id"}},
		Rows: map[string]float64{"r": 100, "n": 100}}}
	newest := "select v, case when born is null then 1 else 0 end as born_1, born as b from r order by born_1, b desc limit 2"
	for _, c := range []struct {
		write, read string
		odds        float64
	}{
		{"update r set v=1 where id='c'", newest, 1},
		{"update r set v=1 where id='b'", newest, 1},
		{"update r set v=1 where id='a'", newest, 0.02}, // two are newer
		{"update r set v=1 where id='z'", newest, 0.02}, // not made in this log
		{"update r set v=1 where id='c'", "select v from r order by born limit 2", 0.02},
		{"update n set v=1 where id=8", "select v from n order by id desc limit 2", 1}, // 9 is the highest seen
		{"update n set v=1 where id=7", "select v from n order by id desc limit 2", 0.02},
	} {
		h := build(t, script(
			[3]any{0, "a", "insert into r(id) values ('a')"}, [3]any{1, "a", "insert into r(id) values ('b')"}, [3]any{2, "a", "insert into r(id) values ('c')"},
			[3]any{3, "a", "select v from n where id=9"},
			[3]any{500, "a", c.write}, [3]any{510, "a", c.read}), opt)
		r := outcome(h, 100, Policy{Name: "all"})
		if r.Stale != (Range{0, 1}) || r.Expected < c.odds-0.001 || r.Expected > c.odds+0.001 {
			t.Errorf("%s; %s: %v about %.3f, want about %.3f", c.write, c.read, r.Stale, r.Expected, c.odds)
		}
	}
}

// Many unlikely conflicts add up, however many there are.
func TestManyUnlikelyConflictsAddUp(t *testing.T) {
	steps := [][3]any{}
	for i := 0; i < 500; i++ {
		steps = append(steps, [3]any{i, "a", fmt.Sprintf("update r set v=1 where id=%d", i)})
	}
	steps = append(steps, [3]any{501, "a", "select v from r where g=1"})
	h := build(t, script(steps...), history.Options{Catalog: &catalog.Catalog{Unique: map[string][]string{"r": {"id"}},
		Rows: map[string]float64{"r": 50000}, Distinct: map[string]map[string]float64{"r": {"g": 250}}}})
	want := 1 - math.Pow(1-1.0/250, 500)
	r := outcome(h, 1000, Policy{Name: "all"})
	if r.Expected < want-0.001 || r.Expected > want+0.001 {
		t.Errorf("%.3f, want %.3f", r.Expected, want)
	}
	if n := len(Scan(h, Keys, 1000*ms)[0].Maybe); n > 250 {
		t.Errorf("%d entries kept", n)
	}
}

// A user can go backwards without repeating a query: a list shows the new row, then
// a page with that row alone shows the old one.
func TestBackwardsAcrossQueries(t *testing.T) {
	for _, c := range []struct {
		first, second string
		want          Range
	}{
		{"select slot, v from t where u=1", "select v from t where u=1 and slot=2", Range{1, 1}},
		{"select v from t where u=1 and slot=2", "select slot, v from t where u=1", Range{1, 1}},
		{"select v from t where slot=2", "select v from t where u=1", Range{1, 1}},
		{"select v from t where u=1 and slot=3", "select v from t where u=1 and slot=2", Range{}},
		{"select slot from t where u=1", "select v from t where u=1 and slot=2", Range{}}, // the first did not show v
	} {
		h := build(t, script(
			[3]any{0, "a", "update t set v=1 where u=1 and slot=2"},
			[3]any{10, "a", c.first},
			[3]any{60, "a", c.second},
		), history.Options{Identity: "session"})
		if r := outcome(h, 100, Policy{Name: "sticky", Window: 50 * ms}); r.Backwards != c.want {
			t.Errorf("%s; %s: %v, want %v", c.first, c.second, r.Backwards, c.want)
		}
	}
	// A transaction that writes reads on the primary under every policy.
	h := build(t, script(
		[3]any{0, "b", "update t set v=1 where id=1"},
		[3]any{10, "a", "begin"}, [3]any{11, "a", "select v from t where id=1"}, [3]any{12, "a", "update z set v=1 where id=1"}, [3]any{13, "a", "commit"},
		[3]any{60, "a", "select v from t where id=1"},
	), history.Options{Identity: "session"})
	if r := outcome(h, 100, Policy{Name: "all"}); r.Backwards != (Range{1, 1}) {
		t.Errorf("after a transaction: %v", r.Backwards)
	}
}

// A table small enough to replay by hand. Every version is kept, so the test
// knows what a replica would really answer.
type row struct{ id, g, v, w, e int } // e is a second unique key

type world struct {
	times []int64
	state []map[int]row
}

func (w *world) at(t int64) map[int]row {
	i := sort.Search(len(w.times), func(i int) bool { return w.times[i] > t })
	return w.state[i-1]
}

// TestNeverMissesAStaleRead runs random histories and compares the prediction
// with the truth: a read that differs must be in the high estimate.
func TestNeverMissesAStaleRead(t *testing.T) {
	stale, called := 0, 0
	for seed := uint64(0); seed < 60; seed++ {
		rng := rand.New(rand.NewPCG(seed, 5))
		w := &world{times: []int64{-1 << 60}, state: []map[int]row{{}}}
		for i := 1; i <= 6; i++ {
			w.state[0][i] = row{i, i % 3, 0, 0, i}
		}
		type query struct {
			sql string
			run func(map[int]row) string
		}
		var entries []pglog.Entry
		var reads []query
		var at []int64
		next := 7
		now := int64(0)
		pick := func(m map[int]row, f func(row) bool, out func(row) any) string {
			var l []string
			for _, r := range m {
				if f(r) {
					l = append(l, fmt.Sprint(out(r)))
				}
			}
			sort.Strings(l)
			return fmt.Sprint(l)
		}
		for n := 0; n < 120; n++ {
			now += int64(1+rng.IntN(20)) * ms
			id, g, v := 1+rng.IntN(next-1), rng.IntN(3), rng.IntN(4)
			cur := w.state[len(w.state)-1]
			change := func(sql string, f func(map[int]row)) {
				m := map[int]row{}
				for k, r := range cur {
					m[k] = r
				}
				f(m)
				w.times, w.state = append(w.times, now), append(w.state, m)
				entries = append(entries, pglog.Entry{T: now, HasDur: true, Session: "s", SQL: sql})
			}
			ask := func(sql string, f func(map[int]row) string) {
				reads, at = append(reads, query{sql, f}), append(at, now)
				entries = append(entries, pglog.Entry{T: now, HasDur: true, Session: "s", SQL: sql})
			}
			switch rng.IntN(16) {
			case 0:
				change(fmt.Sprintf("insert into t(id,g,v,w) values (%d,%d,%d,0)", next, g, v), func(m map[int]row) { m[next] = row{next, g, v, 0, 100 + next} })
				next++
			case 1:
				change(fmt.Sprintf("update t set v=%d where id=%d", v, id), func(m map[int]row) {
					if r, ok := m[id]; ok {
						r.v = v
						m[id] = r
					}
				})
			case 2:
				change(fmt.Sprintf("update t set g=%d, w=w+1 where id=%d", g, id), func(m map[int]row) {
					if r, ok := m[id]; ok {
						r.g, r.w = g, r.w+1
						m[id] = r
					}
				})
			case 3:
				change(fmt.Sprintf("update t set v=%d where g=%d", v, g), func(m map[int]row) {
					for k, r := range m {
						if r.g == g {
							r.v = v
							m[k] = r
						}
					}
				})
			case 4:
				change(fmt.Sprintf("delete from t where id=%d and v=%d", id, v), func(m map[int]row) {
					if m[id].v == v {
						delete(m, id)
					}
				})
			case 5, 6:
				ask(fmt.Sprintf("select v from t where id=%d", id), func(m map[int]row) string {
					return pick(m, func(r row) bool { return r.id == id }, func(r row) any { return r.v })
				})
			case 7:
				ask(fmt.Sprintf("select id, w from t where g=%d", g), func(m map[int]row) string {
					return pick(m, func(r row) bool { return r.g == g }, func(r row) any { return [2]int{r.id, r.w} })
				})
			case 8:
				ask("select count(*) from t", func(m map[int]row) string { return fmt.Sprint(len(m)) })
			case 9, 10, 11:
				key := 1 + rng.IntN(10)
				find := func(m map[int]row) int {
					for k, r := range m {
						if r.e == key {
							return k
						}
					}
					return 0
				}
				if n%4 == 0 {
					change(fmt.Sprintf("insert into t(e,g,v,w) values (%d,%d,%d,0) on conflict (e) do nothing", key, g, v), func(m map[int]row) {
						if find(m) == 0 {
							m[next] = row{next, g, v, 0, key}
							next++
						}
					})
					continue
				}
				change(fmt.Sprintf("insert into t(e,g,v,w) values (%d,%d,%d,0) on conflict (e) do update set v=excluded.v", key, g, v), func(m map[int]row) {
					k := find(m)
					if k == 0 {
						m[next] = row{next, g, v, 0, key}
						next++
						return
					}
					r := m[k]
					r.v = v
					m[k] = r
				})
			case 12:
				change(fmt.Sprintf("update t set v=%d where e=%d", v, id), func(m map[int]row) {
					for k, r := range m {
						if r.e == id {
							r.v = v
							m[k] = r
						}
					}
				})
			case 13:
				ask(fmt.Sprintf("select v from t where e=%d", id), func(m map[int]row) string {
					return pick(m, func(r row) bool { return r.e == id }, func(r row) any { return r.v })
				})
			case 14:
				ask(fmt.Sprintf("select v from t where g=%d order by id desc limit 1", g), func(m map[int]row) string {
					top := row{}
					for _, r := range m {
						if r.g == g && r.id > top.id {
							top = r
						}
					}
					return fmt.Sprint(top.v)
				})
			default:
				ask(fmt.Sprintf("select id from t where g=%d and v=%d", g, v), func(m map[int]row) string {
					return pick(m, func(r row) bool { return r.g == g && r.v == v }, func(r row) any { return r.id })
				})
			}
		}
		opt := history.Options{}
		if seed%2 == 1 {
			opt.Catalog = &catalog.Catalog{Unique: map[string][]string{"t": {"id", "e"}}, Serial: map[string][]string{"t": {"id"}}}
		}
		h := build(t, entries, opt)
		for _, l := range []int64{0, 5 * ms, 50 * ms, 500 * ms} {
			ages := Scan(h, Keys, l+1)
			for i, q := range reads {
				really := q.run(w.at(at[i])) != q.run(w.at(at[i]-l))
				said := ages[i].AnyPossible < l
				if really && !said {
					t.Fatalf("seed %d, lag %d: missed %q", seed, l, q.sql)
				}
				if l == 0 && said {
					t.Fatalf("seed %d: stale with no lag: %q", seed, q.sql)
				}
				if ages[i].AnyLikely < l && !said {
					t.Fatal("likely but not possible")
				}
				if really {
					stale++
				}
				if said {
					called++
				}
			}
		}
	}
	if stale < 1000 {
		t.Errorf("only %d stale reads: the test shows little", stale)
	}
	t.Logf("%d reads really stale, %d in the high estimate", stale, called)
}

// TestPolicyProperties checks what must hold for any history.
func TestPolicyProperties(t *testing.T) {
	for seed := uint64(0); seed < 40; seed++ {
		rng := rand.New(rand.NewPCG(seed, 6))
		var steps [][3]any
		at := 0
		for n := 0; n < 200; n++ {
			at += rng.IntN(15)
			s := fmt.Sprintf("u%d", rng.IntN(4))
			if rng.IntN(3) == 0 {
				steps = append(steps, [3]any{at, s, fmt.Sprintf("update t set v=%d where id=%d", n, rng.IntN(5))})
			} else {
				steps = append(steps, [3]any{at, s, fmt.Sprintf("select v from t where id=%d", rng.IntN(5))})
			}
		}
		h := build(t, script(steps...), history.Options{Identity: "session"})
		last := Range{}
		for _, l := range []int64{0, 10, 40, 160} {
			all := outcome(h, l, Policy{Name: "all"})
			if all.Stale.High < last.High || all.Own.High > all.Stale.High {
				t.Fatalf("seed %d: more lag, fewer stale reads: %v after %v", seed, all.Stale, last)
			}
			last = all.Stale
			if r := outcome(h, l, Policy{Name: "sticky", Window: l*ms + Tick}); r.Own.High != 0 {
				t.Fatalf("seed %d: a window of the lag plus a tick left %v own stale reads", seed, r.Own)
			}
			if r := outcome(h, l, Policy{Name: "wait"}); r.Own.High != 0 || r.Moved != r.Movable {
				t.Fatalf("seed %d: waiting left %v", seed, r.Own)
			}
			m := lag.Constant(l * ms)
			ages := Scan(h, Keys, m.Max()+1)
			for _, target := range []float64{0, 0.02} {
				w, ok := SmallestWindow(h, ages, m, target)
				r := Run(h, ages, m, Policy{Name: "sticky", Window: w})
				if !ok || float64(r.Own.High) > target*float64(r.Movable) {
					t.Fatalf("seed %d: window %d leaves %d of %d", seed, w, r.Own.High, r.Movable)
				}
			}
		}
	}
}
