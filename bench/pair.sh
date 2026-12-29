#!/usr/bin/env bash
# Start (or stop) a throwaway primary and streaming replica on this machine.
#   bench/pair.sh start DIR [apply_delay]     ports 5601 (primary) and 5602 (replica)
#   bench/pair.sh delay DIR 250ms             change the replica's apply delay
#   bench/pair.sh stop DIR
set -euo pipefail
cmd=$1 dir=$2
bin=${PG_BIN:-$(ls -d /usr/lib/postgresql/*/bin 2>/dev/null | sort -V | tail -1)}
as() { if [ "$(id -u)" = 0 ]; then runuser -u postgres -- "$@"; else "$@"; fi; }
case $cmd in
start)
  mkdir -p "$dir"; [ "$(id -u)" = 0 ] && chown postgres "$dir"
  as "$bin/initdb" -D "$dir/primary" -U postgres -A trust --no-sync >/dev/null
  cat >>"$dir/primary/postgresql.conf" <<CONF
port = 5601
listen_addresses = '127.0.0.1'
unix_socket_directories = '$dir'
shared_buffers = 256MB
max_connections = 200
wal_level = replica
max_wal_senders = 5
hot_standby = on
logging_collector = on
log_destination = 'jsonlog'
log_directory = '$dir/log'
log_filename = 'primary.log'
log_rotation_size = 0
log_rotation_age = 0
log_min_duration_statement = 0
CONF
  as "$bin/pg_ctl" -D "$dir/primary" -w -l "$dir/primary.out" start >/dev/null
  as "$bin/pg_basebackup" -h "$dir" -p 5601 -U postgres -D "$dir/replica" -R -X stream --no-sync
  cat >>"$dir/replica/postgresql.conf" <<CONF
port = 5602
log_filename = 'replica.log'
log_min_duration_statement = -1
max_standby_streaming_delay = 30s
hot_standby_feedback = on
recovery_min_apply_delay = '${3:-0}'
CONF
  as "$bin/pg_ctl" -D "$dir/replica" -w -l "$dir/replica.out" start >/dev/null
  ;;
delay)
  as "$bin/psql" -h "$dir" -p 5602 -U postgres -q -c "alter system set recovery_min_apply_delay = '$3'" -c "select pg_reload_conf()" >/dev/null
  ;;
stop)
  as "$bin/pg_ctl" -D "$dir/replica" -m immediate stop >/dev/null || true
  as "$bin/pg_ctl" -D "$dir/primary" -m immediate stop >/dev/null || true
  ;;
esac
