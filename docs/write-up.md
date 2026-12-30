# Predicting stale reads from a query log

Adding a read replica is the standard answer to a busy PostgreSQL primary. The standard question
that follows is "will users see old data?", and the standard reply is to pick a number: send a
user's reads to the primary for five seconds after they write, and hope.

The log already holds a better answer. It has every write with its commit time, and every read
with its filter. If the last write that could affect a read committed 80 ms before it, a replica 50 ms
behind would have answered correctly and one 200 ms behind would not. Do that for every read and
the result is a curve: stale reads against lag, from real traffic, with no replica at all.

The hard part is "could affect". This is what it took to get that right, checked against a real
replica that ran every read a second time.

## Column names do most of the work

The obvious test is "was the same table written recently?". On busy applications the answer is
nearly always yes. That baseline said 50% of reads would be stale where 24%
really were, averaged over the 18 runs.

Two cheap checks remove most of the false alarms: does the UPDATE set a column the read looks at,
and do both name the same column with different values? PostgreSQL's own parser makes both practical.

## Mappers that save everything

Object-relational mappers often write a whole row to change one field. Miniflux, a Go
feed reader, saves all of a feed's settings each time it fetches the feed. Read literally, that is a
change to every column. So the tool remembers the last value each row was given, and ignores columns
that receive the same value again. PostgreSQL logs parameters, so the evidence is there.

## Three mistakes the replica caught

**A hash that looked like a number.** To avoid treating `1e3` and `1000` as different, the code
refused to compare values in scientific notation. Its test was "starts with a digit and contains an
e", which describes a large share of all hexadecimal hashes. For one query, "does an entry with this
hash exist?", the tool warned of 3,736 possibly stale reads out of 4,530. The real count was 38. After the
fix, and after teaching it that `INSERT ... SELECT $1, $2 WHERE ...` inserts known values, it said 37.

**Statistics describe the table, not the traffic.** When the log cannot show whether a write and a
read meet, the first version asked the planner: with 36 users, two random rows match once in 36.
Then the test database aged. Earlier runs had left their users behind, only 12 were active, and the
estimate fell from 32% to 25% while the truth stayed near 33%. Real databases are mostly inactive
rows. The odds now come from the values seen in the log, and the planner is only asked when the log
has too few.

**A replica that is "caught up" is not.** Lag was sampled every 5 ms. When the replica had
reached the primary's last known position, the lag was recorded as zero. With no artificial delay
the tool then predicted 6% stale reads in one run, and the replica returned 17%. The traffic wrote a row and read
it straight back, faster than the change could travel even to a server on the same machine.
Timing one log position from primary to replica showed a median lag of about 0.13 ms, and 0.13 ms is
plenty for a program to lose a race with itself.

That last one is worth remembering without the tool. "Our lag is under a millisecond" does not make
read-after-write safe.

## The policy that slows its own traffic

Comparing answers on two servers says nothing about a routing policy, so a small application
with a real router ran each one. Moving everything and sticky windows matched. Waiting did not: the tool
said 71.5% of reads would wait, and 16.2% did.

The tool had taken every read within 200 ms of a write to be a waiting read. But a user who waits for
the first one sends the next request later, and by then the replica has caught up. A log shows the
traffic as it was, and a policy that blocks people changes it. The report now gives both cases, one request
at a time and many side by side. Even so it is a few points high.

## Two statements in one

The random tests had no `INSERT ... ON CONFLICT DO UPDATE`, and in the test applications such rows were read back by the same key. The tool treated it as an insert. For a
query that finds the same row by another key, it then reasoned that an existing row cannot be the inserted one, and
reported no conflict. In a small test with 30 people, saved by email and read by id, 84% of those reads were stale and the estimate was 0.5%. An
upsert is now both an insert and an update, and the random tests include them.

## A shortcut that threw away the answer

To save memory, the tool kept only the 40 newest possible conflicts of each read. The newest ones decide, the reasoning went. They do when
each is likely to matter. But a list of 20 products out of 5,000 meets each write with a chance of 1 in 250, and in half a second there were
hundreds of writes. One shop query came out at 15% where 53% was real. The first explanation written down, that shoppers favour the
products at the top, sounded right and was wrong: the test shop does nothing of the kind. Counting every conflict gave an
estimate within 9 points for every query of that run.

## A sticky window that never ends

Miniflux updates the user's `last_login_at` and the API key's last-used time on every API request.
Any policy of the form "use the primary for N seconds after a write" therefore restarts N on each
request, and an active user never leaves the primary. Nothing is wrong with Miniflux. But it is the sort of
thing that turns a carefully chosen window into a replica nobody uses, and it is visible in the
report before anything is deployed.

## What remains uncertain

The estimate is good for an application as a whole and less so for single queries. The worst
single-query errors come from lists with a LIMIT, where most matching rows are never shown, and
from joins whose rows the log does not reveal. That is why the tool prints a range, why it
calls a query safe only when the pessimistic end is, and why it ships the proxy: the best evidence is
your own application on your own replica.

The numbers, the machine and the commands are in [results.md](results.md).
