# Results

The prediction of stale reads was measured with `bench/matrix.sh` and scored by `bench/results.py`; the routing
policies were measured with `bench/router.py`. All ran on 29 December 2026.

**Machine.** Cloud VM, 4 vCPUs (Intel Xeon, 2.30 GHz), 15 GB of memory, Linux 6.18, PostgreSQL 16.16,
Go 1.27.5. The primary, the replica, the proxy, the application and the load generator shared it.

**Applications.** Miniflux 2.3.7 and Gitea 1.27.3 are unmodified open-source programs, driven through their
public APIs by `bench/miniflux` and `bench/gitea`. The shop in `bench/shop` was written for this project,
and its traffic mix depends on the seed. The databases were not reset between runs, so later runs start
with the users and rows that earlier ones left.

**Truth.** The proxy sent each movable read to the primary and to the replica at the same moment and
compared the rows. *Really stale* is the share of reads whose rows differed. The delay is
`recovery_min_apply_delay`; "none, bursts" adds no delay but rewrites 200,000 rows every few seconds.

**Seeds.** 201 to 206. Seeds 1, 2, 9 and 101 to 106 were used while the tool was being written, and are not
reported here.

## Runs

"pp" is percentage points. The last column repeats the estimate with only the configured delay, not the
measured lag, which is all that is known before a replica exists.

| App | Added delay | Reads compared | Really stale | Estimate | Range | Mean / worst query error (pp) | Missed by the range | Same-table baseline | Its mean / worst error (pp) | Estimate from the delay alone |
|---|---|---|---|---|---|---|---|---|---|---|
| gitea 204 | none | 37,484 | 0.0% | 0.0% | 0.0% to 0.3% | 0.0 / 0.8 | 0 of 6 | 0.1% | 0.1 / 1.9 |  |
| gitea 201 | 50ms | 37,988 | 1.5% | 1.2% | 1.0% to 3.0% | 0.4 / 8.5 | 51 of 558 | 8.5% | 8.4 / 86.9 | 1.5% |
| gitea 202 | 200ms | 37,880 | 6.0% | 5.4% | 4.5% to 11.3% | 2.2 / 54.0 | 78 of 2,262 | 25.6% | 24.9 / 87.3 | 5.7% |
| gitea 203 | 1s | 35,331 | 16.1% | 15.3% | 11.6% to 25.3% | 3.5 / 57.4 | 10 of 5,682 | 44.0% | 31.3 / 100.0 | 15.4% |
| miniflux 204 | none | 13,341 | 0.1% | 0.3% | 0.0% to 7.3% | 0.1 / 1.0 | 4 of 8 | 12.7% | 10.4 / 29.3 |  |
| miniflux 201 | 50ms | 14,015 | 22.4% | 18.0% | 5.8% to 32.5% | 2.6 / 19.0 | 14 of 3,133 | 86.9% | 47.5 / 100.0 | 18.6% |
| miniflux 202 | 200ms | 12,660 | 31.1% | 31.0% | 7.9% to 37.2% | 3.8 / 41.5 | 6 of 3,937 | 94.1% | 53.7 / 99.3 | 31.1% |
| miniflux 203 | 1s | 13,345 | 40.1% | 39.9% | 14.7% to 46.3% | 4.8 / 29.8 | 1 of 5,352 | 97.9% | 46.2 / 100.0 | 39.9% |
| shop 203 | none, bursts | 10,290 | 19.1% | 12.1% | 4.2% to 38.9% | 6.7 / 19.3 | 103 of 1,965 | 27.3% | 11.4 / 45.4 |  |
| shop 206 | none, bursts | 14,639 | 28.0% | 26.2% | 13.8% to 53.3% | 2.0 / 10.1 | 389 of 4,093 | 42.0% | 18.6 / 52.6 |  |
| shop 201 | 50ms | 12,757 | 41.8% | 42.5% | 32.0% to 55.8% | 1.2 / 7.2 | 30 of 5,328 | 99.7% | 45.8 / 99.9 | 42.8% |
| shop 204 | 50ms | 12,108 | 49.5% | 49.3% | 34.7% to 52.8% | 1.2 / 5.6 | 38 of 5,990 | 95.0% | 44.3 / 98.9 | 49.6% |
| shop 202 | 500ms | 13,268 | 64.4% | 66.2% | 55.0% to 69.7% | 4.2 / 32.7 | 17 of 8,545 | 100.0% | 38.9 / 98.0 | 66.3% |
| shop 205 | 500ms | 8,738 | 50.1% | 52.9% | 34.7% to 60.8% | 3.0 / 23.7 | 7 of 4,382 | 100.0% | 39.8 / 98.4 | 52.9% |

## Summary

14 runs, 273,844 reads compared, 51,241 really stale, 748 of those outside the range (1.46%).

| Predictor | Whole run: mean / worst error (pp) | Per query: mean / worst error (pp) |
|---|---|---|
| best estimate | 1.5 / 7.0 | 2.0 / 57.4 |
| low end | 10.7 / 25.4 | 4.4 / 100.0 |
| high end | 8.9 / 25.3 | 6.3 / 97.6 |
| baseline: same table written | 33.1 / 64.5 | 23.2 / 100.0 |
| baseline: anything written | 52.2 / 94.2 | 60.7 / 100.0 |

326 query and run pairs with at least 30 reads.

The summary weighs every run equally, and every query with at least 30 reads in a run equally.

## What the numbers say

- The estimate for a whole application is usually within two points. The baseline is closest where
  hardly anything is stale.
- The worst whole run is shop 203: no added delay, real write bursts, and reads that follow writes within a
  fraction of a millisecond. Log timestamps are too coarse there.
