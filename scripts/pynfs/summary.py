"""Summarizes the results of a pynfs run and compares them with the failures
that are expected. Exits with 1 if a test fails that is not expected to, or
if an expected failure passes. A test listed with a leading "?" may do
either."""

import json
import sys


def main():
    results_path, expected_path = sys.argv[1], sys.argv[2]
    with open(results_path) as f:
        results = json.load(f)
    expected, either = {}, set()
    with open(expected_path) as f:
        for line in f:
            line = line.split("#")[0].strip()
            if line.startswith("?"):
                either.add(line[1:].strip())
            elif line:
                expected[line] = True

    counts = {}
    failed, fixed = [], []
    for case in results["testcase"]:
        code = case["code"]
        if "failure" in case:
            status = "fail"
        elif "skipped" in case:
            # Not among the tests that were asked for.
            status = "not run"
        else:
            status = "pass"
        counts[status] = counts.get(status, 0) + 1
        if status == "fail" and code in either:
            status = "fail, as they may"
            counts["fail"] -= 1
            counts[status] = counts.get(status, 0) + 1
        elif status == "fail" and code in expected:
            status = "expected to fail"
            counts["fail"] -= 1
            counts[status] = counts.get(status, 0) + 1
        elif status == "fail":
            failed.append((code, case["name"], case["failure"].get("message", "")))
        if status == "pass" and code in expected:
            fixed.append(code)

    print(", ".join(f"{n} {s}" for s, n in sorted(counts.items())))
    for code, name, message in failed:
        print(f"FAIL {code} {name}: {message.strip()}")
    for code in fixed:
        print(f"expected to fail, but passed: {code}")
    if not results["testcase"]:
        print("no tests ran")
        sys.exit(1)
    sys.exit(1 if failed or fixed else 0)


main()
