// Command stale-reads answers, from a PostgreSQL query log, how many reads could
// move to a replica and how many of them would return old data.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Hellblazer704/stale-reads/internal/catalog"
	"github.com/Hellblazer704/stale-reads/internal/history"
	"github.com/Hellblazer704/stale-reads/internal/lag"
	"github.com/Hellblazer704/stale-reads/internal/pglog"
	"github.com/Hellblazer704/stale-reads/internal/predict"
	"github.com/Hellblazer704/stale-reads/internal/proxy"
	"github.com/Hellblazer704/stale-reads/internal/report"
	"github.com/Hellblazer704/stale-reads/internal/sqlscan"
)

const usage = `stale-reads: how many of your reads could move to a replica, and how many
users would see old data?

  stale-reads check    --db DSN                 is the database logging what is needed?
  stale-reads catalog  --db DSN > catalog.json  views, cascades and unique keys (names only)
  stale-reads analyze  [flags] LOG...           the answer
  stale-reads lag      --primary DSN --replica DSN --for 10m > lag.csv
  stale-reads proxy    --primary DSN --replica DSN   run each read on both, record differences
  stale-reads validate --observed observed.csv --lag-trace lag.csv LOG...

Run "stale-reads COMMAND -h" for the flags of a command.
`

// version is set by the release build.
var version string

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "stale-reads:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out, errOut io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(errOut, usage)
		return flag.ErrHelp
	}
	switch args[0] {
	case "analyze":
		return analyze(args[1:], out, errOut)
	case "check":
		return check(ctx, args[1:], out)
	case "catalog":
		return saveCatalog(ctx, args[1:], out, errOut)
	case "lag":
		return recordLag(ctx, args[1:], out, errOut)
	case "proxy":
		return runProxy(ctx, args[1:], errOut)
	case "validate":
		return validate(args[1:], out, errOut)
	case "version", "--version":
		v := version
		if bi, ok := debug.ReadBuildInfo(); v == "" && ok {
			v = bi.Main.Version
		}
		fmt.Fprintln(out, "stale-reads", v)
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q; try stale-reads help", args[0])
}

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, strings.Split(s, ",")...); return nil }
func (l list) set() map[string]bool {
	m := map[string]bool{}
	for _, s := range l {
		m[s] = true
	}
	return m
}

// logFlags are shared by the commands that read a log.
type logFlags struct {
	catalog, identity    string
	allow, skipApps, dbs list
}

func (l *logFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&l.catalog, "catalog", "", "catalog JSON from `stale-reads catalog`; without it views, cascades and triggers go unseen")
	fs.StringVar(&l.identity, "user", "none", "how to tell users apart: none (treat everyone as one user, the worst case), session, app (application_name), tag:KEY (sqlcommenter comment) or column:NAME (such as column:user_id)")
	fs.Var(&l.allow, "allow-function", "user functions that only read, comma separated")
	fs.Var(&l.skipApps, "skip-app", "application names to leave out")
	fs.Var(&l.dbs, "database", "databases to include (default all)")
}

func (l *logFlags) load(files []string, errOut io.Writer) (*history.History, *pglog.Reader, error) {
	if len(files) == 0 {
		return nil, nil, errors.New("name at least one log file (jsonlog or csvlog, .gz allowed, - for standard input)")
	}
	opt := history.Options{AllowFns: l.allow.set(), Identity: l.identity, SkipApps: l.skipApps.set(), Databases: l.dbs.set()}
	if l.catalog != "" {
		c, err := catalog.ReadFile(l.catalog)
		if err != nil {
			return nil, nil, err
		}
		opt.Catalog = c
	}
	r, err := pglog.ReadFiles(files)
	if err != nil {
		return nil, nil, err
	}
	h, err := history.Build(r.Entries, opt)
	r.Entries = nil
	if err != nil {
		return nil, nil, err
	}
	if len(h.Reads) == 0 {
		return nil, nil, errors.New("the log holds no SELECT statements")
	}
	return h, r, nil
}

