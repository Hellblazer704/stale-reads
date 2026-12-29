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
	Predicted int     `json:"predicted"` // reads predicted stale
	Hits      int     `json:"hits"`      // of those, how many were
	Missed    int     `json:"missed"`    // stale reads it called fresh
	Rate      float64 `json:"rate"`
	MeanErr   float64 `json:"mean_error"`  // over queries, in share of reads
	WorstErr  float64 `json:"worst_error"` // the largest of those
	WorstSQL  string  `json:"worst_query"`
}

// Comparison is the outcome of a validation run.
type Comparison struct {
	Observed  int            `json:"observed"` // reads that ran on both servers
	Matched   int            `json:"matched"`  // of those, found in the log and judged
	Failed    int            `json:"replica_errors"`
	Stale     int            `json:"stale"`
	Rate      float64        `json:"rate"`
	Queries   int            `json:"queries"` // with enough reads for a rate
	MinReads  int            `json:"min_reads"`
	Scores    []Score        `json:"scores"`
	MissedSQL map[string]int `json:"missed_by_query,omitempty"`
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
		n, stale int
		pred     [4]int
	}
	c := &Comparison{Observed: len(obs), MinReads: minReads, MissedSQL: map[string]int{}}
	c.Scores = []Score{{Name: "keys, likely only"}, {Name: "keys, likely or possible"},
		{Name: "same table written"}, {Name: "anything written"}}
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
		if best < 0 || h.Reads[best].Pinned != 0 {
			continue
		}
		r := &h.Reads[best]
		state, ok := Covered(h, m, r)
		if !ok {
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
		for i, p := range []bool{keys[best].AnyLikely < behind, keys[best].AnyPossible < behind,
			tables[best].AnyLikely < behind, any[best].AnyLikely < behind} {
			switch {
			case p:
				q.pred[i]++
				c.Scores[i].Predicted++
				if o.Differs {
					c.Scores[i].Hits++
				}
			case o.Differs:
				c.Scores[i].Missed++
				if i == 1 {
					c.MissedSQL[h.Queries[r.Query].SQL]++
				}
			}
		}
	}
	if c.Matched == 0 {
		return c
	}
	c.Rate = float64(c.Stale) / float64(c.Matched)
	for i := range c.Scores {
		s := &c.Scores[i]
		s.Rate = float64(s.Predicted) / float64(c.Matched)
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
			e := float64(q.pred[i]-q.stale) / float64(q.n)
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
