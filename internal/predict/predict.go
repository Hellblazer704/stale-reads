// Package predict replays a history against a lag model and a routing policy.
package predict

import (
	"math"
	"sort"

	"github.com/Hellblazer704/stale-reads/internal/history"
	"github.com/Hellblazer704/stale-reads/internal/lag"
	"github.com/Hellblazer704/stale-reads/internal/sqlscan"
)

// Never is the age used when no conflicting write exists.
const Never = int64(math.MaxInt64)

// Certainty of a conflict between a read and a write.
type Certainty uint8

const (
	None     Certainty = iota
	Possible           // same table and columns, but the log cannot tell whether the rows meet
	Likely             // the filters pin both to the same rows
)

// Method picks how conflicts are found. The two baselines exist to be beaten.
type Method string

const (
	Keys   Method = "keys"   // tables, columns and key values
	Tables Method = "tables" // any write to a table the read uses
	Any    Method = "any"    // any write at all
)

// Tick is the resolution of log timestamps. Two events of different sessions that
// the log puts within a tick of each other may have happened in either order.
const Tick = 1000

// Conflict says whether write w can change what read ref sees, and for a possible
// conflict, how probable it is given the planner's statistics.
func Conflict(ref *history.Ref, w *history.Write) (Certainty, float64) {
	if ref.Table != w.Table {
		return None, 0
	}
	if w.Op == sqlscan.Whole {
		return Possible, 1
	}
	if w.Op == sqlscan.Update && !ref.All {
		hit := false
		for c := range w.Set {
			if ref.Cols[c] {
				hit = true
				break
			}
		}
		if !hit {
			return None, 0
		}
	}
	matched, key, odds := 0, false, ref.JoinOdds
	for i := range ref.Conds {
		rc := &ref.Conds[i]
		known := false
		for j := range w.Conds {
			wc := &w.Conds[j]
			if wc.Col != rc.Col {
				continue
			}
			if !meet(rc.Vals, wc.Vals) {
				return None, 0
			}
			known = true
			key = key || rc.Key
		}
		switch {
		case known, w.Set[rc.Col]: // rewriting a filtered column moves the row in or out
			matched++
		default:
			odds *= rc.Odds
		}
	}
	if w.Op == sqlscan.Insert && !key && ref.FirstSeen > 0 {
		if ref.FirstSeen < w.T {
			return None, 0
		}
		if ref.Serial { // a key above all earlier ones belongs to a new row
			return Likely, 1
		}
	}
	if key || ref.Exact && matched == len(ref.Conds) {
		return Likely, 1
	}
	return Possible, odds
}

// after reports whether the write certainly followed the read.
func after(w *history.Write, r *history.Read) bool {
	return w.T > r.T && w.Session == r.Session && w.Order > r.Order
}

func meet(a, b []uint64) bool {
	for _, x := range a {
		for _, y := range b {
			if x == y {
				return true
			}
		}
	}
	return false
}

// Ages holds, for one read, how long before it the newest conflicting write
// committed. A read is stale under a lag L exactly when its age is below L, so
// one scan answers every lag at once.
type Ages struct {
	AnyLikely, AnyPossible int64
	OwnLikely, OwnPossible int64
	Gap                    int64 // since the user's last write of any kind
	By                     int32 // the newest conflicting write, or -1
	Maybe                  []Odds
}

// Odds is one group of possible conflicts: the writes of one transaction.
type Odds struct {
	Age   int64
	Table int32
	P     float64
}

// maxMaybe bounds the memory for reads that many writes may touch. The newest
// writes are kept, and they decide.
const maxMaybe = 40

// Reaches reports whether a write of the given age could be missing from a
// replica that is behind, allowing for the resolution of the log.
func Reaches(age, behind int64) bool { return behind > 0 && age != Never && age-Tick < behind }

// Surely reports whether it is missing however the two times were rounded.
func Surely(age, behind int64) bool { return age != Never && age+Tick <= behind }

