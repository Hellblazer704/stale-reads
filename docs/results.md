# Results

The prediction of stale reads was measured with `bench/matrix.sh` and scored by `bench/results.py`; the routing
policies were measured with `bench/router.py`. All ran on 29 and 30 December 2026.

**Machine.** Cloud VM, 4 vCPUs (Intel Xeon, 2.30 GHz), 15 GB of memory, Linux 6.18, PostgreSQL 16.16,
Go 1.27.5. The primary, the replica, the proxy, the application and the load generator shared it.

**Applications.** Miniflux 2.3.7, Gitea 1.27.3 and MLflow 3.19.0 are unmodified open-source programs, driven through their
public APIs by `bench/miniflux`, `bench/gitea` and `bench/mlflow`. The shop in `bench/shop` was written for this project,
and its traffic mix depends on the seed. The databases were not reset between runs, so later runs start
with the users and rows that earlier ones left.

**Truth.** The proxy sent each movable read to the primary and to the replica at the same moment and
compared the rows. *Really stale* is the share of reads whose rows differed. The delay is
`recovery_min_apply_delay`; "none, bursts" adds no delay but rewrites 200,000 rows every few seconds.

**Seeds.** 601 to 606. All other seeds were used while the tool was being written, or for an earlier version. The earlier versions
had their own runs, and what those and a review showed was fixed before the next. Errors in points, mean and worst:

| Seeds | Whole run | Single query | What was wrong |
|---|---|---|---|
| 201 to 206, no MLflow | 1.5 / 7.0 | 2.0 / 57.4 | upserts mishandled, lists cut off by a LIMIT trusted, going backwards between different queries missed |
| 401 to 406 | 1.1 / 4.7 | 1.7 / 51.4 | "newest first" lists far too low, by 69 points in one run of the review |
| 501 to 506 | 1.1 / 7.0 | 1.7 / 67.4 | only the 40 newest possible conflicts of a read were counted |
| **601 to 606** | **1.2 / 4.9** | **1.7 / 72.9** | the runs below |

The averages hardly moved, since each fix concerns a few queries. The workloads differ between seeds, so small differences mean nothing.

## Runs

"pp" is percentage points. The last column repeats the estimate with only the configured delay, not the
measured lag, which is all that is known before a replica exists.

