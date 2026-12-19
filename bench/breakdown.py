#!/usr/bin/env python3
"""Where the time of nfs4s3 went during the jobs of a benchmark run.

usage: breakdown.py RESULTS TARGET [JOB...]

It reads the metrics that the collector wrote (RESULTS/metrics/metrics.jsonl)
and the times of the jobs (RESULTS/TARGET/client/timeline.tsv), and prints
for each job what the server did in that time: the NFS operations, the
commits of metadata and the requests to S3, each with its count, its mean
duration and the time it took in all, per second of the job.

The metrics are cumulative and come every 10 seconds, so a job is seen to
within that: a job of 5 seconds is not seen at all.
"""

import json
import os
import sys

HISTOGRAMS = {
    "nfs4s3.nfs.operation.duration": ("nfs", ("op", "stable")),
    "nfs4s3.meta.commit.duration": ("commit", ()),
    "nfs4s3.s3.request.duration": ("s3", ("op", "size")),
    "nfs4s3.lock.wait.duration": ("lock", ("lock",)),
}
COUNTERS = {
    "nfs4s3.meta.commits": "commits",
    "nfs4s3.meta.batches": "batches",
}


def points(path):
    """Yields (name, labels, start, time, count, sum) of every data point."""
    with open(path) as f:
        for line in f:
            try:
                doc = json.loads(line)
            except ValueError:
                continue
            for rm in doc.get("resourceMetrics", []):
                for sm in rm.get("scopeMetrics", []):
                    for m in sm.get("metrics", []):
                        name = m.get("name")
                        if name in HISTOGRAMS:
                            kind, keys = HISTOGRAMS[name]
                            body = m.get("histogram") or m.get("exponentialHistogram") or {}
                            for p in body.get("dataPoints", []):
                                attrs = {a["key"]: a["value"].get("stringValue", "") for a in p.get("attributes", [])}
                                labels = (kind,) + tuple(attrs.get(k, "") for k in keys)
                                yield labels, int(p["startTimeUnixNano"]), int(p["timeUnixNano"]), int(p.get("count", 0)), float(p.get("sum", 0))
                        elif name in COUNTERS:
                            for p in m.get("sum", {}).get("dataPoints", []):
                                value = float(p.get("asInt", p.get("asDouble", 0)))
                                yield (COUNTERS[name],), int(p["startTimeUnixNano"]), int(p["timeUnixNano"]), int(value), 0.0


def main():
    if len(sys.argv) < 3:
        sys.exit(__doc__)
    root, target, only = sys.argv[1], sys.argv[2], set(sys.argv[3:])
    jobs = []
    with open(os.path.join(root, target, "client", "timeline.tsv")) as f:
        for line in f:
            name, begin, end = line.rstrip("\n").split("\t")
            if not only or name in only or name.rsplit(".", 1)[0] in only:
                jobs.append((name, int(begin), int(end)))
    if not jobs:
        sys.exit("no such job")
    first, last = min(j[1] for j in jobs) - 60, max(j[2] for j in jobs) + 60

    # series[labels] = [(time, start, count, sum)], in the order of the file
    series = {}
    for labels, start, when, count, total in points(os.path.join(root, "metrics", "metrics.jsonl")):
        if first <= when / 1e9 <= last:
            series.setdefault(labels, []).append((when / 1e9, start, count, total))

    def at(samples, when):
        """The last sample up to a time."""
        best = None
        for s in samples:
            if s[0] <= when:
                best = s
        return best

    for name, begin, end in jobs:
        seconds = end - begin
        rows = []
        for labels, samples in series.items():
            # A sample comes up to 10 s after what it counts.
            b, e = at(samples, end + 10), at(samples, begin)
            if not b:
                continue
            count, total = b[2], b[3]
            # The same process: what was counted before the job is taken off.
            if e and e[1] == b[1]:
                count, total = count - e[2], total - e[3]
            if count > 0:
                rows.append((labels, count, total))
        print(f"## {target}, {name} ({seconds} s)\n")
        print("| | | count | per second | mean ms | seconds per second |")
        print("|---|---|---:|---:|---:|---:|")
        for labels, count, total in sorted(rows, key=lambda r: (r[0][0], -r[2], -r[1])):
            kind, rest = labels[0], " ".join(x for x in labels[1:] if x)
            if kind in ("commits", "batches"):
                print(f"| {kind} | | {count} | {count / seconds:.1f} | | |")
            elif total / seconds >= 0.001 or kind in ("commit", "s3"):
                print(f"| {kind} | {rest} | {count} | {count / seconds:.1f} | {1000 * total / count:.2f} | {total / seconds:.3f} |")
        print()


if __name__ == "__main__":
    main()
