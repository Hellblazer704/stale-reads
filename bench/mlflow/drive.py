#!/usr/bin/env python3
"""Drive an MLflow tracking server: drive.py URL SEED SECONDS. Standard library only.

Ten people each own an experiment. They start runs, log to recent ones, look at
single runs, and list and search their runs, with a short pause between requests.
"""
import json, random, sys, threading, time, urllib.parse, urllib.request

base, seed, seconds = sys.argv[1].rstrip("/") + "/api/2.0/mlflow/", int(sys.argv[2]), float(sys.argv[3])
end = time.time() + seconds
done, failed = [], []
direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def call(path, body=None, **query):
    url = base + path + ("?" + urllib.parse.urlencode(query) if query else "")
    data = None if body is None else json.dumps(body).encode()
    try:
        with direct.open(urllib.request.Request(url, data, {"Content-Type": "application/json"}), timeout=30) as r:
            done.append(path)
            return json.load(r)
    except urllib.error.URLError as e:
        failed.append(f"{path}: {e}")
        return {}


def person(n):
    rng = random.Random(seed * 1000 + n)
    now = lambda: int(time.time() * 1000)
    exp = call("experiments/create", {"name": f"exp-{seed}-{n}-{time.time_ns()}"}).get("experiment_id")
    runs = []
    while time.time() < end:
        what = "start" if not runs else rng.choices(
            ["start", "log", "finish", "open", "list", "search", "history", "experiment"], [12, 25, 6, 22, 16, 8, 6, 5])[0]
        run = rng.choice(runs[-6:]) if runs else None
        if what == "start":
            r = call("runs/create", {"experiment_id": exp, "start_time": now(), "run_name": f"run {rng.random():.6f}"})
            if r:
                runs.append(r["run"]["info"]["run_id"])
        elif what == "log":
            call("runs/log-batch", {"run_id": run, "metrics": [{"key": rng.choice(["loss", "accuracy"]), "value": rng.random(),
                 "timestamp": now(), "step": rng.randrange(100)}], "tags": [{"key": "note", "value": str(rng.random())}]})
        elif what == "finish":
            call("runs/update", {"run_id": run, "status": "FINISHED", "end_time": now()})
        elif what == "open":
            call("runs/get", run_id=run)
        elif what == "list":
            call("runs/search", {"experiment_ids": [exp], "max_results": 8, "order_by": ["attributes.start_time DESC"]})
        elif what == "search":
            call("runs/search", {"experiment_ids": [exp], "max_results": 8, "filter": "metrics.loss < 0.4", "order_by": ["metrics.loss ASC"]})
        elif what == "history":
            call("metrics/get-history", run_id=run, metric_key="loss")
        else:
            call("experiments/get", experiment_id=exp)
        time.sleep(rng.random() * 0.05)


people = [threading.Thread(target=person, args=(n,)) for n in range(10)]
for p in people: p.start()
for p in people: p.join()
print(f"{len(done)} requests, {len(failed)} failed", *failed[:3], sep="\n")
sys.exit(len(failed) > len(done) / 100)