| App | Added delay | Reads compared | Really stale | Estimate | Range | Mean / worst query error (pp) | Missed by the range | Same-table baseline | Its mean / worst error (pp) | Estimate from the delay alone |
|---|---|---|---|---|---|---|---|---|---|---|
| gitea 604 | none | 35,529 | 0.0% | 0.0% | 0.0% to 0.2% | 0.0 / 0.8 | 2 of 11 | 0.1% | 0.1 / 1.8 |  |
| gitea 601 | 50ms | 40,521 | 1.7% | 1.4% | 1.2% to 3.3% | 0.3 / 5.2 | 49 of 679 | 9.3% | 9.0 / 87.6 | 1.6% |
| gitea 602 | 200ms | 41,286 | 5.8% | 5.2% | 3.9% to 10.6% | 1.8 / 59.5 | 65 of 2,387 | 22.9% | 22.3 / 78.7 | 5.4% |
| gitea 603 | 1s | 35,950 | 14.9% | 13.8% | 9.8% to 24.4% | 2.6 / 72.9 | 12 of 5,341 | 44.0% | 26.6 / 100.0 | 13.9% |
| miniflux 604 | none | 12,951 | 0.0% | 0.3% | 0.0% to 7.8% | 0.1 / 0.9 | 3 of 5 | 13.1% | 10.1 / 31.9 |  |
| miniflux 601 | 50ms | 16,389 | 23.9% | 19.5% | 6.0% to 32.9% | 2.2 / 18.9 | 6 of 3,914 | 87.8% | 48.6 / 99.4 | 19.9% |
| miniflux 602 | 200ms | 14,259 | 32.2% | 31.6% | 7.3% to 38.4% | 1.7 / 10.8 | 4 of 4,598 | 93.9% | 54.1 / 99.4 | 31.7% |
| miniflux 603 | 1s | 12,176 | 39.6% | 39.7% | 11.7% to 45.4% | 4.8 / 30.2 | 1 of 4,816 | 97.9% | 47.0 / 100.0 | 39.7% |
| mlflow 604 | none | 14,798 | 0.0% | 0.0% | 0.0% to 0.1% | 0.0 / 0.1 | 0 of 0 | 0.2% | 0.4 / 1.4 |  |
| mlflow 601 | 50ms | 12,724 | 0.6% | 0.6% | 0.3% to 1.9% | 1.3 / 13.0 | 29 of 81 | 20.7% | 27.1 / 78.4 | 1.0% |
| mlflow 602 | 200ms | 12,577 | 6.9% | 7.2% | 5.4% to 9.6% | 3.4 / 38.0 | 33 of 870 | 31.4% | 34.6 / 93.1 | 7.7% |
| mlflow 603 | 1s | 11,725 | 18.7% | 19.6% | 15.0% to 20.1% | 4.6 / 48.5 | 7 of 2,193 | 32.3% | 23.4 / 73.9 | 19.7% |
| shop 603 | none, bursts | 12,346 | 13.0% | 8.1% | 1.6% to 22.3% | 8.4 / 23.2 | 175 of 1,611 | 16.1% | 12.2 / 46.9 |  |
| shop 606 | none, bursts | 22,830 | 21.3% | 16.9% | 1.5% to 40.6% | 3.6 / 12.4 | 382 of 4,864 | 27.4% | 13.4 / 48.9 |  |
| shop 601 | 50ms | 10,459 | 62.8% | 62.5% | 33.1% to 65.5% | 0.4 / 1.6 | 24 of 6,568 | 100.0% | 44.0 / 99.7 | 62.7% |
| shop 604 | 50ms | 11,000 | 62.1% | 61.8% | 34.4% to 79.7% | 0.3 / 1.0 | 25 of 6,831 | 99.7% | 46.2 / 100.0 | 61.9% |
| shop 602 | 500ms | 50,845 | 75.5% | 72.5% | 27.0% to 79.9% | 2.2 / 12.7 | 291 of 38,385 | 100.0% | 23.8 / 90.7 | 72.5% |
| shop 605 | 500ms | 10,160 | 57.7% | 57.9% | 23.0% to 65.5% | 0.2 / 1.8 | 0 of 5,866 | 100.0% | 41.6 / 98.6 | 57.9% |

## Summary

18 runs, 378,525 reads compared, 89,020 really stale, 1108 of those outside the range (1.24%).

| Predictor | Whole run: mean / worst error (pp) | Per query: mean / worst error (pp) |
|---|---|---|
| best estimate | 1.2 / 4.9 | 1.7 / 72.9 |
| low end | 14.2 / 48.5 | 6.4 / 100.0 |
| high end | 6.2 / 19.3 | 5.6 / 98.4 |
| baseline: same table written | 25.6 / 63.9 | 22.1 / 100.0 |
| baseline: anything written | 46.9 / 93.7 | 60.9 / 100.0 |

365 query and run pairs with at least 30 reads.

The summary weighs every run equally, and every query with at least 30 reads in a run equally.

## What the numbers say

- The estimate for a whole application is usually within two points. The baseline is closest where
  hardly anything is stale.
- The worst whole run is shop 603: no added delay, real write bursts, and reads that follow writes within a
  fraction of a millisecond. Log timestamps are too coarse there.
- The worst single queries are a Gitea access check with `OR` and subqueries, and MLflow's runs sorted by a metric, both estimated too
  high. "Newest runs first" in MLflow is close: 114 stale reads predicted and 125 real at 200 ms, 320 and 317 at one second.
- Some queries are estimated too low, by up to 30 points: a sorted entry list in Miniflux with 19% against 49%.
  The high end of the range missed 1 of that run's 4,816 stale reads. It is the figure to act on.
- With an added delay of 200 ms or more, 413 of 64,456 stale reads (0.6%) were outside the range.
- The low end is not proof. A write can match a row by its key and still leave the answer as it was.
- These are short, dense workloads. Real traffic has more think time and more users, so real shares of stale
  reads should be lower. The test is of the prediction, not of what to expect in production.

## Routing policies against a live router

Measured before the last two fixes. Those change the best estimate for queries that name no single row, and none of the columns below.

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
