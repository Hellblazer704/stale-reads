// Package lag describes how far a replica trails its primary over time.
package lag

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Model tells which past moment of the primary a replica shows. Times are Unix
// microseconds.
type Model interface {
	// State returns the primary time whose commits are all visible at t.
	// ok is false when the model does not cover t.
	State(t int64) (s int64, ok bool)
	// CatchUp returns the first time at or after t when State reaches c.
	CatchUp(c, t int64) (int64, bool)
	// Max is the largest lag, used to size the warm-up.
	Max() int64
	String() string
}

// Constant is a fixed lag.
type Constant int64

// State implements Model.
func (c Constant) State(t int64) (int64, bool) { return t - int64(c), true }

// CatchUp implements Model.
func (c Constant) CatchUp(commit, t int64) (int64, bool) { return max(t, commit+int64(c)), true }

// Max implements Model.
func (c Constant) Max() int64 { return int64(c) }

func (c Constant) String() string {
	return "constant " + (time.Duration(c) * time.Microsecond).String()
}

// Trace is a measured series.
type Trace struct {
	T, S []int64 // at T[i] the replica showed the primary as of S[i]; both ascending
}

// Add appends a sample. A replica never un-applies a commit, so S cannot fall.
func (tr *Trace) Add(t, s int64) {
	if n := len(tr.T); n > 0 {
		if t <= tr.T[n-1] {
			return
		}
		s = max(s, tr.S[n-1])
	}
	tr.T, tr.S = append(tr.T, t), append(tr.S, min(s, t))
}

// State implements Model.
func (tr *Trace) State(t int64) (int64, bool) {
	i := sort.Search(len(tr.T), func(i int) bool { return tr.T[i] > t })
	if i == 0 || i == len(tr.T) {
		return 0, false
	}
	// Between samples the replica may have advanced to anywhere up to the next
	// one; a straight line is the middle guess.
	f := float64(t-tr.T[i-1]) / float64(tr.T[i]-tr.T[i-1])
	return tr.S[i-1] + int64(f*float64(tr.S[i]-tr.S[i-1])), true
}

// CatchUp implements Model.
func (tr *Trace) CatchUp(c, t int64) (int64, bool) {
	if s, ok := tr.State(t); ok && s >= c {
		return t, true
	}
	i := sort.Search(len(tr.S), func(i int) bool { return tr.S[i] >= c })
	if i == len(tr.S) {
		return 0, false
	}
	return max(t, tr.T[i]), true
}

// Max implements Model.
func (tr *Trace) Max() int64 {
	m := int64(0)
	for i := range tr.T {
		m = max(m, tr.T[i]-tr.S[i])
	}
	return m
}

// Quantile returns a lag quantile over the samples.
func (tr *Trace) Quantile(q float64) int64 {
	if len(tr.T) == 0 {
		return 0
	}
	l := make([]int64, len(tr.T))
	for i := range l {
		l[i] = tr.T[i] - tr.S[i]
	}
	sort.Slice(l, func(i, j int) bool { return l[i] < l[j] })
	return l[int(q*float64(len(l)-1))]
}

func ms(us int64) string { return strconv.FormatFloat(float64(us)/1000, 'f', -1, 64) + "ms" }

func (tr *Trace) String() string {
	return fmt.Sprintf("measured, median %s, 99th percentile %s, worst %s", ms(tr.Quantile(.5)), ms(tr.Quantile(.99)), ms(tr.Max()))
}

// Write saves the trace as CSV.
func (tr *Trace) Write(w io.Writer) error {
	b := bufio.NewWriter(w)
	fmt.Fprintln(b, "unix_seconds,lag_seconds")
	for i := range tr.T {
		fmt.Fprintf(b, "%.6f,%.6f\n", float64(tr.T[i])/1e6, float64(tr.T[i]-tr.S[i])/1e6)
	}
	return b.Flush()
}

func micros(s string) (int64, error) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return int64(f*1e6 + .5), err
}

// ReadFile loads a trace saved by Write, or made by other means.
func ReadFile(path string) (*Trace, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := &Trace{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		a, b, ok := strings.Cut(sc.Text(), ",")
		t, err1 := micros(a)
		l, err2 := micros(b)
		if !ok || err1 != nil || err2 != nil || l < 0 {
			if n == 1 || strings.TrimSpace(sc.Text()) == "" {
				continue
			}
			return nil, fmt.Errorf("%s:%d: want unix_seconds,lag_seconds", path, n)
		}
		tr.Add(t, t-l)
	}
	if len(tr.T) < 2 {
		return nil, errors.New(path + ": a lag trace needs at least two samples")
	}
	return tr, sc.Err()
}

