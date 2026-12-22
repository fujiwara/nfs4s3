#!/usr/bin/env python3
"""Turns the results of a run of bench/run.sh into tables.

    summarize.py bench/results/<run>

Of the repetitions of a job the median is shown, by throughput.
"""
import glob
import json
import os
import statistics
import sys


def promise(target):
    """Where a change is when the target acknowledges it: fsync, namespace."""
    # S3 and a Regional EFS keep what they acknowledged in several zones, an
    # EBS volume in one.
    if target == "gp3" or target == "knfsd-gp3":
        return "on the volume, in one zone", "on the volume, in one zone"
    if target == "knfsd-gp3-async":
        return "may not be on the volume yet", "may not be on the volume yet"
    if target == "efs":
        return "in EFS, in several zones", "in EFS, in several zones"
    if target.startswith("mountpoint"):
        return "in S3 when the file is closed", "in S3"
    if target == "zerofs-nfs-sync":
        return "in S3", "in S3"
    if target.startswith("zerofs") or target.startswith("nfs4s3-async-all"):
        return "may not be in S3 yet", "may not be in S3 yet"
    if target == "nfs4s3-async-namespace":
        return "in S3", "may not be in S3 yet"
    return "in S3", "in S3"


def fio_result(path):
    """The numbers of one fio run, or None when it wrote none."""
    try:
        with open(path) as f:
            job = json.load(f)["jobs"][0]
    except (OSError, ValueError, KeyError, IndexError):
        return None
    side = job["read"] if job["read"]["total_ios"] else job["write"]
    if not side["total_ios"]:
        return None
    # With an fsync after every write, the fsync is what one waits for.
    sync = job.get("sync", {})
    # Otherwise it is the whole wait of a request (lat), not only the part
    # after the submission (clat): over FUSE and 9p the submission waits.
    lat = sync["lat_ns"] if sync.get("total_ios") else side["lat_ns"]
    percentile = lat.get("percentile") or {}
    return {
        "mib": side["bw_bytes"] / 2**20,
        "iops": side["iops"],
        "mean": lat["mean"] / 1e6,
        "p50": percentile.get("50.000000", 0) / 1e6,
        "p99": percentile.get("99.000000", 0) / 1e6,
    }


