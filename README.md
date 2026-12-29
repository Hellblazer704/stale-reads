# stale-reads

**How many of your reads could move to a replica, and how many users would see old data?**
Answers from your own PostgreSQL query log, before you add the replica.

[![ci](https://github.com/Hellblazer704/stale-reads/actions/workflows/ci.yml/badge.svg)](https://github.com/Hellblazer704/stale-reads/actions/workflows/ci.yml)

![Predicted and real share of stale reads in 14 runs](docs/validation.svg)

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
51911 statements over 30.878s, replica lag constant 200ms
37888 of 47384 reads (80.0%) could run on a replica

                                                 share of the movable reads that
POLICY                               TIME MOVED  MISS OWN WRITE  WENT BACKWARDS  DIFFER FROM PRIMARY           USERS HIT
move every read                      83.3%       4.75% to 11.8%  0%              about 5.67% (4.75% to 11.8%)  ?
stick to primary 41ms after a write  7.90%       0.04% to 0.08%  0.04% to 0.05%  about 0.05% (0.04% to 0.08%)  ?
wait for own write (LSN)             83.3%       0%              0%              about 0.22% (0% to 1.11%)     ?

Waiting: 12.2% to 98.7% of moved reads find the replica behind (low if each user sends one request at a time). The first read after a write waits 200ms (median), 200ms (99th percentile).

If the lag were constant, moving every read:
LAG    MISS OWN WRITE   DIFFER FROM PRIMARY            STICKY WINDOW FOR 0.10%
1ms    <0.01% to 0.40%  about 0.06% (<0.01% to 0.40%)  2ms
10ms   0.48% to 1.26%   about 0.55% (0.48% to 1.26%)   8ms
100ms  2.50% to 6.92%   about 3.00% (2.50% to 6.92%)   34ms
1s     11.8% to 25.0%   about 15.4% (11.8% to 25.0%)   57ms
5s     27.2% to 40.7%   about 33.4% (27.2% to 40.7%)   60ms

Queries by time (all reads moved):
VERDICT     TIME   READS  MISS OWN WRITE  QUERY                                                                   WHY
stick 43ms  10.8%  5915   5.04% to 5.13%  636912bccb6eb5a3 user                                                   users would miss their own writes
move        6.23%  232    0%              dfd5fed83e56ed37 information_schema.columns,pg_attrdef,pg_attribute...  own writes are visible
stick 71ms  5.71%  1295   3.86% to 50.0%  6963f417e5cec9af access_token                                           users would miss their own writes
stick 60ms  4.92%  2614   17.5% to 17.6%  487b878fb47788e7 repository                                             users would miss their own writes
move        4.53%  2160   0%              64dc85793900d4c8 project,project_issue                                  own writes are visible
move        4.44%  2160   0%              dd89c52a6e4c43f3 issue_label,label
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

14 runs of [Miniflux](https://miniflux.app) 2.3.7, [Gitea](https://about.gitea.com) 1.27.3 and a small
shop written for this project, with replica delays from none to one second. Every movable read ran on
both servers: 273,844 comparisons, of which 51,241 really differed.

| Predictor | Whole run: mean / worst error | Single query: mean / worst error |
|---|---|---|
| **stale-reads** | **1.5 / 7.0** points | **2.0 / 57.4** points |
| "was the same table written within the lag?" | 33.1 / 64.5 | 23.2 / 100 |
| "was anything written within the lag?" | 52.2 / 94.2 | 60.7 / 100 |

(Percentage points of stale reads.) 1.5% of the stale reads fell outside the predicted range, most of them in
the runs with no added delay. The machine was a cloud VM with 4 vCPUs (Intel Xeon at 2.30 GHz) and 15 GB of memory, running
PostgreSQL 16.16, with both servers, the application and the load generator on it. The seeds of these runs were not used
during development. Details and commands: [docs/results.md](docs/results.md).

It is good at whole applications and weaker on single queries. The table
covers one thing: whether an answer differs from the primary's.

The policies were checked separately, with a small application and a real router, predicting from a log made
before the replica was used. Over three delays, the shares of reads that miss the user's own write or go backwards were at
most 0.53 points outside the predicted range, and the advised sticky window met its 0.1% target each time. The share of
reads that wait was predicted 2.6 to 4.3 points too high even at the low end (17% to 21%, against 14% to 17%
measured). That application names every row by its key, so this is an easy case
([details](docs/results.md#routing-policies-against-a-live-router)). Where the tool fails:

- **`ORDER BY ... LIMIT` over a wide filter.** It counts every matching row, though only the first
  few are shown, so the estimate is too high.
- **Joins, `OR` and access-control subqueries whose rows the log cannot place.** The worst single-query
  errors come from these.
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
  needs proof of a conflict; the high end includes everything that cannot be ruled out.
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
