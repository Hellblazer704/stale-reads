# stale-reads

**How many of your reads could move to a replica, and how many users would see old data?**
Answers from your own PostgreSQL query log, before you add the replica.

[![ci](https://github.com/Hellblazer704/stale-reads/actions/workflows/ci.yml/badge.svg)](https://github.com/Hellblazer704/stale-reads/actions/workflows/ci.yml)

![Predicted and real share of stale reads in 18 runs](docs/validation.svg)

*Each row is one run against a real primary and a real replica. Every read ran on both, and the
black mark is how often the answers differed. [All numbers](docs/results.md).*

```sh
go install github.com/Hellblazer704/stale-reads/cmd/stale-reads@latest
stale-reads analyze --catalog catalog.json --user column:user_id --lag 200ms postgresql.json
```

## The problem

The primary is running hot, most of the load is reads, and a replica is one click away. But a
replica runs behind. Someone saves a form, the next page reads from the replica, and their change
is gone. [incident.io](https://incident.io/blog/dont-add-a-read-replica-until-youve-read-this)
describes exactly this after moving their own reads.

Routing proxies and LSN tokens can prevent it once you have a replica. What is hard to know
beforehand is how much it would matter to *your* application, which queries are safe, and how
long users should stick to the primary after a write.

## What it does

It reads a statement log, works out which rows and columns each statement reads and writes, and
replays the log against a replica that is behind by a lag you choose or have measured. For each
routing policy it reports the database time that would move and the reads that would go wrong:

- **move every read**
- **stick to the primary** for N milliseconds after a user's write, with the smallest N that meets
  your target
- **wait** until the replica has the user's last write, with how many reads wait and for how long

Three kinds of wrong are counted separately: a user missing their own write, a user seeing time
go backwards, and any difference from the primary at all.

## Quick start

You need PostgreSQL 15 or later for `jsonlog`, or any version with `csvlog`.

```sh
# 1. Is the database logging what is needed? Prints the settings to change.
stale-reads check --db "$DATABASE_URL"

# 2. Log every statement for a few busy minutes, then switch it off again.

# 3. Save table, view, trigger and key definitions. Names and row counts only, never rows.
stale-reads catalog --db "$DATABASE_URL" > catalog.json

# 4. Ask.
stale-reads analyze --catalog catalog.json --user column:user_id --lag 200ms \
  --html report.html --routes safe.json postgresql.json
```

This is Gitea 1.27.3 with ten busy users for half a minute, assuming a replica 200 ms behind. Users are
not told apart here, so it is the worst case:

```text
50626 statements over 31.874s, replica lag constant 200ms
36908 of 46447 reads (79.5%) could run on a replica

                                                 share of the movable reads that
POLICY                               TIME MOVED  MISS OWN WRITE  WENT BACKWARDS  DIFFER FROM PRIMARY           USERS HIT
move every read                      82.8%       3.70% to 9.75%  0.32% to 1.39%  about 5.02% (3.70% to 9.75%)  ?
stick to primary 40ms after a write  9.11%       0.04% to 0.09%  0.03% to 0.08%  about 0.05% (0.04% to 0.09%)  ?
wait for own write (LSN)             82.8%       0%              0%              about 0.22% (0% to 1.05%)     ?

Waiting: 10.8% to 98.7% of moved reads find the replica behind (low if each user sends one request at a time). The first read after a write waits 200ms (median), 200ms (99th percentile).

If the lag were constant, moving every read:
LAG    MISS OWN WRITE   DIFFER FROM PRIMARY            STICKY WINDOW FOR 0.10%
1ms    <0.01% to 0.29%  about 0.03% (<0.01% to 0.29%)  2ms
10ms   0.41% to 1.08%   about 0.48% (0.41% to 1.08%)   8ms
100ms  2.06% to 5.94%   about 2.73% (2.06% to 5.94%)   33ms
1s     10.1% to 23.0%   about 14.3% (10.1% to 23.0%)   62ms
5s     22.6% to 37.5%   about 29.7% (22.6% to 37.5%)   65ms

Queries by time (all reads moved):
VERDICT      TIME   READS  MISS OWN WRITE  QUERY                                                                   WHY
stick 46ms   10.8%  6089   3.51% to 3.58%  636912bccb6eb5a3 user                                                   users would miss their own writes
move         6.32%  232    0%              dfd5fed83e56ed37 information_schema.columns,pg_attrdef,pg_attribute...  own writes are visible
stick 108ms  5.78%  2703   16.0%           487b878fb47788e7 repository                                             users would miss their own writes
stick 75ms   4.95%  1163   3.44% to 50.9%  6963f417e5cec9af access_token                                           users would miss their own writes
move         4.93%  2357   0%              dd89c52a6e4c43f3 issue_label,label                                      own writes are visible
move         4.87%  2357   0%              64dc85793900d4c8 project,project_issue                                  own writes are visible
```

## Usage

| Flag of `analyze` | Meaning |
|---|---|
| `--lag 200ms`, `--lag-trace lag.csv` | assumed lag, or one measured with `stale-reads lag` on an existing replica |
| `--user none` | the default: everyone is one user, the worst case |
| `--user column:user_id` | the user is whoever `user_id = ...` names in the query |
| `--user tag:user` | the user is in a [sqlcommenter](https://google.github.io/sqlcommenter/) comment, `/*user='42'*/` |
| `--user session`, `--user app` | one user per connection, or per `application_name` |
| `--target 0.001` | acceptable share of reads that miss the user's own write |
| `--routes safe.json` | write the queries that are safe to move |
| `--html`, `--json`, `--show-sql` | other outputs; query text is hidden unless you ask for it |

Verdicts per query: **move**, **stick** (with the window it needs), **keep** (it locks rows, calls a
function that writes, or runs in transactions that write) and **unsure** (too few reads, or no way
to tell whose they are).

### Check it on your own application

Put the proxy between a test copy of your application and its database. It sends each movable read
to both servers and records whether the answers differ.

```sh
stale-reads proxy --primary "$PRIMARY" --replica "$REPLICA" --listen 127.0.0.1:6543
stale-reads validate --catalog catalog.json --observed observed.csv --lag-trace lag.csv postgresql.json
```

## Does it work?

18 runs of [Miniflux](https://miniflux.app) 2.3.7, [Gitea](https://about.gitea.com) 1.27.3,
[MLflow](https://mlflow.org) 3.19.0 and a small shop written for this project, with replica delays from none to one second. Every
movable read ran on both servers: 387,035 comparisons, of which 81,658 really differed.

| Predictor | Whole run: mean / worst error | Single query: mean / worst error |
|---|---|---|
| **stale-reads** | **1.1 / 7.0** points | **1.7 / 67.4** points |
| "was the same table written within the lag?" | 29.4 / 67.3 | 23.4 / 99.8 |
| "was anything written within the lag?" | 52.0 / 93.5 | 61.0 / 100 |

(Percentage points of stale reads.) 1.8% of the stale reads fell outside the predicted range, most of them in
two runs with write bursts and no added delay. The machine was a cloud VM with 4 vCPUs (Intel Xeon at 2.30 GHz) and 15 GB of memory, running
PostgreSQL 16.16, with both servers, the application and the load generator on it. The seeds of these runs were not used
during development. Details and commands: [docs/results.md](docs/results.md).

It is good at whole applications and weaker on single queries. The table
covers one thing: whether an answer differs from the primary's.

The policies were checked separately, with a small application and a real router, predicting from a log made
before the replica was used. Over three delays, the shares of reads that miss the user's own write or go backwards were at
most 1.0 points outside the predicted range, and the advised sticky window met its 0.1% target each time. The share of
reads that wait was predicted 2.9 to 4.3 points too high even at the low end (17% to 20%, against 15% to 17%
measured). That application names its rows by their keys, so this is an easy case
([details](docs/results.md#routing-policies-against-a-live-router)). Where the tool fails:

- **`ORDER BY ... LIMIT`.** The log does not say which rows made the list. For lists that sort descending, the tool assumes that
  the newest rows lead. For any other order it goes by how many rows could have made it, and is far too low if people mostly work on the rows
  at the top: 15% against 53% in one shop run. **Act on the high end of the range for such queries**, as the verdicts do.
- **Joins, `OR` and access-control subqueries whose rows the log cannot place.** Here the estimate is usually too high. The worst
  single-query error, 67 points, is one of these.
- **Lag below about a millisecond.** PostgreSQL logs whole milliseconds, so a read that follows a
  write immediately is a toss-up. In the runs with no added delay the range missed more stale reads
  than in the others.

## How it works

```mermaid
flowchart LR
  L[jsonlog / csvlog] --> P[lift literals, parse once per template]
  C[catalog: views, triggers,<br>cascades, unique keys] --> P
  P --> H[transactions, commit times,<br>users]
  H --> A[age of each read:<br>time since the newest<br>conflicting commit]
  A --> R[replay each policy<br>against a lag]
  R --> O[text, JSON, HTML,<br>safe query list]
  X[proxy: every read<br>on both servers] --> V[validate]
  A --> V
```

A read is stale under a lag L exactly when its age is below L. Conflicts are therefore found once,
and every lag and policy is a cheap pass over the ages. [docs/design.md](docs/design.md) has the
conflict rules and the reasoning. [docs/write-up.md](docs/write-up.md) tells what went wrong on
the way.

**Built with** Go, PostgreSQL's own parser compiled to WebAssembly
([go-pgquery](https://github.com/wasilibs/go-pgquery), from
[pg_query](https://github.com/pganalyze/libpg_query)), and
[pgx](https://github.com/jackc/pgx). It is one static binary with no cgo.

## Trade-offs

- **A range instead of one number.** The log often cannot say which row a filter means. The low end
  counts writes that match the read's row or all of its filters; the high end includes everything that cannot be ruled out.
- **Safe verdicts use the high end.** A query is only marked *move* if even the pessimistic count
  meets the target.
- **Everything stays in memory**, which suits short windows of full logging.

## Limits

- Full statement logging has a cost. Flat out on the test machine,
  pgbench lost 65% of its read-only throughput and 32% of its update throughput. That is the extreme case of
  tiny queries on a saturated server, but it is a reason to keep the window short and to try it on a quiet hour first.
- With `log_min_duration_statement` above 0, or with sampling, writes are missing from the log and
  the answer will be too rosy.
- Plain `stderr` logs are not read. They often have one-second timestamps, which is too coarse.
- Statement time is wall time, not CPU.
- A replica is assumed to answer as fast as the primary, and to be one server. Several replicas behind
  a load balancer can go backwards more often.
- Views are read as "any column of any table behind them". Tables written by dynamic SQL in triggers,
  or by `CALL` and `DO`, are not seen; the report says when there were any.
- MySQL is not supported.

## Tests

```sh
go test ./...                                   # seconds, no database
bench/pair.sh start /tmp/pair                   # a throwaway primary and replica
go build -o /tmp/stale-reads ./cmd/stale-reads && go build -o /tmp/shop ./bench/shop
bench/shop.sh /tmp/pair /tmp/run 7 200ms        # predict, then compare with the replica
bench/pair.sh stop /tmp/pair
```

One test replays random histories on a tiny in-memory table that keeps every version, and fails if any
read that really differs lies outside the predicted range. CI also repeats a run against a real
replica.

## Related work

- Routing at run time: [pgcat](https://github.com/postgresml/pgcat),
  [ProxySQL](https://proxysql.com/), [afterglow](https://github.com/NotMyLyfe/afterglow) (LSN tokens),
  and GitHub's [freno](https://github.blog/engineering/infrastructure/mitigating-replication-lag-and-reducing-read-load-with-freno/),
  which throttles writers.
- [replica-lag-lab](https://github.com/telemetry-sh/replica-lag-lab) simulates similar policies on made-up
  traffic, and is a good way to build intuition.
- [Probabilistically Bounded Staleness](https://arxiv.org/pdf/1204.6082) (Bailis et al., 2012) predicts
  staleness for quorum stores such as Cassandra.
- [Read your own writes, off the primary](https://boringsql.com/posts/read-your-own-writes/) explains
  `WAIT FOR LSN` in PostgreSQL 19.

## Next

View definitions followed column by column, MySQL logs, and PgBouncer logs to recover who is who.

## License

[MIT](LICENSE). The PostgreSQL parser inside has its own licences, in [NOTICE](NOTICE).
