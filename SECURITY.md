# Security

Query logs hold personal data. stale-reads reads them locally, makes no network calls
except to the databases you name, and prints no literal values. `--show-sql` prints query
text with literals replaced by placeholders. A catalog file holds table, column and function
names and row counts.

`stale-reads proxy` has no authentication or TLS of its own; it passes the client's login
through to the primary. It listens on 127.0.0.1 by default. Use it for tests, not in production.

Please report a vulnerability through GitHub's private vulnerability reporting on this repository.