// Record samples both servers until the context ends. It asks the replica how
// far it has replayed, and looks up when the primary was at that position, so an
// idle primary shows no lag and the two clocks need not agree.
func Record(ctx context.Context, primaryDSN, replicaDSN string, every time.Duration, now func() int64) (*Trace, error) {
	bg := context.Background()
	p, err := pgx.Connect(ctx, primaryDSN)
	if err != nil {
		return nil, fmt.Errorf("primary: %w", err)
	}
	defer p.Close(bg)
	p2, err := pgx.Connect(ctx, primaryDSN) // a connection serves one goroutine
	if err != nil {
		return nil, fmt.Errorf("primary: %w", err)
	}
	defer p2.Close(bg)
	r, err := pgx.Connect(ctx, replicaDSN)
	if err != nil {
		return nil, fmt.Errorf("replica: %w", err)
	}
	defer r.Close(bg)
	var standby bool
	if err := r.QueryRow(ctx, "select pg_is_in_recovery()").Scan(&standby); err != nil {
		return nil, err
	}
	if !standby {
		return nil, errors.New("replica: the server is not in recovery, so it is not a replica")
	}
	type point struct{ t, lsn int64 }
	var mu = make(chan struct{}, 1)
	var hist []point
	fail := make(chan error, 1)
	go func() { // the primary's positions over time
		for ctx.Err() == nil {
			var lsn int64
			before := now()
			if err := p.QueryRow(ctx, "select (pg_current_wal_flush_lsn() - '0/0')::bigint").Scan(&lsn); err != nil {
				if ctx.Err() == nil {
					fail <- fmt.Errorf("primary: %w", err)
				}
				return
			}
			mu <- struct{}{}
			hist = append(hist, point{before, lsn})
			<-mu
			sleep(ctx, every)
		}
	}()
	tr := &Trace{}
	for ctx.Err() == nil {
		select {
		case err := <-fail:
			return tr, err
		default:
		}
		var lsn int64
		before := now()
		if err := r.QueryRow(ctx, "select (coalesce(pg_last_wal_replay_lsn(), '0/0') - '0/0')::bigint").Scan(&lsn); err != nil {
			if ctx.Err() != nil {
				break
			}
			return tr, fmt.Errorf("replica: %w", err)
		}
		t := (before + now()) / 2
		mu <- struct{}{}
		// The newest primary sample whose position the replica has reached.
		i := sort.Search(len(hist), func(i int) bool { return hist[i].lsn > lsn })
		caughtUp := i == len(hist) && i > 0
		if !caughtUp && i > 0 {
			// The replica is somewhere between two samples of the primary.
			a, b := hist[i-1], hist[i]
			tr.Add(t, a.t+(b.t-a.t)*(lsn-a.lsn)/max(1, b.lsn-a.lsn))
			hist = hist[i-1:]
		}
		<-mu
		if caughtUp {
			// The primary samples are too far apart to show a lag this small, so
			// time one position from the primary to the replica.
			if err := ping(ctx, p2, r, tr, every, now); err != nil && ctx.Err() == nil {
				return tr, err
			}
		}
		sleep(ctx, every)
	}
	return tr, nil
}

// ping asks the primary for its position, then asks the replica until it has got
// there, or until the regular samples can take over.
func ping(ctx context.Context, p, r *pgx.Conn, tr *Trace, patience time.Duration, now func() int64) error {
	var target, lsn int64
	before := now()
	if err := p.QueryRow(ctx, "select (pg_current_wal_flush_lsn() - '0/0')::bigint").Scan(&target); err != nil {
		return fmt.Errorf("primary: %w", err)
	}
	start := now()
	for ctx.Err() == nil && now()-start < patience.Microseconds() {
		ask := now()
		if err := r.QueryRow(ctx, "select (coalesce(pg_last_wal_replay_lsn(), '0/0') - '0/0')::bigint").Scan(&lsn); err != nil {
			return fmt.Errorf("replica: %w", err)
		}
		if lsn >= target {
			// Both readings were taken at some point during their round trips.
			tr.Add((ask+now())/2, (before+start)/2)
			return nil
		}
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
