# Results

The prediction of stale reads was measured with `bench/matrix.sh` and scored by `bench/results.py`; the routing
policies were measured with `bench/router.py`. All ran on 29 December 2026.

**Machine.** Cloud VM, 4 vCPUs (Intel Xeon, 2.30 GHz), 15 GB of memory, Linux 6.18, PostgreSQL 16.16,
Go 1.27.5. The primary, the replica, the proxy, the application and the load generator shared it.

**Applications.** Miniflux 2.3.7, Gitea 1.27.3 and MLflow 3.19.0 are unmodified open-source programs, driven through their
public APIs by `bench/miniflux`, `bench/gitea` and `bench/mlflow`. The shop in `bench/shop` was written for this project,
and its traffic mix depends on the seed. The databases were not reset between runs, so later runs start
with the users and rows that earlier ones left.

**Truth.** The proxy sent each movable read to the primary and to the replica at the same moment and
compared the rows. *Really stale* is the share of reads whose rows differed. The delay is
`recovery_min_apply_delay`; "none, bursts" adds no delay but rewrites 200,000 rows every few seconds.

**Seeds.** 501 to 506. All other seeds were used while the tool was being written, or for an earlier version. Two earlier versions
had their own runs: seeds 201 to 206 without MLflow (whole runs off by 1.5 points on average and 7.0 at worst, single queries by 2.0 and
57.4), and seeds 401 to 406 (1.1 and 4.7, 1.7 and 51.4). A review of the first found that it mishandled upserts, trusted lists cut off
by a LIMIT, and missed users going backwards between different queries. The second put "newest first" lists far too low, by 69
points in one run of the review. The version measured here follows how recent a changed row is. The recordings were scored
once more after a last fix to it, made before any of their results were looked at.

## Runs

"pp" is percentage points. The last column repeats the estimate with only the configured delay, not the
measured lag, which is all that is known before a replica exists.

| App | Added delay | Reads compared | Really stale | Estimate | Range | Mean / worst query error (pp) | Missed by the range | Same-table baseline | Its mean / worst error (pp) | Estimate from the delay alone |
|---|---|---|---|---|---|---|---|---|---|---|
| gitea 504 | none | 35,132 | 0.0% | 0.0% | 0.0% to 0.2% | 0.0 / 0.5 | 5 of 14 | 0.2% | 0.3 / 2.4 |  |
| gitea 501 | 50ms | 36,532 | 1.5% | 1.2% | 1.0% to 3.3% | 0.6 / 18.4 | 53 of 542 | 9.3% | 8.6 / 85.0 | 1.5% |
| gitea 502 | 200ms | 36,900 | 5.1% | 4.8% | 3.5% to 9.4% | 1.9 / 65.2 | 56 of 1,885 | 21.3% | 23.3 / 79.4 | 5.0% |
| gitea 503 | 1s | 35,798 | 15.3% | 14.5% | 10.0% to 23.7% | 2.9 / 67.4 | 10 of 5,481 | 41.2% | 31.3 / 97.8 | 14.5% |
| miniflux 504 | none | 12,754 | 0.1% | 0.3% | 0.0% to 7.1% | 0.1 / 1.0 | 6 of 7 | 14.1% | 11.4 / 28.3 |  |
| miniflux 501 | 50ms | 11,704 | 17.6% | 14.7% | 4.9% to 30.5% | 1.8 / 12.0 | 19 of 2,062 | 84.9% | 49.6 / 99.8 | 15.4% |
| miniflux 502 | 200ms | 11,803 | 31.4% | 29.9% | 7.2% to 37.4% | 1.6 / 7.2 | 2 of 3,708 | 94.0% | 53.3 / 99.2 | 30.0% |
| miniflux 503 | 1s | 12,095 | 40.2% | 39.7% | 12.0% to 46.2% | 4.6 / 25.1 | 3 of 4,865 | 97.6% | 46.7 / 97.9 | 39.7% |
| mlflow 504 | none | 12,608 | 0.0% | 0.0% | 0.0% to 0.1% | 0.0 / 0.2 | 0 of 0 | 0.2% | 0.3 / 1.1 |  |
| mlflow 501 | 50ms | 13,210 | 1.1% | 0.9% | 0.5% to 2.3% | 1.3 / 11.0 | 43 of 145 | 20.6% | 31.0 / 75.5 | 1.3% |
| mlflow 502 | 200ms | 12,884 | 6.8% | 7.2% | 5.3% to 9.5% | 3.9 / 40.0 | 36 of 880 | 31.1% | 40.2 / 94.8 | 7.6% |
| mlflow 503 | 1s | 14,585 | 20.6% | 21.3% | 16.4% to 21.7% | 4.4 / 44.7 | 18 of 3,002 | 33.0% | 21.9 / 76.1 | 21.4% |
| shop 503 | none, bursts | 24,697 | 22.0% | 24.3% | 7.2% to 44.0% | 2.5 / 9.0 | 439 of 5,435 | 45.5% | 23.7 / 51.4 |  |
| shop 506 | none, bursts | 19,893 | 23.1% | 25.2% | 12.9% to 46.4% | 1.8 / 8.2 | 578 of 4,593 | 44.0% | 22.6 / 51.4 |  |
| shop 501 | 50ms | 39,302 | 35.4% | 34.8% | 15.9% to 45.5% | 0.7 / 3.1 | 98 of 13,903 | 100.0% | 44.4 / 99.3 | 34.8% |
| shop 504 | 50ms | 8,190 | 51.5% | 51.3% | 9.9% to 66.1% | 0.5 / 1.8 | 16 of 4,215 | 93.3% | 44.8 / 99.7 | 51.6% |
| shop 502 | 500ms | 36,646 | 61.6% | 54.6% | 27.9% to 69.4% | 5.5 / 38.7 | 103 of 22,563 | 99.9% | 33.2 / 94.5 | 54.6% |
| shop 505 | 500ms | 12,302 | 67.9% | 67.4% | 41.0% to 71.8% | 0.8 / 5.4 | 22 of 8,358 | 100.0% | 37.1 / 98.2 | 67.5% |

