# Contributing

`go test ./...` runs everything that needs no database, in a few seconds.
`bench/pair.sh start /tmp/pair` followed by `bench/shop.sh /tmp/pair /tmp/run 7 200ms`
compares the prediction with a real replica; it needs PostgreSQL 15 or later installed.

The most useful report is a query that the tool got wrong. `stale-reads validate --queries`
lists them. If the high estimate missed a stale read, that is a bug in the conflict rules:
please add the write and the read to `TestKnownAnswers` in `internal/predict/predict_test.go`.

Conflict rules may only return "no conflict" when that is certain. When in doubt, return
"possible".
