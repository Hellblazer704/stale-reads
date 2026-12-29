// Package report turns replay results into text, JSON and HTML.
package report

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Hellblazer704/stale-reads/internal/history"
	"github.com/Hellblazer704/stale-reads/internal/lag"
	"github.com/Hellblazer704/stale-reads/internal/pglog"
	"github.com/Hellblazer704/stale-reads/internal/predict"
)

// Options shapes a report.
type Options struct {
	Target     float64
	Stick      int64
	ShowSQL    bool
	Identity   string
	HasCatalog bool
}

// Span is a share between a low and a high estimate.
type Span struct {
	Low  float64 `json:"low"`
	High float64 `json:"high"`
}

// PolicyRow is one policy's outcome.
type PolicyRow struct {
	Name         string  `json:"policy"`
	WindowMS     float64 `json:"window_ms,omitempty"`
	MovedReads   float64 `json:"moved_reads"` // share of all reads
	MovedTime    float64 `json:"moved_time"`  // share of all statement time
	Stale        Span    `json:"stale"`       // shares of the movable reads, whether this policy moves them or not
	Expected     float64 `json:"stale_expected"`
	OwnMissing   Span    `json:"own_write_missing"`
	Backwards    Span    `json:"went_backwards"`
	UsersLow     int     `json:"users_low"`
	UsersHigh    int     `json:"users_high"`
	Waits        Span    `json:"waits"` // low: requests one at a time; high: side by side
	WaitMedianMS float64 `json:"wait_median_ms,omitempty"`
	WaitP99MS    float64 `json:"wait_p99_ms,omitempty"`
}

// SweepRow is the outcome of moving every read, for one constant lag.
type SweepRow struct {
	LagMS      float64 `json:"lag_ms"`
	Stale      Span    `json:"stale"`
	Expected   float64 `json:"stale_expected"`
	OwnMissing Span    `json:"own_write_missing"`
	WindowMS   float64 `json:"sticky_window_ms"` // -1 when no window works
}

// QueryRow is one query under "move everything".
type QueryRow struct {
	Fingerprint string   `json:"fingerprint"`
	SQL         string   `json:"sql,omitempty"`
	Tables      []string `json:"tables"`
	Reads       int      `json:"reads"`
	Time        float64  `json:"time"` // share of all statement time
	Stale       Span     `json:"stale"`
	Expected    float64  `json:"stale_expected"`
	After       string   `json:"after,omitempty"` // the write that gets in the way most often
	OwnMissing  Span     `json:"own_write_missing"`
	Verdict     string   `json:"verdict"` // move, stick, keep or unsure
	Why         string   `json:"why"`
	StickMS     float64  `json:"stick_ms,omitempty"`
}

// Report is everything the tool found.
type Report struct {
	Tool       string      `json:"tool"`
	Start      time.Time   `json:"log_start"`
	Seconds    float64     `json:"log_seconds"`
	Lag        string      `json:"lag"`
	Identity   string      `json:"user_identity"`
	Statements int         `json:"statements"`
	Judged     int         `json:"reads_judged"`
	Movable    int         `json:"reads_movable"`
	Users      int         `json:"users"`
	Target     float64     `json:"target"`
	Policies   []PolicyRow `json:"policies"`
	Sweep      []SweepRow  `json:"lag_sweep"`
	Queries    []QueryRow  `json:"queries"`
	Warnings   []string    `json:"warnings"`
}

func share(n, of int) float64 {
	if of == 0 {
		return 0
	}
	return float64(n) / float64(of)
}

func span(r predict.Range, of int) Span { return Span{share(r.Low, of), share(r.High, of)} }

var sweepLags = []time.Duration{time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second, 5 * time.Second, 30 * time.Second}