## Summary

18 runs, 387,035 reads compared, 81,658 really stale, 1507 of those outside the range (1.85%).

| Predictor | Whole run: mean / worst error (pp) | Per query: mean / worst error (pp) |
|---|---|---|
| best estimate | 1.1 / 7.0 | 1.7 / 67.4 |
| low end | 12.5 / 41.5 | 6.3 / 100.0 |
| high end | 7.4 / 23.4 | 6.2 / 98.5 |
| baseline: same table written | 29.4 / 67.3 | 23.4 / 99.8 |
| baseline: anything written | 52.0 / 93.5 | 61.0 / 100.0 |

372 query and run pairs with at least 30 reads.

The summary weighs every run equally, and every query with at least 30 reads in a run equally.

## What the numbers say

- The estimate for a whole application is usually within two points. The baseline is closest where
  hardly anything is stale.
- The worst whole run is shop 502, and one query causes it: products of a category by id, with a LIMIT. The shop sells the
  products at the top of its lists most, which the log does not reveal: 15% estimated, 53% real.
- The worst single queries are a Gitea access check with `OR` and subqueries, and MLflow's runs sorted by a metric, both estimated too
  high. "Newest runs first" in MLflow is close: 138 stale reads predicted and 137 real at 200 ms, 430 and 436 at one second.
- When an estimate for a list is too low, the high end of the range still holds. That is the figure to act on.
- With an added delay of 200 ms or more, 250 of 50,742 stale reads (0.5%) were outside the range. Two thirds of all that were
  outside it come from the two runs with bursts and no added delay, where log timestamps are too coarse.
- The low end is not proof. A write can match a row by its key and still leave the answer as it was.
- These are short, dense workloads. Real traffic has more think time and more users, so real shares of stale
  reads should be lower. The test is of the prediction, not of what to expect in production.

## Routing policies against a live router

Measured with the version before the last change, which only concerns queries with a LIMIT. This application has none.

The runs above ask both servers and compare. They cannot say whether a policy works, because every read
still goes to the primary too. `bench/router` is a small application with a real router: 60 users, 150
documents in folders of five, 24 workers, one read per request sent to one server only. A read shows one document or its whole folder, so
the same row is seen through two queries. Each document has a version number, so the client itself notices when an answer is older than its own write or than one it has seen.

For each delay the application first ran on the primary alone. The prediction used that log and the
configured delay, nothing else. Then each policy ran for real for 12 seconds. Cells are predicted / measured,
as shares of about 18,000 reads (fewer in the slow "wait" runs: 11,922, 5,030 and 2,018).