- The worst single queries are joins and lists whose rows the log does not name. For those, use the range.
- Almost all of the stale reads outside the range come from runs with no delay or 50 ms, where a few
  milliseconds of error in the measured lag matter. In runs with 200 ms or more, 119 of 30,160 did.
- These are short, dense workloads. Real traffic has more think time and more users, so real shares of stale
  reads should be lower. The test is of the prediction, not of what to expect in production.

## Routing policies against a live router

The runs above ask both servers and compare. They cannot say whether a policy works, because every read
still goes to the primary too. `bench/router` is a small application with a real router: 60 users, 150
documents, 24 workers, one read per request sent to one server only. Each document has a version number,
so the client itself notices when an answer is older than its own write or than one it has seen.

For each delay the application first ran on the primary alone. The prediction used that log and the
configured delay, nothing else. Then each policy ran for real for 12 seconds. Cells are predicted / measured,
as shares of about 18,000 reads (fewer in the slow "wait" runs: 11,845, 5,107 and 1,936).

| Seed, delay | Policy | Reads moved | Miss own write | Went backwards | Replica was behind | Median wait |
|---|---|---|---|---|---|---|
| 301, 60 ms | move all | 100.0% / 100.0% | 5.14% to 5.37% / 5.13% | 0.00% / 0.00% | | |
| 301, 60 ms | stick 30 ms | 82.1% / 81.9% | 2.16% to 2.33% / 2.07% | 0.37% / 0.39% | | |
| 301, 60 ms | stick 60 ms (advised) | 68.0% / 67.9% | 0.00% to 0.09% / 0.03% | 0.05% / 0.03% | | |
| 301, 60 ms | wait | 100.0% / 100.0% | 0.00% / 0.00% | 0.00% / 0.00% | 17.1% to 32.0% / 14.5% | 42 / 42 ms |
| 302, 200 ms | move all | 100.0% / 100.0% | 16.64% to 16.80% / 16.62% | 0.00% / 0.00% | | |
| 302, 200 ms | stick 100 ms | 52.9% / 52.5% | 4.59% to 4.69% / 4.72% | 3.00% / 2.94% | | |
| 302, 200 ms | stick 200 ms (advised) | 28.3% / 28.5% | 0.00% to 0.03% / 0.01% | 0.52% / 0.64% | | |
| 302, 200 ms | wait | 100.0% / 100.0% | 0.00% / 0.00% | 0.00% / 0.00% | 20.3% to 71.7% / 16.0% | 179 / 160 ms |
| 303, 600 ms | move all | 100.0% / 100.0% | 38.36% to 38.43% / 37.83% | 0.00% / 0.00% | | |
| 303, 600 ms | stick 300 ms | 15.1% / 16.0% | 3.32% to 3.34% / 3.21% | 4.24% / 4.27% | | |
| 303, 600 ms | stick 570 ms (advised) | 3.1% / 4.1% | 0.07% to 0.08% / 0.06% | 0.75% / 0.70% | | |
| 303, 600 ms | wait | 100.0% / 100.0% | 0.00% / 0.00% | 0.00% / 0.00% | 20.6% to 97.5% / 17.1% | 578 / 539 ms |

- The measured shares that miss an own write or go backwards were at most 0.53 points outside the predicted range.
  Many are slightly outside it: the range covers what the log leaves open, not the differences between two runs.
- The advised window kept own stale reads under the 0.1% target in all three runs. It does not stop reads going
  backwards, which the report shows as well.
- The share of reads that wait was predicted too high every time, by 2.6 to 4.3 points at the low end. Requests that
  wait slow the user down, so fewer reads fall inside the lag than in the log. The high end is for clients that send
  requests side by side, which this one does not, so it is untested.
- This is the easy case for the tool: every query names its row, and the user is in a comment. It tests the
  policy arithmetic, not the conflict rules, and the application was written for this project.

A first trial (seed 3) exposed two mistakes. The tool counted every read within the lag of a write as waiting,
71.5% against 16.2% measured. And it missed some reads that went backwards when a second write followed the one the user had seen.
Both were fixed before the runs above, which are the only runs of the fixed version with new seeds.

## Cost of logging every statement

`bench/overhead.sh`: pgbench at scale 20, 8 clients, prepared statements, as fast as possible, 5 runs of
2 seconds each, alternating. Medians, with the lowest and highest run:

| Workload | Logging off | Every statement logged | Change |
|---|---|---|---|
| select-only | 266,153 tps (95,837 to 287,316) | 93,115 tps (78,428 to 107,605) | -65% |
| simple-update | 14,763 tps (13,680 to 17,388) | 9,968 tps (8,520 to 10,836) | -32% |

This is close to the worst case. The runs are short and vary a lot, so take it as an order of magnitude.

## Speed of the analysis

One log of 51,911 statements (108 MB of jsonlog) took 2.5 seconds, 1.3 of which are spent starting the
WebAssembly parser.

## Repeat it

```sh
bench/pair.sh start /tmp/pair
go build -o /tmp/stale-reads ./cmd/stale-reads
go build -o /tmp/shop ./bench/shop
go build -o /tmp/mfdrive ./bench/miniflux
go build -o /tmp/gtdrive ./bench/gitea
go install miniflux.app/v2@v2.3.7
# download gitea-1.27.3-linux-amd64 and point GITEA at it
bench/matrix.sh /tmp/pair /tmp/eval
bench/results.py /tmp/eval docs/validation.svg

go build -o /tmp/router ./bench/router
bench/router.py /tmp/pair /tmp/router.json
```
