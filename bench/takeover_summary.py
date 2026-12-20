#!/usr/bin/env python3
"""Summarizes a run of bench/takeover.sh: for every round, how long the port
of the server was away and how long the operations of the client waited.

    takeover_summary.py bench/results/RUN/TARGET
"""
import collections
import os
import statistics
import sys

KINDS = ["read", "open", "append", "create", "rename", "remove"]


def rows(path):
    if not os.path.exists(path):
        return []
    with open(path) as f:
        return [line.rstrip("\n").split("\t") for line in f if line.strip()]


def main():
    root = sys.argv[1]
    rounds = []
    for label, how, killed, answered in rows(os.path.join(root, "server", "switch.tsv")):
        killed, answered = float(killed), float(answered)
        mode = label.split("-")[1]
        ops = [(k, float(b), float(e), err) for k, _, b, e, err in rows(os.path.join(root, "client", label + ".tsv"))]
        # The wait of a kind of operation: the longest one that ended after
        # the kill. Before it, the median says what is usual.
        waits, usual = {}, {}
        for kind in KINDS:
            after = [e - b for k, b, e, _ in ops if k == kind and e > killed]
            before = [e - b for k, b, e, _ in ops if k == kind and e <= killed]
            if after:
                waits[kind] = max(after)
            if before:
                usual[kind] = statistics.median(before)
        # From the kill until the operation that waited longest has ended.
        late = [(e - b, e - killed) for k, b, e, _ in ops if k in KINDS and e > killed]
        again = [max(late)[1]] if late else []
        failed = [(k, err) for k, _, _, err in ops if err]
        verified = sum(1 for k, _, _, err in ops if k == "verify" and not err)
        rounds.append(dict(label=label, mode=mode, how=how, port=answered - killed, waits=waits, usual=usual,
                           again=min(again) if again else None, failed=failed, verified=verified, ops=len(ops)))

    def s(v):
        return "" if v is None else f"{v:.2f}"

    print("## Every round, in seconds\n")
    print("| Round | Port answers after | " + " | ".join(f"longest {k}" for k in KINDS) + " | operations | failed |")
    print("|---|---:|" + "---:|" * (len(KINDS) + 2))
    for r in rounds:
        print(f"| {r['label']} | {s(r['port'])} | " + " | ".join(s(r["waits"].get(k)) for k in KINDS)
              + f" | {r['ops']} | {len(r['failed'])} |")

    print("\n## By what the client does, in seconds\n")
    print("From the kill until the operation that waited longest had ended; all rounds of a kind.\n")
    print("| Client | Server | Port answers after | The client goes on after |")
    print("|---|---|---|---|")
    groups = collections.OrderedDict()
    for r in rounds:
        groups.setdefault((r["mode"], r["how"]), []).append(r)
    for (mode, how), rs in groups.items():
        ports = ", ".join(s(r["port"]) for r in rs)
        waits = ", ".join(s(r["again"]) or "?" for r in rs)
        print(f"| {mode} | {how} | {ports} | {waits} |")

    print("\n## An operation without a takeover, median in milliseconds\n")
    usual = collections.defaultdict(list)
    for r in rounds:
        for k, v in r["usual"].items():
            usual[k].append(v)
    for k in KINDS:
        if usual[k]:
            print(f"- {k}: {statistics.median(usual[k]) * 1000:.1f}")

    print("\n## Checks\n")
    failed = [(r["label"], k, err) for r in rounds for k, err in r["failed"]]
    for label, kind, err in failed[:20]:
        print(f"- FAILED in {label}: {kind}: {err}")
    if not failed:
        print("- no operation failed")
    print(f"- {sum(r['verified'] for r in rounds)} appended files read back and compared")
    fsck = rows(os.path.join(root, "server", "fsck.log"))
    if fsck:
        print(f"- fsck: {fsck[-1][0]}")


if __name__ == "__main__":
    main()