def median_run(runs):
    runs = sorted(runs, key=lambda r: r["mib"])
    return runs[(len(runs) - 1) // 2]


def tsv(path):
    try:
        with open(path) as f:
            return [line.rstrip("\n").split("\t") for line in f if line.strip()]
    except OSError:
        return []


def main():
    root = sys.argv[1]
    targets = sorted(
        d for d in os.listdir(root) if os.path.isdir(os.path.join(root, d, "client")) or os.path.isdir(os.path.join(root, d, "server"))
    )
    print(f"# {os.path.basename(os.path.normpath(root))}\n")
    for name in ("versions-server.txt", "versions-client.txt"):
        for line in tsv(os.path.join(root, name)):
            print(f"- {name[9:-4]} {line[0]}")
    print()

    print("## What an acknowledged change means\n")
    print("Targets are comparable only where this is the same. S3 keeps an object in several zones.\n")
    print("| Target | When fsync returns | When a create, remove or rename returns |")
    print("|---|---|---|")
    for target in targets:
        print(f"| {target} | " + " | ".join(promise(target)) + " |")
    print()

    jobs = {}
    for target in targets:
        for path in glob.glob(os.path.join(root, target, "client", "*.json")):
            name = os.path.basename(path)[: -len(".json")]
            if name.startswith("small-"):
                continue
            job = name.rsplit(".", 1)[0]
            result = fio_result(path)
            if result:
                jobs.setdefault(job, {}).setdefault(target, []).append(result)
    print("## fio\n")
    print("| Job | Target | MiB/s | IOPS | mean ms | p50 ms | p99 ms | runs |")
    print("|---|---|---:|---:|---:|---:|---:|---:|")
    for job in sorted(jobs):
        for target in targets:
            runs = jobs[job].get(target)
            if not runs:
                continue
            r = median_run(runs)
            print(
                f"| {job} | {target} | {r['mib']:.1f} | {r['iops']:.0f} | {r['mean']:.2f} | {r['p50']:.2f} | {r['p99']:.2f} | {len(runs)} |"
            )

    timed = {}
    for target in targets:
        for row in tsv(os.path.join(root, target, "client", "timed.tsv")):
            timed.setdefault(row[0], {})[target] = row[1] if row[2] == "ok" else "failed"
    if timed:
        print("\n## Timed, in seconds\n")
        print("| Step | " + " | ".join(targets) + " |")
        print("|---|" + "---:|" * len(targets))
        for step in timed:
            print(f"| {step} | " + " | ".join(timed[step].get(t, "") for t in targets) + " |")
        counts = [(tsv(os.path.join(root, t, "client", "small-files-count")) or [[""]])[0][0] for t in targets]
        if any(counts):
            print("| number of small files | " + " | ".join(counts) + " |")
            if len({c for c in counts if c}) > 1:
                print("\nThe numbers of small files differ, so compare the time per file.")

    starts = [(t, row) for t in targets for row in tsv(os.path.join(root, t, "server", "startup.tsv"))]
    if starts:
        print("\n## Start of the server, in seconds\n")
        print("| Target | When | Seconds |")
        print("|---|---|---:|")
        for target, row in starts:
            print(f"| {target} | {row[0]} | {row[1]} |")

    # The memory of the server during each job of the client, whose clock
    # is that of the server to well under the two seconds between notes.
    memory = {t: [(int(r[0]), int(r[1]), int(r[2])) for r in tsv(os.path.join(root, t, "server", "memory.tsv")) if len(r) >= 3] for t in targets}
    memory = {t: notes for t, notes in memory.items() if notes}
    if memory:
        print("\n## Memory of the server (RSS), in MiB\n")
        print("The most it had during the job, of all repetitions; the last row is the whole run of the target.\n")
        shown = list(memory)
        during = {}
        for target in shown:
            for row in tsv(os.path.join(root, target, "client", "timeline.tsv")):
                job, begin, end = row[0].rsplit(".", 1)[0], int(row[1]), int(row[2])
                most = max((kb for at, kb, _ in memory[target] if begin <= at <= end), default=0)
                during.setdefault(job, {})[target] = max(most, during.get(job, {}).get(target, 0))
        print("| Job | " + " | ".join(shown) + " |")
        print("|---|" + "---:|" * len(shown))
        for job in sorted(during):
            print(f"| {job} | " + " | ".join(f"{during[job][t] / 1024:.0f}" if during[job].get(t) else "" for t in shown) + " |")
        # The most between two notes too, as the kernel counts it.
        print("| the run | " + " | ".join(f"{max(hwm for _, _, hwm in memory[t]) / 1024:.0f}" for t in shown) + " |")

    takeovers = [(t, row) for t in targets for row in tsv(os.path.join(root, t, "server", "takeover.tsv"))]
    if takeovers:
        print("\n## Kills and takeovers, in seconds\n")
        print("| Target | What | Seconds |")
        print("|---|---|---|")
        seen = {}
        for target, row in takeovers:
            seen.setdefault((target, row[0]), []).append(row[1])
        for (target, what), seconds in seen.items():
            print(f"| {target} | {what} | {', '.join(seconds)} |")

    failures = [(t, row[0]) for t in targets for row in tsv(os.path.join(root, t, "client", "failed"))]
    fsck = [(t, tsv(os.path.join(root, t, "server", "fsck.log"))) for t in targets]
    print("\n## Checks\n")
    for target, lines in fsck:
        if lines:
            print(f"- fsck of {target}: {lines[-1][0]}")
    for target, what in failures:
        print(f"- FAILED on {target}: {what}")
    if not failures:
        print("- no job failed")
    spread = [
        statistics.pstdev(r["mib"] for r in runs) / statistics.mean(r["mib"] for r in runs)
        for by_target in jobs.values()
        for runs in by_target.values()
        if len(runs) > 1 and statistics.mean(r["mib"] for r in runs) > 0
    ]
    if spread:
        print(f"- spread of the repetitions (standard deviation over mean of the throughput): median {statistics.median(spread):.1%}, largest {max(spread):.1%}")


if __name__ == "__main__":
    main()