// Build runs every policy and gathers the results.
func Build(h *history.History, st pglog.Stats, m lag.Model, opt Options) (*Report, error) {
	length := h.End - h.Start
	if length <= m.Max() {
		return nil, fmt.Errorf("the log covers %s, which is not longer than the lag of %s: earlier writes are unknown, so nothing can be judged",
			dur(length), dur(m.Max()))
	}
	horizon := m.Max() + 1
	var lags []lag.Constant
	for _, l := range sweepLags {
		// The start of the log is blind for as long as the lag lasts.
		if c := lag.Constant(l.Microseconds()); int64(c) <= length/3 {
			lags = append(lags, c)
			horizon = max(horizon, int64(c)+1)
		}
	}
	ages := predict.Scan(h, predict.Keys, horizon)
	r := &Report{Tool: "stale-reads", Start: time.UnixMicro(h.Start).UTC(), Seconds: float64(length) / 1e6, Lag: m.String(),
		Identity: opt.Identity, Statements: h.Statements, Target: opt.Target}
	all := predict.Run(h, ages, m, predict.Policy{Name: "all"})
	if all.Movable == 0 {
		return nil, fmt.Errorf("none of the %d reads could run on a replica, or the lag trace does not overlap the log", all.Reads)
	}
	r.Judged, r.Movable, r.Users = all.Reads, all.Movable, all.Users
	window, ok := opt.Stick, true
	if window == 0 {
		window, ok = predict.SmallestWindow(h, ages, m, opt.Target)
	}
	r.Policies = append(r.Policies, row(all))
	if ok {
		r.Policies = append(r.Policies, row(predict.Run(h, ages, m, predict.Policy{Name: "sticky", Window: window})))
	} else {
		r.Warnings = append(r.Warnings, "No sticky window can meet the target, because some reads and writes do not show whose they are. Tag queries with a user (--user tag:KEY).")
	}
	r.Policies = append(r.Policies, row(predict.Run(h, ages, m, predict.Policy{Name: "wait"})))
	for _, l := range lags {
		res := predict.Run(h, ages, l, predict.Policy{Name: "all"})
		s := SweepRow{LagMS: float64(l) / 1000, Stale: span(res.Stale, res.Moved), Expected: res.Expected / float64(max(1, res.Moved)), OwnMissing: span(res.Own, res.Moved), WindowMS: -1}
		if w, ok := predict.SmallestWindow(h, ages, l, opt.Target); ok {
			s.WindowMS = float64(w) / 1000
		}
		r.Sweep = append(r.Sweep, s)
	}
	for _, q := range all.ByQuery {
		r.Queries = append(r.Queries, queryRow(h, q, all.TotalCost, opt))
	}
	sort.Slice(r.Queries, func(i, j int) bool {
		a, b := r.Queries[i], r.Queries[j]
		if a.Time != b.Time {
			return a.Time > b.Time
		}
		return a.Fingerprint < b.Fingerprint
	})
	r.warn(h, st, opt)
	return r, nil
}

func row(x *predict.Result) PolicyRow {
	return PolicyRow{Name: x.Policy.Name, WindowMS: float64(x.Policy.Window) / 1000,
		MovedReads: share(x.Moved, x.Reads), MovedTime: float64(x.MovedCost) / float64(max(1, x.TotalCost)),
		Stale: span(x.Stale, x.Movable), Expected: x.Expected / float64(max(1, x.Movable)), OwnMissing: span(x.Own, x.Movable), Backwards: span(x.Backwards, x.Movable),
		UsersLow: x.UsersOwn.Low, UsersHigh: x.UsersOwn.High,
		Waits: span(x.Waits, x.Moved), WaitMedianMS: float64(x.WaitMedian) / 1000, WaitP99MS: float64(x.WaitP99) / 1000}
}

// minReads is the evidence asked for before calling a query safe. With no stale
// read among n, the true rate can still be about 3/n (95% confidence).
const minReads = 100

func queryRow(h *history.History, q *predict.QueryResult, total int64, opt Options) QueryRow {
	x := h.Queries[q.Query]
	r := QueryRow{Fingerprint: x.Fingerprint, Tables: x.Tables, Reads: q.Reads, Time: float64(q.Cost) / float64(max(1, total)),
		Stale: span(q.Stale, q.Moved), Expected: q.Expected / float64(max(1, q.Moved)), OwnMissing: span(q.Own, q.Moved)}
	if opt.ShowSQL {
		r.SQL = x.SQL
	}
	most := 0
	for id, n := range q.By {
		w := h.Queries[id]
		name := w.Fingerprint + " " + strings.Join(w.Tables, ",")
		if opt.ShowSQL {
			name = w.SQL
		}
		if n > most || n == most && name < r.After {
			most, r.After = n, name
		}
	}
	switch {
	case q.Moved == 0:
		r.Verdict, r.Why = "keep", h.Pins[q.PinWhy]
	case q.Moved < minReads:
		r.Verdict, r.Why = "unsure", fmt.Sprintf("only %d movable reads in this log", q.Moved)
	case r.OwnMissing.High <= opt.Target:
		r.Verdict, r.Why = "move", "own writes are visible"
		if q.Stale.High > 0 {
			r.Why += ", though others' writes can arrive late"
		}
	case q.Unowned > 0:
		r.Verdict, r.Why = "unsure", "the log does not show whose reads these are, and some may miss the reader's own write"
	default:
		r.Verdict, r.Why = "stick", "users would miss their own writes"
		r.StickMS = float64(q.MaxStick+999) / 1000
	}
	if q.Pinned > 0 && q.Moved > 0 {
		r.Why += fmt.Sprintf("; %d of %d were pinned (%s)", q.Pinned, q.Reads, h.Pins[q.PinWhy])
	}
	return r
}

