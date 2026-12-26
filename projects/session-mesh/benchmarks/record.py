"""Save raw Job logs with a separate operator assessment of manual repairs."""

import argparse
import json
from pathlib import Path
import re
import sys


def eligible(report, repairs):
    config = report["Config"]
    if (
        report["Schema"] != "mesh-bench/v1"
        or not report["Passed"]
        or repairs != 0
        or config["Streams"] != 2000
        or len({node["Node"] for node in report["Hardware"]}) != 3
    ):
        return False

    results = report["Results"]
    if any(
        r["LiveAtEnd"] != 2000
        or set(r["Protocols"]) != {"sse", "websocket", "grpc"}
        or sum(p["opened"] for p in r["Protocols"].values()) != 2000
        for r in results
    ):
        return False

    if config["Mode"] == "bench":
        return (
            [r["Routes"] for r in results] == [100, 1000, 3000]
            and 10 <= config["ChangesPerS"] <= 50
            and all(
                r["Resets"] == 0
                and r["WarmP99DeltaMs"] < 5
                and r["PublishAck"]["P99Ms"] < 2000
                and len(r["Warm"]["RawUS"]) >= r["Routes"]
                and len(r["Warm"]["RawUS"]) == len(r["Static"]["RawUS"])
                and r["PublishAck"]["RawUS"]
                for r in results
            )
        )
    if config["Mode"] != "soak" or len(results) != 1:
        return False
    soak = results[0]["Soak"]
    return (
        config["DurationS"] == 86400
        and results[0]["ElapsedS"] >= 86400
        and len(soak["Samples"]) == 1440
        and soak["Complete"]
        and soak["Mixed"]
        and [event["Ordinal"] for event in soak["Roll"]] == [2, 1, 0]
        and soak["Admits"] == soak["Settles"]
        and soak["Overages"] > 0
        and len(soak["Delta"]) == 3
        and all(
            d["RSSBytes"] <= 0
            and d["Processes"] <= 0
            and d["Routes"] == d["Streams"] == d["Pending"] == 0
            for d in soak["Delta"]
        )
    )


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--manual-repairs", type=int, required=True)
    args = parser.parse_args()
    raw = sys.stdin.read()
    report = json.loads(raw)
    config = report["Config"]
    if (
        args.manual_repairs < 0
        or config["Mode"] not in {"bench", "soak"}
        or not re.fullmatch("[a-f0-9]{40}", config["Commit"])
        or not re.fullmatch(r"[0-9T:Z.\-]+", report["Started"])
    ):
        parser.error("expected a cluster Job report and a nonnegative repair count")
    stem = f"{config['Mode']}-{report['Started'].replace(':', '')}-{config['Commit']}"
    directory = Path(__file__).parent / "results"
    directory.mkdir(exist_ok=True)
    decision = {
        "manual_repairs": args.manual_repairs,
        "accepted": eligible(report, args.manual_repairs),
    }
    with (directory / f"{stem}.raw.json").open("x") as output:
        output.write(raw)
    with (directory / f"{stem}.review.json").open("x") as output:
        print(json.dumps(decision), file=output)
    print(stem, decision)
    return 0 if decision["accepted"] else 1


if __name__ == "__main__":
    sys.exit(main())
