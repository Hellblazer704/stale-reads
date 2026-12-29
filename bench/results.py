#!/usr/bin/env python3
"""Turn the output of bench/matrix.sh into a table and a chart.

    bench/results.py OUT_DIR docs/validation.svg > table.md
"""
import glob, json, os, sys

NAMES = ["estimate", "low", "high", "table", "any"]


def load(path):
    with open(path) as f:
        return json.load(f)


def main(out, svg):
    runs = []
    for p in sorted(glob.glob(os.path.join(out, "*.trace.json"))):
        name = os.path.basename(p)[: -len(".trace.json")]
        app, seed, delay = name.split("-", 2)
        d = load(p)
        fixed = p.replace(".trace.json", ".fixed.json")
        f = load(fixed) if os.path.exists(fixed) and os.path.getsize(fixed) else None
        runs.append((app, delay.replace("0-burst", "none, bursts").replace("0", "none") if delay.startswith("0") else delay, seed, d, f))
    apps = {"gitea": 0, "miniflux": 1, "mlflow": 2, "shop": 3}
    order = {"none": 0, "none, bursts": 0, "50ms": 1, "200ms": 2, "500ms": 3, "1s": 4}
    runs.sort(key=lambda r: (apps[r[0]], order[r[1]], r[2]))
    pc = lambda x: f"{100 * x:.1f}%"
    pp = lambda x: f"{100 * x:.1f}"
    print("| App | Added delay | Reads compared | Really stale | Estimate | Range | Mean / worst query error (pp) | Missed by the range | Same-table baseline | Its mean / worst error (pp) | Estimate from the delay alone |")
    print("|---|---|---|---|---|---|---|---|---|---|---|")
    total = {n: [0.0, 0.0] for n in NAMES}
    queries = stale = missed = reads = 0
    worst = {n: 0.0 for n in NAMES}
    err = {n: 0.0 for n in NAMES}
    for app, delay, seed, d, f in runs:
        s = dict(zip(NAMES, d["scores"]))
        print(f"| {app} {seed} | {delay} | {d['matched']:,} | {pc(d['rate'])} | {pc(s['estimate']['rate'])} | {pc(s['low']['rate'])} to {pc(s['high']['rate'])} "
              f"| {pp(s['estimate']['mean_error'])} / {pp(s['estimate']['worst_error'])} | {s['high']['missed']:.0f} of {d['stale']:,} | {pc(s['table']['rate'])} "
              f"| {pp(s['table']['mean_error'])} / {pp(s['table']['worst_error'])} | {pc(f['scores'][0]['rate']) if f else ''} |")
        queries += d["queries"]
        stale += d["stale"]
        reads += d["matched"]
        missed += s["high"]["missed"]
        for n in NAMES:
            err[n] += s[n]["mean_error"] * d["queries"]
            worst[n] = max(worst[n], s[n]["worst_error"])
            total[n][0] += abs(s[n]["rate"] - d["rate"])
            total[n][1] = max(total[n][1], abs(s[n]["rate"] - d["rate"]))
    print(f"\n{len(runs)} runs, {reads:,} reads compared, {stale:,} really stale, {missed:.0f} of those outside the range ({100 * missed / max(1, stale):.2f}%).\n")
    print("| Predictor | Whole run: mean / worst error (pp) | Per query: mean / worst error (pp) |")
    print("|---|---|---|")
    for n, label in zip(NAMES, ["best estimate", "low end", "high end", "baseline: same table written", "baseline: anything written"]):
        print(f"| {label} | {pp(total[n][0] / len(runs))} / {pp(total[n][1])} | {pp(err[n] / queries)} / {pp(worst[n])} |")
    print(f"\n{queries} query and run pairs with at least 30 reads.")
    chart(runs, svg)


def chart(runs, path):
    left, width, row, top = 190, 520, 26, 64
    h = top + row * len(runs) + 44
    x = lambda v: left + width * v
    o = [f'<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 760 {h}" width="760" height="{h}" role="img" aria-label="Predicted and real share of stale reads in {len(runs)} runs" font-family="system-ui,sans-serif" font-size="13">',
         f'<rect width="760" height="{h}" fill="#fff"/>']
    for cx, color, label in [(left, "#191919", "really stale"), (left + 120, "#257de0", "stale-reads estimate"), (left + 290, "#f47230", "same table written (baseline)")]:
        shape = f'<path d="M{cx} 14v14" stroke="{color}" stroke-width="3"/>' if label == "really stale" else f'<circle cx="{cx}" cy="21" r="5" fill="{color}"/>'
        o.append(f'{shape}<text x="{cx + 11}" y="25.5" fill="#191919">{label}</text>')
    for v in (0, 0.25, 0.5, 0.75, 1):
        o.append(f'<path d="M{x(v)} {top - 12}V{h - 38}" stroke="#e3e3e3"/><text x="{x(v)}" y="{h - 20}" text-anchor="middle" fill="#666">{int(100 * v)}%</text>')
    for i, (app, delay, seed, d, _) in enumerate(runs):
        y = top + row * i + 4
        est, base = d["scores"][0]["rate"], d["scores"][3]["rate"]
        lag = "bursts" if "bursts" in delay else "no delay" if delay == "none" else delay
        o.append(f'<text x="{left - 14}" y="{y + 4.5}" text-anchor="end" fill="#191919">{app}, {lag}</text>')
        o.append(f'<circle cx="{x(base):.1f}" cy="{y}" r="5" fill="#f47230" stroke="#fff" stroke-width="1.5"/>')
        o.append(f'<circle cx="{x(est):.1f}" cy="{y}" r="5" fill="#257de0" stroke="#fff" stroke-width="1.5"/>')
        o.append(f'<path d="M{x(d["rate"]):.1f} {y - 9}v18" stroke="#191919" stroke-width="3"/>')
    o.append("</svg>")
    with open(path, "w") as f:
        f.write("\n".join(o) + "\n")


main(sys.argv[1], sys.argv[2])