// within is the probability that a write of the given age is missing from a
// replica that is behind. The age is a difference of two rounded times. A write
// that the log puts before the read is taken to be before it: requests follow
// the writes that caused them, seldom the other way round.
func within(age, behind int64) float64 {
	if behind <= 0 || age < 0 {
		return 0
	}
	below := func(x float64) float64 { // chance that the rounding error is below x ticks
		switch {
		case x <= -1:
			return 0
		case x >= 1:
			return 1
		case x < 0:
			return (1 + x) * (1 + x) / 2
		}
		return 1 - (1-x)*(1-x)/2
	}
	before := below(float64(-age) / Tick)
	return max(0, below(float64(behind-age)/Tick)-before) / (1 - before)
}

// Expected is the probability that the read is stale under a lag.
func (a *Ages) Expected(behind int64) float64 {
	fresh := 1.0
	if a.AnyLikely != Never {
		fresh -= within(a.AnyLikely, behind)
	}
	for _, o := range a.Maybe {
		if Reaches(o.Age, behind) {
			fresh *= 1 - o.P*within(o.Age, behind)
		}
	}
	return 1 - fresh
}

// Scan computes the ages of every read, looking back no further than horizon.
func Scan(h *history.History, method Method, horizon int64) []Ages {
	byTable := map[int32][]int32{}
	type ut struct{ u, t int32 }
	byUser := map[ut][]int32{}
	last := map[int32][]int32{}
	var unknownWrites = map[int32][]int32{}
	for i := range h.Writes {
		w := &h.Writes[i]
		t := w.Table
		if method == Any {
			t = 0
		}
		byTable[t] = append(byTable[t], int32(i))
		if w.User == history.Unknown {
			unknownWrites[t] = append(unknownWrites[t], int32(i))
		} else {
			byUser[ut{w.User, t}] = append(byUser[ut{w.User, t}], int32(i))
			last[w.User] = append(last[w.User], int32(i))
		}
	}
	conflict := Conflict
	if method != Keys {
		conflict = func(*history.Ref, *history.Write) (Certainty, float64) { return Likely, 1 }
	}
	newest := func(list []int32, r *history.Read, ref *history.Ref, likely, possible *int64, a *Ages) {
		t := r.T
		i := sort.Search(len(list), func(i int) bool { return h.Writes[list[i]].T >= t+Tick })
		for i--; i >= 0; i-- {
			w := &h.Writes[list[i]]
			age := t - w.T
			if age >= horizon+Tick || age >= *likely {
				return
			}
			if after(w, r) {
				continue
			}
			c, p := conflict(ref, w)
			if age < 0 && c == Likely {
				c = Possible // the write may have come second
			}
			if c != None && a != nil {
				if age < *possible {
					a.By = list[i]
				}
				if c == Possible {
					n := len(a.Maybe)
					if n > 0 && a.Maybe[n-1].Age == age && a.Maybe[n-1].Table == w.Table {
						a.Maybe[n-1].P = max(a.Maybe[n-1].P, p)
					} else if n < maxMaybe {
						a.Maybe = append(a.Maybe, Odds{age, w.Table, p})
					}
				}
			}
			switch c {
			case Likely:
				*likely, *possible = age, min(*possible, age)
				return
			case Possible:
				*possible = min(*possible, age)
			}
		}
	}
	out := make([]Ages, len(h.Reads))
	for i := range h.Reads {
		r := &h.Reads[i]
		a := &out[i]
		*a = Ages{Never, Never, Never, Never, Never, -1, nil}
		if r.Pinned != 0 {
			continue
		}
		if r.User != history.Unknown {
			l := last[r.User]
			j := sort.Search(len(l), func(j int) bool { return h.Writes[l[j]].T >= r.T+Tick })
			for j--; j >= 0; j-- {
				if w := &h.Writes[l[j]]; !after(w, r) {
					a.Gap = max(0, r.T-w.T)
					break
				}
			}
		}
		for j := range r.Refs {
			ref := &r.Refs[j]
			t := ref.Table
			if method == Any {
				if j > 0 {
					break
				}
				t = 0
			}
			newest(byTable[t], r, ref, &a.AnyLikely, &a.AnyPossible, a)
			if r.User != history.Unknown {
				newest(byUser[ut{r.User, t}], r, ref, &a.OwnLikely, &a.OwnPossible, nil)
				if u := unknownWrites[t]; u != nil { // could be this user's
					ignored := a.OwnLikely
					newest(u, r, ref, &ignored, &a.OwnPossible, nil)
				}
			}
		}
		if r.User == history.Unknown {
			a.OwnPossible = a.AnyPossible
		}
	}
	return out
}

