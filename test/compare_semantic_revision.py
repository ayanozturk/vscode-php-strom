"""Paired, fresh-process comparison of one semantic revision scan change."""
import json
import os
import re
import statistics
import subprocess

cpus = sorted(os.sched_getaffinity(0))
assert len(cpus) >= 3, "Need at least 3 available CPUs for matched placements"
tmp = os.environ["RUNNER_TEMP"]
server = ",".join(map(str, cpus[:2]))
placements = {"shared": server, "separated": str(cpus[2])}
orders = {
    "original": "clean_save,dense_save,suppressed_save",
    "reverse": "suppressed_save,dense_save,clean_save",
}
env = dict(os.environ, GOMAXPROCS="2", STROM_SERVER_CPUS=server)
for name in ("GODEBUG", "STROM_GC_PROFILE", "GOGC"):
    env.pop(name, None)

def emit(**row):
    print(json.dumps(row, separators=(",", ":")), flush=True)

def summary(kind, condition, metric, before, after, scale, unit):
    changes = [(a/b-1)*100 for b, a in zip(before, after)] if min(before) > 0 else None
    emit(kind=kind, condition=condition, metric=metric, unit=unit,
         baseline=statistics.median(before)/scale,
         candidate=statistics.median(after)/scale,
         slower_pairs=sum(a>b for b, a in zip(before, after)),
         paired_percent=statistics.median(changes) if changes else None,
         paired_range=[min(changes), max(changes)] if changes else None)

labels = ("combined", "reverse")
wire = {}
conditions = list((p, order) for p in placements for order in orders)
for pair in range(12):
    for p, order in (conditions if pair % 2 == 0 else reversed(conditions)):
        for label in (labels if pair % 2 == 0 else reversed(labels)):
            raw = subprocess.check_output(
                ["taskset", "-c", placements[p], "python3", "test/measure_strom_sequence.py",
                 f"{tmp}/save-{label}", orders[order]], env=env, text=True, timeout=120)
            row = json.loads(raw)
            wire[p, order, pair, label] = row
            emit(kind="wire_raw", placement=p, order=order, pair=pair, label=label, **row)
assert len({json.dumps(r["hashes"],sort_keys=True) for r in wire.values()}) == 1
emit(wire_processes=len(wire), exact_semantic_hash_comparisons=len(wire)*len(next(iter(wire.values()))["hashes"]))
for p, order in conditions:
    for metric in next(iter(wire.values()))["metrics"]:
        values = [[wire[p, order, i, l]["metrics"][metric] for i in range(12)] for l in labels]
        summary("wire_summary", f"{p}/{order}", metric, *values, 1e6, "ms")

bench = {}
pattern = re.compile(r"^BenchmarkDocumentSemanticRevision/(\w+)(?:-\d+)?\s+\d+\s+([0-9.]+) ns/op\s+(\d+) B/op\s+(\d+) allocs/op$", re.M)
for pair in range(7):
    for label in (labels if pair % 2 == 0 else reversed(labels)):
        raw = subprocess.check_output(
            ["taskset", "-c", str(cpus[0]), f"{tmp}/bench-{label}", "-test.run=^$",
             "-test.bench=^BenchmarkDocumentSemanticRevision$", "-test.benchmem", "-test.benchtime=120ms", "-test.cpu=1"],
            env=dict(env, GOMAXPROCS="1"), text=True, timeout=120)
        rows = {key: tuple(map(float, values)) for key, *values in pattern.findall(raw)}
        assert len(rows) == 6, raw
        bench[pair, label] = rows
        emit(kind="bench_raw", pair=pair, label=label, rows=rows)
for fixture in next(iter(bench.values())):
    for i, metric in enumerate(("ns/op", "B/op", "allocs/op")):
        values = [[bench[pair, label][fixture][i] for pair in range(7)] for label in labels]
        summary("bench_summary", fixture, metric, *values, 1, metric)
