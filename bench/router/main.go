// Command router is a small application with a real router in it. Under each
// policy a read goes to one server only, as it would in production, and the
// client itself notices when it gets an answer older than its own last write, or
// older than one it has already seen. It knows nothing of the predictor.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type user struct {
	sync.Mutex
	wrote   map[int]int64 // document -> version this user last wrote
	seen    map[int]int64 // document -> newest version this user has read
	lastEnd time.Time
	lsn     string
}

const perFolder = 5

func main() {
	primary := flag.String("primary", "", "connection string")
	replica := flag.String("replica", "", "connection string")
	policy := flag.String("policy", "primary", "primary, all, sticky or wait")
	window := flag.Duration("window", 0, "sticky window")
	seed := flag.Uint64("seed", 1, "random seed")
	length := flag.Duration("for", 12*time.Second, "how long to run")
	workers := flag.Int("workers", 24, "concurrent requests")
	users := flag.Int("users", 60, "users")
	docs := flag.Int("docs", 150, "documents")
	flag.Parse()
	ctx := context.Background()
	open := func(dsn string) *pgxpool.Pool {
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			log.Fatal(err)
		}
		cfg.MaxConns = int32(*workers) + 4
		cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec // the user tag makes every text different
		p, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			log.Fatal(err)
		}
		return p
	}
	pri, rep := open(*primary), open(*replica)
	tokens := open(*primary + " application_name=router") // left out of the log analysis
	for _, sql := range []string{"drop table if exists docs", "create table docs(folder int, slot int, version bigint not null, primary key(folder, slot))",
		fmt.Sprintf("insert into docs select i/%d, i%%%d, 0 from generate_series(0,%d) i", perFolder, perFolder, *docs-1), "analyze docs"} {
		if _, err := tokens.Exec(ctx, sql); err != nil {
			log.Fatal(err)
		}
	}
	for { // the replica must have the table before anyone reads it
		var n int
		if rep.QueryRow(ctx, "select count(*) from docs where version = 0").Scan(&n) == nil && n == *docs {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	people := make([]*user, *users)
	for i := range people {
		people[i] = &user{wrote: map[int]int64{}, seen: map[int]int64{}}
	}
	var mu sync.Mutex
	var reads, moved, own, back int
	var waits []float64
	end := time.Now().Add(*length)
	var wg sync.WaitGroup
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(*seed, uint64(w)))
			for time.Now().Before(end) {
				id := rng.IntN(*users)
				u := people[id]
				u.Lock() // one request at a time per user
				tag := fmt.Sprintf(" /*user='%d'*/", id)
				favourite := (id*7 + rng.IntN(3)) % *docs
				doc := favourite
				if rng.IntN(3) == 0 {
					doc = rng.IntN(*docs)
				}
				if rng.IntN(5) == 0 {
					var v int64
					if err := pri.QueryRow(ctx, "update docs set version = version + 1 where folder = $1 and slot = $2 returning version"+tag, doc/perFolder, doc%perFolder).Scan(&v); err != nil {
						log.Fatal(err)
					}
					u.wrote[doc], u.lastEnd = v, time.Now()
					if *policy == "wait" {
						if err := tokens.QueryRow(ctx, "select pg_current_wal_flush_lsn()::text").Scan(&u.lsn); err != nil {
							log.Fatal(err)
						}
					}
				} else {
					db, toReplica := pri, false
					waited := 0.0
					switch *policy {
					case "all":
						toReplica = true
					case "sticky":
						toReplica = time.Since(u.lastEnd) >= *window
					case "wait":
						toReplica = true
						start := time.Now()
						for u.lsn != "" {
							var ok bool
							if err := rep.QueryRow(ctx, "select pg_last_wal_replay_lsn() >= $1::text::pg_lsn", u.lsn).Scan(&ok); err != nil {
								log.Fatal(err)
							}
							if ok {
								u.lsn = ""
								break
							}
							time.Sleep(time.Millisecond)
							waited = float64(time.Since(start).Microseconds()) / 1000
						}
					}
					if toReplica {
						db = rep
					}
					// One document, or the folder it is in: two views of the same row.
					sql, args := "select folder, slot, version from docs where folder = $1 and slot = $2", []any{doc / perFolder, doc % perFolder}
					if rng.IntN(3) == 0 {
						sql, args = "select folder, slot, version from docs where folder = $1", args[:1]
					}
					rows, err := db.Query(ctx, sql+tag, args...)
					if err != nil {
						log.Fatal(err)
					}
					missesOwn, older := false, false
					var folder, slot int
					var v int64
					_, err = pgx.ForEachRow(rows, []any{&folder, &slot, &v}, func() error {
						d := folder*perFolder + slot
						missesOwn = missesOwn || v < u.wrote[d]
						older = older || v < u.seen[d]
						u.seen[d] = max(u.seen[d], v)
						return nil
					})
					if err != nil {
						log.Fatal(err)
					}
					mu.Lock()
					reads++
					if toReplica {
						moved++
					}
					if missesOwn {
						own++
					}
					if older {
						back++
					}
					if waited > 0 {
						waits = append(waits, waited)
					}
					mu.Unlock()
				}
				u.Unlock()
				time.Sleep(time.Duration(rng.ExpFloat64() * float64(12*time.Millisecond)))
			}
		}()
	}
	wg.Wait()
	sort.Float64s(waits)
	out := map[string]any{"policy": *policy, "window_ms": float64(window.Microseconds()) / 1000, "reads": reads,
		"moved": share(moved, reads), "own": share(own, reads), "backwards": share(back, reads), "waits": share(len(waits), reads)}
	if n := len(waits); n > 0 {
		out["wait_median_ms"], out["wait_p99_ms"] = waits[n/2], waits[n*99/100]
	}
	json.NewEncoder(os.Stdout).Encode(out)
}

func share(n, of int) float64 { return float64(n) / float64(max(1, of)) }