// Policy is a routing rule.
type Policy struct {
	Name   string // all, sticky or wait
	Window int64  // sticky: microseconds on the primary after a write
}

// Range is a count with its uncertainty: Low needs only the likely conflicts,
// High adds the possible ones.
type Range struct{ Low, High int }

func (r *Range) add(low, high bool) {
	if low {
		r.Low++
	}
	if low || high {
		r.High++
	}
}

// Result is the outcome of one policy under one lag model.
type Result struct {
	Policy     Policy
	Reads      int // reads judged, movable or not
	Movable    int // reads that may run on a replica at all
	Moved      int
	MovedCost  int64
	TotalCost  int64
	Expected   float64 // best estimate of Stale
	Stale      Range   // replica answer differs from the primary's
	Own        Range   // the user misses a write of their own
	Backwards  Range   // the user already saw the newer answer
	UsersOwn   Range   // distinct users who miss a write of their own
	Users      int
	Waits      Range // wait: reads that found the replica behind, one at a time or side by side
	WaitMedian int64
	WaitP99    int64
	ByQuery    map[int32]*QueryResult
}

// QueryResult is a Result for one query.
type QueryResult struct {
	Query    int32
	Reads    int
	Pinned   int
	PinWhy   int32
	Moved    int
	Cost     int64
	InTxn    int
	Stale    Range
	Expected float64
	Own      Range
	Unowned  int           // possibly own stale reads whose user is unknown
	By       map[int32]int // which writes got in the way, by query
	MaxStick int64         // the window that would have removed every own stale read
}

// Covered reports whether read i can be judged: far enough from the start of
// the log for earlier writes to be known, and inside the lag trace.
func Covered(h *history.History, m lag.Model, r *history.Read) (int64, bool) {
	s, ok := m.State(r.T)
	return s, ok && r.T-h.Start >= m.Max()
}

