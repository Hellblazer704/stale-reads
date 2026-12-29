# How it works, and why

## The question

A streaming replica shows the primary as it was a moment ago. Moving a read there is harmless
if nothing the read looks at changed in that moment. So for each read in the log, find the
newest committed write that could change its answer, and measure the time between them. Call
that the read's *age*. The read is stale under a lag L exactly when its age is below L.

That one idea shapes the program. Finding conflicts is the expensive part and does not depend
on the lag or the policy, so it runs once. Every lag in the sweep, every policy and the search
for the smallest sticky window are then cheap passes over the same list of ages.

## From log line to history

1. **Reading.** `internal/pglog` accepts jsonlog and csvlog. The time zone abbreviation in a log
   line is ambiguous (IST is India, Israel and Ireland), so the offset is worked out from the
   session id, which begins with the session's start time in Unix seconds.
2. **Templates.** A small lexer lifts literals out of each statement, so that
   `WHERE id = 5` and `WHERE id = 6` share one parse. PostgreSQL's own parser, compiled to
   WebAssembly, does the parsing. If the template does not parse (`INTERVAL $1` is not legal SQL),
   the original text is parsed instead.
3. **Transactions.** Writes count from their COMMIT, not from when they ran. A read inside a
   transaction that goes on to write is pinned to the primary, even if the read came first.

## When do a read and a write conflict?

The rule is one-sided: say "no conflict" only when it is certain.

| Evidence | Effect |
|---|---|
| Different tables | no conflict |
| An UPDATE sets only columns the read never mentions | no conflict |
| Both fix the same column to different values | no conflict |
| The UPDATE gives a column the value it already had | that column did not change |
| An INSERT, and the read's key was already in use | no conflict |
| `INSERT ... ON CONFLICT` | the row was inserted or was there: likely only if both would conflict |
| The read's unique key is matched | likely |
| All of its filters are matched, and no LIMIT, join or subquery could hide the row | likely |
| Anything else on the same table | possible |

Equalities travel along joins, so `carts.product_id = products.id AND products.id = 5` also
pins `carts.product_id`. For a LEFT JOIN they travel in one direction only.

An upsert deserves a word. `INSERT ... ON CONFLICT (email) DO UPDATE SET name = ...` changes the name of a row that
other queries may look up by `id`, and the statement never mentions that id. It is kept as both an insert and
an update. For the estimate, a key the log has upserted before counts as an update, any other as one or the other
with equal odds.

*Likely* conflicts make the low end of a range, *likely or possible* the high end. Likely is not proof: a write can match a
row by its key and still leave the answer as it was. For the best
estimate, a possible conflict gets a probability from the planner's statistics: a filter on a
column with 50 distinct values matches one row in 50. Writes of one transaction count once,
since they tend to hit or miss together. Under a LIMIT, an updated row counts by the share of the matching rows
that the limit shows. If the list sorts descending, a new row is taken
to come first, and so is one that just got a new value in the sort column. An older row counts as shown if fewer newer rows than the limit
are likely to match.

The fourth row of the table matters more than it looks. Object-relational mappers save whole
rows, so without it every save would appear to change every column.

## What the log cannot say

- **Who is asking.** A connection pool mixes users. `--user column:user_id` reads the user from
  the query itself; `--user tag:KEY` reads a sqlcommenter comment. Otherwise everyone counts as
  one user, which can only overstate the problem.
- **What views, triggers and cascades do.** The catalog file supplies that. Trigger functions are
  searched for table names; dynamic SQL defeats this and is reported.
- **Which row an unmatched filter means.** That is why there is a range.

- **Whether an UPDATE found its row.** An `UPDATE ... WHERE id = 5 AND version = 3` that matches nothing looks like one that did. If the same
  values are then written again, the second write is wrongly taken to change nothing.

## Going backwards

A user goes backwards when a replica lacks a write whose effect that user has already seen. The two reads need not be the same
query: a list shows the new row, and the page behind it the old one. So the tool remembers, for each user, which writes were visible
in the reads that ran on the primary, and checks a moved read against those. Reads in transactions that write always run on the
primary, so this can happen even when every other read moves.

## Finding out what really happens

`stale-reads proxy` speaks the PostgreSQL protocol. It forwards everything to the primary, and
sends each movable read to the replica at the same moment. The client gets its answer only once
both have finished, so its next statement cannot overtake the comparison. Rows are compared as
an unordered set of hashes.

The proxy shares two things with the predictor: the SQL parser, and the decision about which
reads may move. It shares nothing about lag or conflicts. It cannot check reads whose result
changes by itself (`now()`, `random()`), and it does not check reads sent in a pipeline.

Lag is measured by position rather than by `replay_lag`, which goes blank when the primary is
idle. One loop records the primary's WAL position over time, another asks the replica how far it
has replayed, and the lag is the time since the primary was there.

## Choices that could have gone the other way

- **WebAssembly parser instead of cgo.** Slower per parse and 1.3 s to start on the test machine,
  but it gives one static binary for each platform. Sharing parses between templates makes the speed
  matter little.
- **Lower-casing text values.** This can only merge two different values, never separate equal
  ones, so it is safe for `citext` columns. Dates are not compared at all, since PostgreSQL
  prints one moment in many ways.
- **Everything in memory.** Simple, and enough for the short windows in which full statement
  logging is affordable.