func (r *Report) warn(h *history.History, st pglog.Stats, opt Options) {
	add := func(s string, a ...any) { r.Warnings = append(r.Warnings, fmt.Sprintf(s, a...)) }
	if opt.Identity == "none" || opt.Identity == "" {
		add("Users are not told apart, so every write counts as the reader's own. This is the worst case; use --user to get the real figure.")
	}
	if opt.Identity == "session" {
		add("Each database session counts as one user. Behind a connection pool that is wrong: use --user tag:KEY or column:NAME.")
	}
	if h.Unattributed > 0 && opt.Identity != "none" {
		add("%d of %d reads do not show whose they are. They count towards the high estimate only.", h.Unattributed, len(h.Reads))
	}
	if !opt.HasCatalog {
		add("No --catalog given: writes hidden behind views, cascades and triggers are not seen.")
	}
	if h.GuessedTriggers {
		add("Some triggers use dynamic SQL; the tables they write are not counted.")
	}
	if opt.Identity != "none" && opt.Identity != "" && h.Users == 0 {
		add("--user %s matched nothing in this log.", opt.Identity)
	}
	if h.Opaque > 0 {
		add("%d CALL or DO statements may have written tables the log does not name.", h.Opaque)
	}
	if h.Unparsed > 0 {
		add("%d statements could not be parsed. They stay on the primary, and any writes in them are not counted.", h.Unparsed)
	}
	if st.NoDuration > 0 {
		add("%d statements have no duration; they count as instant.", st.NoDuration)
	}
	if st.BadLines > 0 {
		add("%d log lines could not be read.", st.BadLines)
	}
	if h.OpenTxns > 0 {
		add("%d transactions were still open when the log ended; their writes are ignored.", h.OpenTxns)
	}
}

func dur(us int64) string {
	return (time.Duration(us) * time.Microsecond).Round(time.Millisecond).String()
}

func pct(x float64) string {
	switch {
	case x == 0:
		return "0%"
	case x < 0.0001:
		return "<0.01%"
	case x < 0.1:
		return strconv.FormatFloat(x*100, 'f', 2, 64) + "%"
	}
	return strconv.FormatFloat(x*100, 'f', 1, 64) + "%"
}

func (s Span) String() string {
	if a, b := pct(s.Low), pct(s.High); a != b {
		return a + " to " + b
	}
	return pct(s.High)
}

func estimate(x float64, s Span) string {
	if s.Low == s.High {
		return pct(x)
	}
	return fmt.Sprintf("about %s (%s)", pct(x), s)
}

func msText(x float64) string {
	return (time.Duration(x*1000) * time.Microsecond).String()
}

// Label names a policy in words.
func (p PolicyRow) Label() string {
	switch p.Name {
	case "sticky":
		if p.WindowMS == 0 {
			return "stick to primary (no window needed)"
		}
		return "stick to primary " + msText(p.WindowMS) + " after a write"
	case "wait":
		return "wait for own write (LSN)"
	}
	return "move every read"
}