// Run replays one policy.
func Run(h *history.History, ages []Ages, m lag.Model, p Policy) *Result {
	res := &Result{Policy: p, ByQuery: map[int32]*QueryResult{}, TotalCost: h.Busy}
	type seenKey struct {
		user int32
		key  uint64
	}
	onPrimary := map[seenKey]int64{}
	usersAll, usersLow, usersHigh := map[int32]bool{}, map[int32]bool{}, map[int32]bool{}
	waitedFor := map[int32]int64{} // user -> commit an earlier read already waited for
	byTable := map[int32][]int32{}
	if p.Name == "sticky" { // the only policy that mixes servers
		for i := range h.Writes {
			byTable[h.Writes[i].Table] = append(byTable[h.Writes[i].Table], int32(i))
		}
	}
	var waits []int64
	for i := range h.Reads {
		r := &h.Reads[i]
		state, ok := Covered(h, m, r)
		if !ok {
			continue
		}
		res.Reads++
		q := res.ByQuery[r.Query]
		if q == nil {
			q = &QueryResult{Query: r.Query, By: map[int32]int{}}
			res.ByQuery[r.Query] = q
		}
		q.Reads++
		if r.InTxn {
			q.InTxn++
		}
		if r.Pinned != 0 {
			q.Pinned++
			q.PinWhy = r.Pinned
			continue
		}
		res.Movable++
		if r.User != history.Unknown {
			usersAll[r.User] = true
		}
		a := &ages[i]
		k := seenKey{r.User, r.Key}
		if p.Name == "sticky" && a.Gap < p.Window {
			onPrimary[k] = r.T
			continue
		}
		res.Moved++
		res.MovedCost += r.Dur
		q.Moved++
		q.Cost += r.Dur
		behind := r.T - state
		if p.Name == "wait" && a.Gap != Never && a.Gap < behind {
			// If the user sends one request at a time, only the first read after
			// a write waits. Requests sent side by side all do.
			commit := r.T - a.Gap
			first := waitedFor[r.User] != commit
			waitedFor[r.User] = commit
			res.Waits.add(first, true)
			if t, ok := m.CatchUp(commit, r.T); ok {
				if first {
					waits = append(waits, t-r.T)
				}
				if s, ok := m.State(t); ok {
					behind = min(r.T-s, a.Gap)
				} else {
					behind = a.Gap
				}
			}
		}
		stale := Reaches(a.AnyPossible, behind)
		res.Stale.add(Surely(a.AnyLikely, behind), stale)
		q.Stale.add(Surely(a.AnyLikely, behind), stale)
		if stale {
			e := a.Expected(behind)
			res.Expected += e
			q.Expected += e
		}
		if stale && a.By >= 0 {
			q.By[h.Writes[a.By].Query]++
		}
		// Waiting covers every write known to be the user's, whatever the clocks say.
		if Reaches(a.OwnPossible, behind) && !(p.Name == "wait" && a.OwnPossible >= a.Gap) {
			likely := Surely(a.OwnLikely, behind)
			res.Own.add(likely, true)
			q.Own.add(likely, true)
			usersHigh[r.User] = true
			if likely {
				usersLow[r.User] = true
			}
			if a.Gap != Never {
				q.MaxStick = max(q.MaxStick, a.Gap+1)
			} else {
				q.Unowned++
			}
		}
		if stale && r.User != history.Unknown {
			if seen, ok := onPrimary[k]; ok {
				c := hidden(h, byTable, r, r.T-behind, seen)
				res.Backwards.add(c == Likely, c != None)
			}
		}
	}
	delete(usersHigh, history.Unknown)
	res.Users, res.UsersOwn = len(usersAll), Range{len(usersLow), len(usersHigh)}
	sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
	if n := len(waits); n > 0 {
		res.WaitMedian, res.WaitP99 = waits[n/2], waits[n*99/100]
	}
	return res
}

// hidden looks for a write that the user has seen the effect of, at time seen, but
// that a replica showing the given state does not have.
func hidden(h *history.History, byTable map[int32][]int32, r *history.Read, state, seen int64) Certainty {
	best := None
	for j := range r.Refs {
		list := byTable[r.Refs[j].Table]
		i := sort.Search(len(list), func(i int) bool { return h.Writes[list[i]].T > seen })
		for i--; i >= 0 && h.Writes[list[i]].T > state; i-- {
			c, _ := Conflict(&r.Refs[j], &h.Writes[list[i]])
			if best = max(best, c); best == Likely {
				return Likely
			}
		}
	}
	return best
}

// SmallestWindow finds the shortest sticky window that keeps own stale reads at
// or below target, a share of the movable reads. ok is false if no window can,
// because the log does not say whose reads they are.
func SmallestWindow(h *history.History, ages []Ages, m lag.Model, target float64) (window int64, ok bool) {
	movable := 0
	var gaps []int64
	for i := range h.Reads {
		r := &h.Reads[i]
		state, in := Covered(h, m, r)
		if !in || r.Pinned != 0 {
			continue
		}
		movable++
		if Reaches(ages[i].OwnPossible, r.T-state) {
			gaps = append(gaps, ages[i].Gap)
		}
	}
	allowed := int(target * float64(movable))
	if len(gaps) <= allowed {
		return 0, true
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] > gaps[j] })
	if gaps[allowed] == Never {
		return 0, false
	}
	return roundUp(gaps[allowed] + 1), true
}

// roundUp gives two significant digits, in whole milliseconds.
func roundUp(us int64) int64 {
	step := int64(1000)
	for us/step >= 100 {
		step *= 10
	}
	return (us + step - 1) / step * step
}
