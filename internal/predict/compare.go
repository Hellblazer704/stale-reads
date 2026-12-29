package predict

import (
	"sort"

	"github.com/Hellblazer704/stale-reads/internal/history"
	"github.com/Hellblazer704/stale-reads/internal/lag"
	"github.com/Hellblazer704/stale-reads/internal/proxy"
)

// Score says how well one way of predicting matched what a real replica did.
type Score struct {
	Name      string  `json:"name"`
	Predicted float64 `json:"predicted"` // reads predicted stale
	Hits      float64 `json:"hits"`      // of those, how many were
	Missed    float64 `json:"missed"`    // stale reads it called fresh
	Rate      float64 `json:"rate"`
	MeanErr   float64 `json:"mean_error"`  // over queries, in share of reads
	WorstErr  float64 `json:"worst_error"` // the largest of those
	WorstSQL  string  `json:"worst_query"`
}

// Comparison is the outcome of a validation run.
type Comparison struct {
	Observed int          `json:"observed"`     // reads that ran on both servers
	Matched  int          `json:"matched"`      // of those, found in the log and judged
	Pinned   int          `json:"later_pinned"` // their transaction went on to write
	Outside  int          `json:"outside"`      // too early, or outside the lag trace
	Failed   int          `json:"replica_errors"`
	Stale    int          `json:"stale"`
	Rate     float64      `json:"rate"`
	Queries  int          `json:"queries"` // with enough reads for a rate
	MinReads int          `json:"min_reads"`
	Scores   []Score      `json:"scores"`
	PerQuery []QueryScore `json:"per_query"`
}

// QueryScore holds one query's counts: what happened, and what each predictor
// said, in the order of Scores.
type QueryScore struct {
	SQL    string     `json:"sql"`
	Reads  int        `json:"reads"`
	Stale  int        `json:"stale"`
	Said   [5]float64 `json:"predicted"`
	Missed int        `json:"missed"` // by "likely or possible"
}

// Compare lines up observations with predictions, read by read.
func Compare(h *history.History, obs []proxy.Observation, m lag.Model, minReads int) *Comparison {
	type key struct{ pid, seq int }
	index := map[key][]int{}
	for i := range h.Reads {
		r := &h.Reads[i]
		k := key{h.PIDs[r.Session], int(r.Seq)}
		index[k] = append(index[k], i)
	}
	horizon := m.Max() + 1
	keys, tables, any := Scan(h, Keys, horizon), Scan(h, Tables, horizon), Scan(h, Any, horizon)
	type tally struct {
		n, stale, missed int
		pred             [5]float64
	}
	c := &Comparison{Observed: len(obs), MinReads: minReads}
	c.Scores = []Score{{Name: "best estimate"}, {Name: "low (likely only)"}, {Name: "high (likely or possible)"},
		{Name: "baseline: same table written"}, {Name: "baseline: anything written"}}
	per := map[int32]*tally{}
	for _, o := range obs {
		if o.Failed {
			c.Failed++
			continue
		}
		best, gap := -1, int64(2e6) // process ids are reused, so the time must agree too
		for _, i := range index[key{o.PID, o.Seq}] {
			if d := abs(h.Reads[i].T - o.T); d < gap {
				best, gap = i, d
			}
		}
		if best < 0 {
			continue
		}
		if h.Reads[best].Pinned != 0 {
			c.Pinned++
			continue
		}
		r := &h.Reads[best]
		state, ok := Covered(h, m, r)
		if !ok {
			c.Outside++
			continue
		}
		behind := r.T - state
		c.Matched++
		q := per[r.Query]
		if q == nil {
			q = &tally{}
			per[r.Query] = q
		}
		q.n++
		if o.Differs {
			q.stale++
			c.Stale++
		}
		yes := func(age int64) float64 {
			if age < behind {
				return 1
			}
			return 0
		}
		low, high := 0.0, 0.0
		if Surely(keys[best].AnyLikely, behind) {
			low = 1
		}
		if Reaches(keys[best].AnyPossible, behind) {
			high = 1
		}
		for i, p := range []float64{keys[best].Expected(behind), low, high,
			yes(tables[best].AnyLikely), yes(any[best].AnyLikely)} {
			q.pred[i] += p
			c.Scores[i].Predicted += p
			if o.Differs {
				c.Scores[i].Hits += p
				c.Scores[i].Missed += 1 - p
				if i == 2 && p == 0 {
					q.missed++
				}
			}
		}
	}
	if c.Matched == 0 {
		return c
	}
	for id, q := range per {
		c.PerQuery = append(c.PerQuery, QueryScore{h.Queries[id].SQL, q.n, q.stale, q.pred, q.missed})
	}
	sort.Slice(c.PerQuery, func(i, j int) bool {
		a, b := c.PerQuery[i], c.PerQuery[j]
		return a.Reads > b.Reads || a.Reads == b.Reads && a.SQL < b.SQL
	})
	c.Rate = float64(c.Stale) / float64(c.Matched)
	for i := range c.Scores {
		s := &c.Scores[i]
		s.Rate = s.Predicted / float64(c.Matched)
		n := 0
		var ids []int32
		for id := range per {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(a, b int) bool { return ids[a] < ids[b] })
		for _, id := range ids {
			q := per[id]
			if q.n < minReads {
				continue
			}
			n++
			e := (q.pred[i] - float64(q.stale)) / float64(q.n)
			if e < 0 {
				e = -e
			}
			s.MeanErr += e
			if e > s.WorstErr {
				s.WorstErr, s.WorstSQL = e, h.Queries[id].SQL
			}
		}
		if n > 0 {
			s.MeanErr /= float64(n)
		}
		c.Queries = n
	}
	return c
}

func abs(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}