// WriteText prints the report for a terminal.
func (r *Report) WriteText(w io.Writer, top int) error {
	fmt.Fprintf(w, "%d statements over %s, replica lag %s\n", r.Statements, dur(int64(r.Seconds*1e6)), r.Lag)
	fmt.Fprintf(w, "%d of %d reads (%s) could run on a replica\n\n", r.Movable, r.Judged, pct(share(r.Movable, r.Judged)))
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "\t\tshare of the movable reads that")
	fmt.Fprintln(t, "POLICY\tTIME MOVED\tMISS OWN WRITE\tWENT BACKWARDS\tDIFFER FROM PRIMARY\tUSERS HIT")
	for _, p := range r.Policies {
		users := fmt.Sprintf("%d", p.UsersHigh)
		if p.UsersLow != p.UsersHigh {
			users = fmt.Sprintf("%d to %d", p.UsersLow, p.UsersHigh)
		}
		if r.Identity == "none" || r.Identity == "" {
			users = "?"
		} else {
			users += fmt.Sprintf(" of %d", r.Users)
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\n", p.Label(), pct(p.MovedTime), p.OwnMissing, p.Backwards, estimate(p.Expected, p.Stale), users)
	}
	t.Flush()
	for _, p := range r.Policies {
		if p.Name == "wait" {
			fmt.Fprintf(w, "\nWaiting: %s of moved reads find the replica behind (low if each user sends one request at a time). The first read after a write waits %s (median), %s (99th percentile).\n",
				p.Waits, msText(p.WaitMedianMS), msText(p.WaitP99MS))
		}
	}
	fmt.Fprintf(w, "\nIf the lag were constant, moving every read:\n")
	fmt.Fprintln(t, "LAG\tMISS OWN WRITE\tDIFFER FROM PRIMARY\tSTICKY WINDOW FOR "+pct(r.Target))
	for _, s := range r.Sweep {
		win := "none works"
		if s.WindowMS >= 0 {
			win = msText(s.WindowMS)
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", msText(s.LagMS), s.OwnMissing, estimate(s.Expected, s.Stale), win)
	}
	t.Flush()
	fmt.Fprintf(w, "\nQueries by time (all reads moved):\n")
	fmt.Fprintln(t, "VERDICT\tTIME\tREADS\tMISS OWN WRITE\tQUERY\tWHY")
	for i, q := range r.Queries {
		if i == top {
			break
		}
		name := q.Fingerprint + " " + strings.Join(q.Tables, ",")
		if q.SQL != "" {
			name = q.SQL
		}
		if len(name) > 70 {
			name = name[:67] + "..."
		}
		v := q.Verdict
		if v == "stick" {
			v = "stick " + msText(float64(int64(q.StickMS)))
		}
		fmt.Fprintf(t, "%s\t%s\t%d\t%s\t%s\t%s\n", v, pct(q.Time), q.Reads, q.OwnMissing, name, q.Why)
	}
	t.Flush()
	if len(r.Queries) > top {
		fmt.Fprintf(w, "... and %d more (--top)\n", len(r.Queries)-top)
	}
	if len(r.Warnings) > 0 {
		fmt.Fprintln(w)
	}
	for _, x := range r.Warnings {
		fmt.Fprintln(w, "note:", x)
	}
	return nil
}

// WriteRoutes prints the queries judged safe to move.
func (r *Report) WriteRoutes(w io.Writer) error {
	type route struct {
		Fingerprint string   `json:"fingerprint"`
		Tables      []string `json:"tables"`
		SQL         string   `json:"sql,omitempty"`
	}
	out := []route{}
	for _, q := range r.Queries {
		if q.Verdict == "move" {
			out = append(out, route{q.Fingerprint, q.Tables, q.SQL})
		}
	}
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(map[string]any{"lag": r.Lag, "target": r.Target, "safe_to_move": out})
}

// WriteComparison prints a validation.
func WriteComparison(w io.Writer, c *predict.Comparison, m lag.Model, byQuery bool) error {
	fmt.Fprintf(w, "%d reads ran on both servers; %d of them count (%d were in transactions that went on to write, %d came too early, %d failed on the replica).\nLag %s.\n",
		c.Observed, c.Matched, c.Pinned, c.Outside, c.Failed, m)
	fmt.Fprintf(w, "On the replica %d (%s) really returned something else.\n\n", c.Stale, pct(c.Rate))
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "PREDICTOR\tSTALE\tMISSED\tFALSE ALARMS\tMEAN ERROR\tWORST ERROR")
	for _, s := range c.Scores {
		fmt.Fprintf(t, "%s\t%s\t%.0f\t%.0f\t%.2f pp\t%.2f pp\n", s.Name, pct(s.Rate), s.Missed, s.Predicted-s.Hits, s.MeanErr*100, s.WorstErr*100)
	}
	t.Flush()
	fmt.Fprintf(w, "\nErrors are per query, over the %d queries with at least %d reads (pp = percentage points).\n", c.Queries, c.MinReads)
	if byQuery {
		fmt.Fprintln(w)
		fmt.Fprintln(t, "READS\tSTALE\tESTIMATE\tLOW\tHIGH\tTABLE\tMISSED\tQUERY")
		for _, q := range c.PerQuery {
			fmt.Fprintf(t, "%d\t%d\t%.1f\t%.0f\t%.0f\t%.0f\t%d\t%s\n", q.Reads, q.Stale, q.Said[0], q.Said[1], q.Said[2], q.Said[3], q.Missed, q.SQL)
		}
		t.Flush()
	}
	return nil
}
