#!/usr/bin/env python3
"""Compare routing advice with a live router: bench/router.py PAIR_DIR OUT.json [SEED:DELAY_MS ...]

For each seed and delay: run the application on the primary alone, predict every
policy from that log and the delay, then run each policy for real.
"""
import json, os, subprocess, sys, time

pair, out = sys.argv[1:3]
bin_ = os.environ.get("BIN", "/tmp")
here = os.path.dirname(os.path.abspath(__file__))
P = f"host={pair} port=5601 user=postgres dbname=postgres"
R = f"host={pair} port=5602 user=postgres dbname=postgres"
log = f"{pair}/log/primary.json"


def run(policy, seed, window=0):
    r = subprocess.run([f"{bin_}/router", "-primary", P, "-replica", R, "-policy", policy, "-seed", str(seed),
                        "-window", f"{window}ms"], check=True, capture_output=True, text=True)
    return json.loads(r.stdout)


def predict(path, lag, *extra):
    r = subprocess.run([f"{bin_}/stale-reads", "analyze", "--json", "--user", "tag:user", "--skip-app", "router", "--catalog",
                        path + ".catalog", "--lag", lag, *extra, path], check=True, capture_output=True, text=True)
    return {p["policy"]: p for p in json.loads(r.stdout)["policies"]}


rows = []
for seed, lag in ((int(s.split(':')[0]), int(s.split(':')[1])) for s in (sys.argv[3:] or ["411:60", "412:200", "413:600"])):
    subprocess.run([f"{here}/pair.sh", "delay", pair, f"{lag}ms"], check=True)
    time.sleep(1.5)
    start = os.path.getsize(log)
    run("primary", seed)
    path = f"{out}.{seed}.log"
    with open(log, "rb") as f, open(path, "wb") as g:
        f.seek(start)
        g.write(f.read())
    with open(path + ".catalog", "w") as f:
        subprocess.run([f"{bin_}/stale-reads", "catalog", "--db", P], check=True, stdout=f)
    advised = predict(path, f"{lag}ms")
    half = predict(path, f"{lag}ms", "--stick", f"{lag // 2}ms")
    for name, p, window in (("all", advised["all"], 0), ("sticky", half["sticky"], lag // 2),
                            ("sticky", advised["sticky"], advised["sticky"]["window_ms"]), ("wait", advised["wait"], 0)):
        real = run(name, seed, window)
        rows.append({"seed": seed, "lag_ms": lag, "advised": p is advised["sticky"], "real": real, "predicted": p})
        o, b = p["own_write_missing"], p["went_backwards"]
        print(f"{seed} {lag}ms {name} {window}: moved {p['moved_reads']:.1%} / {real['moved']:.1%}, own {o['low']:.2%}-{o['high']:.2%} / {real['own']:.2%}, "
              f"back {b['low']:.2%}-{b['high']:.2%} / {real['backwards']:.2%}, waits {p['waits']['low']:.1%}-{p['waits']['high']:.1%} / {real['waits']:.1%}, "
              f"median {p.get('wait_median_ms', 0):.0f} / {real.get('wait_median_ms', 0):.0f} ms", flush=True)
json.dump(rows, open(out, "w"), indent=1)
