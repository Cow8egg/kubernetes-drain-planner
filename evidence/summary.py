"""Summarize matched trials from standard input. No external dependencies."""
import collections
import json
import statistics
import sys


def report(rows):
    """Report stop and miss counts separately, with means over completions."""
    groups = collections.defaultdict(list)
    for row in rows:
        groups[row["policy"]].append(row)
    if len(groups) != 5 or len({tuple(r["seed"] for r in g) for g in groups.values()}) != 1:
        raise ValueError("expected five matched policy traces")
    print("policy | trials | false safe | overrun | stopped | done | replans | minutes | extra | moves | microUSD | solve ms")
    for policy, trials in groups.items():
        finished = [r["observed"] for r in trials if r["completed"]]
        overruns = sum(r["deadlineMiss"] for r in trials)
        stopped = len(trials) - overruns - len(finished)
        fields = [
            policy, len(trials), sum(r["falseSafe"] for r in trials),
            overruns, stopped, len(finished), sum(r["replans"] for r in trials),
        ]
        for metric in ("minutes", "extraNodeMinutes", "moves", "microUSD"):
            if finished and all(metric in r for r in finished):
                fields.append(f"{statistics.mean(r[metric] for r in finished):.2f}")
            else:
                fields.append("n/a")
        fields.append(f"{statistics.mean(r['solveMicroseconds'] for r in trials) / 1000:.2f}")
        print(" | ".join(map(str, fields)))


if __name__ == "__main__":
    report(json.load(sys.stdin))