func analyze(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("analyze", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var l logFlags
	l.register(fs)
	lagFixed := fs.Duration("lag", time.Second, "replica lag to assume")
	trace := fs.String("lag-trace", "", "measured lag from `stale-reads lag`, instead of --lag")
	target := fs.Float64("target", 0.001, "largest acceptable share of reads that miss the user's own write")
	stick := fs.Duration("stick", 0, "sticky window to evaluate (default: the smallest that meets --target)")
	showSQL := fs.Bool("show-sql", false, "print query text, with literals removed")
	asJSON := fs.Bool("json", false, "print JSON")
	html := fs.String("html", "", "also write an HTML report to this file")
	routes := fs.String("routes", "", "also write the list of queries that are safe to move, as JSON")
	top := fs.Int("top", 15, "queries to list")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *lagFixed < 0 || *target < 0 || *target >= 1 {
		return errors.New("--lag must not be negative, and --target must be between 0 and 1")
	}
	h, rd, err := l.load(fs.Args(), errOut)
	if err != nil {
		return err
	}
	var m lag.Model = lag.Constant(lagFixed.Microseconds())
	if *trace != "" {
		if m, err = lag.ReadFile(*trace); err != nil {
			return err
		}
	}
	rep, err := report.Build(h, rd.Stats, m, report.Options{Target: *target, Stick: stick.Microseconds(), ShowSQL: *showSQL,
		Identity: l.identity, HasCatalog: l.catalog != ""})
	if err != nil {
		return err
	}
	if *routes != "" {
		if err := writeFile(*routes, rep.WriteRoutes); err != nil {
			return err
		}
	}
	if *html != "" {
		if err := writeFile(*html, rep.WriteHTML); err != nil {
			return err
		}
	}
	if *asJSON {
		return writeJSON(out, rep)
	}
	return rep.WriteText(out, *top)
}

func writeJSON(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

func writeFile(path string, f func(io.Writer) error) error {
	o, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := f(o); err != nil {
		o.Close()
		return err
	}
	return o.Close()
}

func check(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	db := fs.String("db", "", "connection string")
	if err := fs.Parse(args); err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, *db)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	get := func(name string) string {
		var v string
		if conn.QueryRow(ctx, "select coalesce(current_setting($1, true), '')", name).Scan(&v) != nil {
			return ""
		}
		return v
	}
	type want struct {
		name, need string
		ok         func(string) bool
	}
	bad := 0
	for _, w := range []want{
		{"logging_collector", "on (needs a restart)", func(v string) bool { return v == "on" }},
		{"log_destination", "jsonlog (PostgreSQL 15+) or csvlog", func(v string) bool { return strings.Contains(v, "jsonlog") || strings.Contains(v, "csvlog") }},
		{"log_min_duration_statement", "0, so that every statement is logged", func(v string) bool { return v == "0" }},
		{"log_parameter_max_length", "-1, so that key values are complete", func(v string) bool { return v == "-1" }},
	} {
		v := get(w.name)
		mark := "ok  "
		if !w.ok(v) {
			mark = "FIX "
			bad++
		}
		fmt.Fprintf(out, "%s %-28s %-20s need: %s\n", mark, w.name, v, w.need)
	}
	fmt.Fprintf(out, "     current log file: ")
	var f *string
	if conn.QueryRow(ctx, "select pg_current_logfile()").Scan(&f) == nil && f != nil {
		fmt.Fprintln(out, *f)
	} else {
		fmt.Fprintln(out, "unknown (needs the pg_monitor role)")
	}
	if bad > 0 {
		fmt.Fprint(out, `
Logging every statement costs time and disk, so turn it on for a short window:
  ALTER SYSTEM SET log_destination = 'jsonlog';
  ALTER SYSTEM SET log_min_duration_statement = 0;
  SELECT pg_reload_conf();
and afterwards ALTER SYSTEM RESET both, then reload again.
`)
		return fmt.Errorf("%d setting(s) to change", bad)
	}
	return nil
}

func saveCatalog(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("catalog", flag.ContinueOnError)
	db := fs.String("db", "", "connection string")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := loadCatalog(ctx, *db)
	if err != nil {
		return err
	}
	if n := c.Unanalyzed(); n > 0 {
		fmt.Fprintf(errOut, "note: %d tables have no planner statistics; run ANALYZE for better estimates\n", n)
	}
	return writeJSON(out, c)
}

func loadCatalog(ctx context.Context, dsn string) (*catalog.Catalog, error) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(ctx)
	return catalog.Load(ctx, conn)
}

func now() int64 { return time.Now().UnixMicro() }

func recordLag(ctx context.Context, args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("lag", flag.ContinueOnError)
	p := fs.String("primary", "", "connection string of the primary")
	r := fs.String("replica", "", "connection string of the replica")
	every := fs.Duration("every", 20*time.Millisecond, "sampling interval")
	length := fs.Duration("for", 0, "how long to record (default: until interrupted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *length > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *length)
		defer cancel()
	}
	tr, err := lag.Record(ctx, *p, *r, *every, now)
	if tr != nil && len(tr.T) > 0 {
		fmt.Fprintf(errOut, "%d samples: %s\n", len(tr.T), tr)
		if werr := tr.Write(out); werr != nil {
			return werr
		}
	}
	return err
}

