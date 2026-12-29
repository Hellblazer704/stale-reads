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

**Seeds.** 401 to 406. All other seeds were used while the tool was being written, or for an earlier version. That version
(14 runs, seeds 201 to 206, without MLflow) was off by 1.5 points on average and 7.0 at worst for whole runs, 2.0 and 57.4 for
single queries. A review then found that it mishandled upserts, trusted lists cut off by a LIMIT, and missed users going
backwards between different queries. These are the numbers after those fixes.

## Runs

"pp" is percentage points. The last column repeats the estimate with only the configured delay, not the
measured lag, which is all that is known before a replica exists.

| App | Added delay | Reads compared | Really stale | Estimate | Range | Mean / worst query error (pp) | Missed by the range | Same-table baseline | Its mean / worst error (pp) | Estimate from the delay alone |
|---|---|---|---|---|---|---|---|---|---|---|
| gitea 404 | none | 33,048 | 0.0% | 0.0% | 0.0% to 0.2% | 0.0 / 0.2 | 3 of 7 | 0.1% | 0.1 / 2.1 |  |
| gitea 401 | 50ms | 42,066 | 1.7% | 1.4% | 1.1% to 3.4% | 0.8 / 16.9 | 74 of 711 | 9.6% | 9.5 / 88.4 | 1.6% |
| gitea 402 | 200ms | 37,920 | 5.7% | 5.1% | 3.9% to 11.1% | 1.5 / 41.2 | 57 of 2,159 | 24.6% | 24.8 / 83.3 | 5.4% |
| gitea 403 | 1s | 35,946 | 16.4% | 15.3% | 10.9% to 25.2% | 2.5 / 51.4 | 9 of 5,894 | 43.1% | 29.8 / 97.9 | 15.4% |
| miniflux 404 | none | 12,932 | 0.1% | 0.3% | 0.0% to 7.1% | 0.1 / 1.4 | 4 of 8 | 13.7% | 10.2 / 26.1 |  |
| miniflux 401 | 50ms | 13,627 | 20.4% | 16.3% | 5.5% to 31.1% | 2.1 / 17.8 | 15 of 2,783 | 87.2% | 49.1 / 100.0 | 16.9% |
| miniflux 402 | 200ms | 12,935 | 31.5% | 30.3% | 7.4% to 37.7% | 1.1 / 8.1 | 4 of 4,075 | 94.5% | 55.1 / 99.3 | 30.4% |
| miniflux 403 | 1s | 12,874 | 41.8% | 40.6% | 12.1% to 48.2% | 4.8 / 31.7 | 1 of 5,377 | 98.1% | 46.8 / 98.9 | 40.6% |
| mlflow 404 | none | 12,295 | 0.0% | 0.0% | 0.0% to 0.1% | 0.0 / 0.0 | 0 of 0 | 0.2% | 0.4 / 1.4 |  |
| mlflow 401 | 50ms | 12,207 | 0.6% | 0.5% | 0.3% to 1.9% | 0.9 / 6.9 | 21 of 78 | 19.5% | 26.7 / 78.4 | 0.7% |
| mlflow 402 | 200ms | 13,368 | 6.7% | 6.2% | 5.0% to 9.1% | 5.2 / 31.6 | 34 of 891 | 31.3% | 39.9 / 94.5 | 6.6% |
| mlflow 403 | 1s | 12,242 | 18.4% | 18.1% | 14.6% to 19.8% | 7.2 / 42.0 | 7 of 2,257 | 32.5% | 23.6 / 79.2 | 18.2% |
| shop 403 | none, bursts | 12,789 | 19.5% | 14.9% | 5.1% to 35.8% | 5.5 / 14.8 | 179 of 2,499 | 31.4% | 14.2 / 45.6 |  |
| shop 406 | none, bursts | 32,453 | 25.9% | 28.5% | 12.5% to 44.8% | 2.0 / 5.7 | 1293 of 8,413 | 52.5% | 28.8 / 46.4 |  |
| shop 401 | 50ms | 13,844 | 52.4% | 52.1% | 30.2% to 55.2% | 0.3 / 1.1 | 34 of 7,260 | 99.7% | 46.9 / 99.7 | 52.3% |
| shop 404 | 50ms | 13,714 | 51.5% | 51.3% | 20.5% to 59.8% | 0.2 / 0.6 | 23 of 7,067 | 99.6% | 46.7 / 99.2 | 51.5% |
| shop 402 | 500ms | 12,406 | 69.2% | 68.8% | 35.7% to 73.0% | 0.6 / 3.8 | 24 of 8,581 | 99.9% | 36.9 / 98.0 | 68.8% |
| shop 405 | 500ms | 19,853 | 68.1% | 66.7% | 35.1% to 74.3% | 1.7 / 12.0 | 73 of 13,528 | 100.0% | 35.5 / 96.8 | 66.7% |

## Summary

18 runs, 356,519 reads compared, 71,588 really stale, 1855 of those outside the range (2.59%).

| Predictor | Whole run: mean / worst error (pp) | Per query: mean / worst error (pp) |
|---|---|---|
| best estimate | 1.1 / 4.7 | 1.7 / 51.4 |
| low end | 12.8 / 33.5 | 6.5 / 100.0 |
| high end | 6.0 / 18.9 | 5.9 / 98.0 |
| baseline: same table written | 28.2 / 66.8 | 23.5 / 100.0 |
| baseline: anything written | 49.5 / 95.7 | 61.1 / 100.0 |

372 query and run pairs with at least 30 reads.

The summary weighs every run equally, and every query with at least 30 reads in a run equally.

## What the numbers say

- The estimate for a whole application is usually within two points. The baseline is closest where
  hardly anything is stale.
- The worst whole run is shop 403: no added delay, real write bursts, and reads that follow writes within a
  fraction of a millisecond. Log timestamps are too coarse there. Its sister run, shop 406, has most of the stale reads
  that fell outside the range (1,293 of 1,855).
- The worst single queries are sorted lists with a LIMIT, joins and access checks, whose rows the log does not name. In MLflow the
  estimate for "newest runs" is too low, because people work on the runs at the top of the list, and for "runs by metric" too
  high. For such queries, use the range.
- With an added delay of 200 ms or more, 209 of 42,762 stale reads (0.5%) were outside the range.
- The low end is not proof. A write can match a row by its key and still leave the answer as it was.
- These are short, dense workloads. Real traffic has more think time and more users, so real shares of stale
  reads should be lower. The test is of the prediction, not of what to expect in production.

## Routing policies against a live router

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
