#!/usr/bin/env bash
# One validation run of MLflow: bench/mlflow.sh PAIR_DIR OUT_DIR SEED DELAY [seconds]
# Needs MLFLOW, the mlflow program of a virtual environment with mlflow 3.19.0 and psycopg2-binary.
set -euo pipefail
pair=$1 out=$2 seed=$3 delay=$4 secs=${5:-20}
bin=${BIN:-/tmp} mlflow=${MLFLOW:-/tmp/mlv/bin/mlflow}
here=$(cd "$(dirname "$0")" && pwd)
A="host=$pair port=5601 user=postgres dbname=postgres"
P="host=$pair port=5601 user=postgres dbname=mlflow"
R="host=$pair port=5602 user=postgres dbname=mlflow"
url=postgresql+psycopg2://postgres@127.0.0.1
export MLFLOW_DISABLE_TELEMETRY=true DO_NOT_TRACK=true MLFLOW_DISABLE_AGENT_HINT=1 NO_PROXY=127.0.0.1 no_proxy=127.0.0.1
mkdir -p "$out"
if ! psql "$A" -Atc "select 1 from pg_database where datname='mlflow'" | grep -q 1; then
  psql "$A" -qc "create database mlflow"
  "$mlflow" db upgrade "$url:5601/mlflow" >"$out/migrate.txt" 2>&1
fi
"$here/pair.sh" delay "$pair" "$delay"
sleep 2
from=$(( $(stat -c %s "$pair/log/primary.json") + 1 ))
"$bin/stale-reads" proxy -v --primary "$P" --replica "$R" --listen 127.0.0.1:6543 \
  --observed "$out/observed.csv" --lag-trace "$out/lag.csv" 2>"$out/proxy.txt" &
px=$!
sleep 1
setsid "$mlflow" server --backend-store-uri "$url:6543/mlflow" --artifacts-destination "$out/artifacts" \
  --workers 2 --host 127.0.0.1 --port 5055 >"$out/mlflow.txt" 2>&1 &
app=$!
for _ in $(seq 120); do curl -sf -o /dev/null http://127.0.0.1:5055/health && break; kill -0 $app || break; sleep 0.5; done
python3 "$here/mlflow/drive.py" http://127.0.0.1:5055 "$seed" "$secs" || true
kill -TERM -- "-$app" || true; wait $app || true
sleep 1
kill -INT $px; wait $px
psql "$P" -qc analyze
"$bin/stale-reads" catalog --db "$P" >"$out/catalog.json"
tail -c +"$from" "$pair/log/primary.json" >"$out/primary.json"
"$bin/stale-reads" validate --queries --database mlflow --catalog "$out/catalog.json" --observed "$out/observed.csv" --lag-trace "$out/lag.csv" "$out/primary.json"