func runProxy(ctx context.Context, args []string, errOut io.Writer) error {
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	p := fs.String("primary", "", "connection string of the primary")
	r := fs.String("replica", "", "connection string of the replica")
	listen := fs.String("listen", "127.0.0.1:6543", "address for the application to connect to")
	obsPath := fs.String("observed", "observed.csv", "where to write the comparisons")
	lagPath := fs.String("lag-trace", "lag.csv", "where to write the measured lag")
	catPath := fs.String("catalog", "", "where to write the catalog (optional)")
	every := fs.Duration("every", 5*time.Millisecond, "lag sampling interval")
	verbose := fs.Bool("v", false, "log replica errors")
	var allow list
	fs.Var(&allow, "allow-function", "user functions that only read, comma separated")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pc, err := pgconn.ParseConfig(*p)
	if err != nil {
		return err
	}
	cat, err := loadCatalog(ctx, *p)
	if err != nil {
		return fmt.Errorf("primary: %w", err)
	}
	if *catPath != "" {
		if err := writeFile(*catPath, func(w io.Writer) error { return writeJSON(w, cat) }); err != nil {
			return err
		}
	}
	addr := fmt.Sprintf("%s:%d", pc.Host, pc.Port)
	if strings.HasPrefix(pc.Host, "/") {
		addr = fmt.Sprintf("%s/.s.PGSQL.%d", pc.Host, pc.Port)
	}
	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(errOut, &slog.HandlerOptions{Level: level}))
	var mu sync.Mutex
	var obs []proxy.Observation
	px, err := proxy.Start(ctx, proxy.Config{Listen: *listen, Primary: addr, Replica: *r, Log: log,
		Options: sqlscan.Options{Schema: cat, AllowFns: allow.set()},
		Observe: func(o proxy.Observation) { mu.Lock(); obs = append(obs, o); mu.Unlock() }})
	if err != nil {
		return err
	}
	log.Info("listening", "addr", px.Addr().String())
	tr, err := lag.Record(ctx, withApp(*p), withApp(*r), *every, now)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	sort.SliceStable(obs, func(i, j int) bool { return obs[i].T < obs[j].T })
	log.Info("done", "compared", px.Compared.Load(), "differed", px.Differed.Load(),
		"replica_errors", px.Errors.Load(), "pipelined_not_checked", px.Skipped.Load(), "lag", tr.String())
	if err := writeFile(*obsPath, func(w io.Writer) error { return proxy.WriteCSV(w, obs) }); err != nil {
		return err
	}
	return writeFile(*lagPath, tr.Write)
}

// withApp labels our own connections, so that a log analysis can skip them.
func withApp(dsn string) string {
	if strings.Contains(dsn, "application_name") {
		return dsn
	}
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		sep := "?"
		if strings.Contains(dsn, "?") {
			sep = "&"
		}
		return dsn + sep + "application_name=stale-reads"
	}
	return dsn + " application_name=stale-reads"
}

func validate(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(errOut)
	var l logFlags
	l.register(fs)
	observed := fs.String("observed", "observed.csv", "comparisons from `stale-reads proxy`")
	trace := fs.String("lag-trace", "", "measured lag from the same run")
	fixed := fs.Duration("lag", 0, "a constant lag to predict with, instead of --lag-trace")
	limit := fs.Float64("max-mean-error", 1, "fail if the best estimate's mean error exceeds this share, for use in CI")
	byQuery := fs.Bool("queries", false, "list every query")
	minReads := fs.Int("min-reads", 30, "leave queries with fewer reads out of the per-query errors")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	l.skipApps = append(l.skipApps, "stale-reads")
	var m lag.Model = lag.Constant(fixed.Microseconds())
	if *trace != "" {
		tr, err := lag.ReadFile(*trace)
		if err != nil {
			return err
		}
		m = tr
	}
	obs, err := proxy.ReadCSV(*observed)
	if err != nil {
		return err
	}
	h, _, err := l.load(fs.Args(), errOut)
	if err != nil {
		return err
	}
	c := predict.Compare(h, obs, m, *minReads)
	if c.Matched == 0 {
		return errors.New("no observation matches the log; are they from the same run?")
	}
	if *asJSON {
		return writeJSON(out, c)
	}
	if err := report.WriteComparison(out, c, m, *byQuery); err != nil {
		return err
	}
	if e := c.Scores[0].MeanErr; e > *limit {
		return fmt.Errorf("mean error %.2f pp is above --max-mean-error", e*100)
	}
	return nil
}