| Seed, delay | Policy | Reads moved | Miss own write | Went backwards | Replica was behind | Median wait |
|---|---|---|---|---|---|---|
| 411, 60 ms | move all | 100.0% / 100.0% | 8.05% to 8.31% / 8.29% | 0.00% / 0.00% | | |
| 411, 60 ms | stick 30 ms | 82.5% / 82.4% | 3.46% to 3.68% / 3.43% | 0.83% / 0.95% | | |
| 411, 60 ms | stick 61 ms (advised) | 67.3% / 67.6% | 0.00% / 0.00% | 0.23% / 0.20% | | |
| 411, 60 ms | wait | 100.0% / 100.0% | 0.00% / 0.00% | 0.00% / 0.00% | 17.4% to 32.3% / 14.6% | 42 / 42 ms |
| 412, 200 ms | move all | 100.0% / 100.0% | 21.95% to 22.11% / 21.74% | 0.00% / 0.00% | | |
| 412, 200 ms | stick 100 ms | 53.7% / 53.8% | 6.61% to 6.72% / 6.45% | 5.14% / 5.24% | | |
| 412, 200 ms | stick 200 ms (advised) | 28.9% / 29.4% | 0.00% to 0.05% / 0.02% | 1.54% / 1.52% | | |
| 412, 200 ms | wait | 100.0% / 100.0% | 0.00% / 0.00% | 0.00% / 0.00% | 20.0% to 71.1% / 16.8% | 178 / 162 ms |
| 413, 600 ms | move all | 100.0% / 100.0% | 45.22% to 45.29% / 44.22% | 0.00% / 0.00% | | |
| 413, 600 ms | stick 300 ms | 14.5% / 15.4% | 4.43% to 4.44% / 4.21% | 6.14% / 6.07% | | |
| 413, 600 ms | stick 580 ms (advised) | 2.1% / 3.4% | 0.07% to 0.08% / 0.07% | 0.66% / 0.62% | | |
| 413, 600 ms | wait | 100.0% / 100.0% | 0.00% / 0.00% | 0.00% / 0.00% | 20.2% to 98.2% / 15.9% | 578 / 541 ms |

- The measured shares that miss an own write or go backwards were at most 0.99 points outside the predicted range.
  Many are slightly outside it: the range covers what the log leaves open, not the differences between two runs.
- The advised window kept own stale reads under the 0.1% target in all three runs. It does not stop reads going
  backwards, which the report shows as well.
- The share of reads that wait was predicted too high every time, by 2.9 to 4.3 points at the low end. Requests that
  wait slow the user down, so fewer reads fall inside the lag than in the log. The high end is for clients that send
  requests side by side, which this one does not, so it is untested.
- This is the easy case for the tool: every query names its row or its folder, and the user is in a comment. It tests the
  policy arithmetic, not the conflict rules, and the application was written for this project.

An earlier version of this comparison (seeds 3 and 301 to 303) had one kind of query. It exposed two mistakes: every read within the
lag of a write was counted as waiting, 71.5% against 16.2% measured, and a second write after the one the user had seen
was overlooked. It could not show a third, found in review: a user who goes from a list to a single row was not noticed going
backwards. The version before that fix predicts 3.4% for the 100 ms window in a trial run (seed 4) where 5.4% was measured, and
the version after it 5.4%.

## Cost of logging every statement

`bench/overhead.sh`: pgbench at scale 20, 8 clients, prepared statements, as fast as possible, 5 runs of
2 seconds each, alternating. Medians, with the lowest and highest run:

| Workload | Logging off | Every statement logged | Change |
|---|---|---|---|
| select-only | 266,153 tps (95,837 to 287,316) | 93,115 tps (78,428 to 107,605) | -65% |
| simple-update | 14,763 tps (13,680 to 17,388) | 9,968 tps (8,520 to 10,836) | -32% |

This is close to the worst case. The runs are short and vary a lot, so take it as an order of magnitude.

## Speed of the analysis

One log of 51,911 statements (108 MB of jsonlog) took 2.7 seconds, 1.3 of which are spent starting the
WebAssembly parser.

## Repeat it

```sh
bench/pair.sh start /tmp/pair
go build -o /tmp/stale-reads ./cmd/stale-reads
go build -o /tmp/shop ./bench/shop
go build -o /tmp/mfdrive ./bench/miniflux
go build -o /tmp/gtdrive ./bench/gitea
go install miniflux.app/v2@v2.3.7
python3 -m venv /tmp/mlv && /tmp/mlv/bin/pip install mlflow==3.19.0 psycopg2-binary
# download gitea-1.27.3-linux-amd64 and point GITEA at it
bench/matrix.sh /tmp/pair /tmp/eval
bench/results.py /tmp/eval docs/validation.svg

go build -o /tmp/router ./bench/router
bench/router.py /tmp/pair /tmp/router.json
```
