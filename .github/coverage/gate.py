"""Union Go atomic profiles from this workflow run. No third-party modules."""
from collections import defaultdict
from pathlib import Path
import os
import re
import sys

MODULE = "github.com/nano-ecosystem/nano"
SUITES = ("unified-tcp-tls", "unified-hybrid", "cluster-minimal", "cluster-sharded",
          "examples-cluster", "cluster-chaos", "concurrency-stress")
BLOCK = re.compile(r"([\w./-]+\.go:\d+\.\d+,\d+\.\d+) (\d+) (\d+)")


def passes(hit, total):
    return total > 0 and hit * 100 >= 85 * total


def totals(blocks):
    return (sum(n for n, covered in blocks.values() if covered),
            sum(n for n, _ in blocks.values()))


def merge(paths):
    # -coverpkg on the full unit run supplies the denominator, even for
    # packages without tests. Go may repeat a block in multiple binaries.
    blocks = {}
    for index, path in enumerate(paths):
        with path.open() as lines:
            if lines.readline().strip() != "mode: atomic":
                raise ValueError(f"{path}: expected atomic profile")
            any_hit = False
            for line in lines:
                row = BLOCK.fullmatch(line.rstrip())
                if not row or not row[1].startswith(MODULE + "/"):
                    raise ValueError(f"{path}: invalid coverage block")
                span, size, hits = row.groups()
                n, hit = int(size), int(hits) > 0
                if index and span not in blocks:
                    raise ValueError(f"{path}: block missing from inventory: {span}")
                previous, covered = blocks.get(span, (n, False))
                if n != previous:
                    raise ValueError(f"{path}: conflicting statement count: {span}")
                blocks[span] = n, covered or hit
                any_hit |= hit and n > 0
            if not any_hit:
                raise ValueError(f"{path}: no covered statements")
    return blocks


def aggregate(root):
    paths = [root / "unit.out", root / "cli.out", root / "native.out"]
    for suite in SUITES:
        paths.extend([root / f"{suite}-client.out", root / f"{suite}-server.out"])
    engines = ("postgres", "mysql", "tidb", "etcd")
    paths.extend(root / f"seed-{engine}-cli.out" for engine in engines)
    core = merge(paths)
    # A nested Go module has its own full -coverpkg inventory. Require
    # every engine and a disjoint namespace before combining the unions.
    seed = merge([root / f"seed-{engine}.out" for engine in ("unit", *engines)])
    prefix = MODULE + "/plugins/seed/"
    streams = merge([root / "transport.out"])
    base = MODULE + "/plugins/transport"
    packages = {base, base + "/kcp", base + "/quic", base + "/internal/accept"}
    if {k.rsplit("/", 1)[0] for k in streams} != packages:
        raise ValueError("unexpected or missing transport package")
    if any(k.startswith((prefix, base + "/")) for k in core) or any(not k.startswith(prefix) for k in seed):
        raise ValueError("unexpected module in coverage profile")
    return core | seed | streams


def report(blocks):
    packages = defaultdict(dict)
    with open("coverage.out", "w") as out:
        print("mode: atomic", file=out)
        for span, (size, hit) in sorted(blocks.items()):
            print(span, size, int(hit), file=out)
            packages[span.rsplit("/", 1)[0]][span] = size, hit
    hit, total = totals(blocks)
    # Truncate the displayed percentage so a failing result cannot show 85%.
    pct = f"{hit * 10000 // total / 100:.2f}%"
    rows = [f"## Go coverage: {hit}/{total} ({pct}) — minimum 85%",
            "", f"Revision: `{os.environ.get('GITHUB_SHA', 'local')}`", "",
            "| Package | Hit | Statements | Coverage |", "|---|---:|---:|---:|"]
    for name, entries in sorted(packages.items()):
        h, n = totals(entries)
        label = f"{100*h/n:.2f}%" if n else "n/a"
        rows.append(f"| `{name}` | {h} | {n} | {label} |")
    text = "\n".join(rows) + "\n"
    print(text)
    Path("coverage.md").write_text(text)
    if "GITHUB_STEP_SUMMARY" in os.environ:
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as summary:
            summary.write(text)
    if "GITHUB_OUTPUT" in os.environ:
        with open(os.environ["GITHUB_OUTPUT"], "a") as output:
            print(f"total={pct}", file=output)
    if not passes(hit, total):
        sys.exit(f"Coverage below 85%: {hit}/{total}. Need {(85*total+99)//100-hit} more covered statements at this size.")


if __name__ == "__main__":
    report(aggregate(Path(sys.argv[1])))
