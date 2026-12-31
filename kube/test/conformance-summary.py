"""Summarizes conformance.sh's JUnit reports as Markdown: totals, then
the failed tests grouped by SIG.
    python3 conformance-summary.py OUT"""

import collections
import glob
import os
import re
import sys
import xml.etree.ElementTree as ET


def cases(out):
    for path in sorted(glob.glob(os.path.join(out, "*", "junit*.xml"))):
        for tc in ET.parse(path).getroot().iter("testcase"):
            name = tc.get("name", "")
            if tc.find("skipped") is not None:
                state = "skipped"
            elif tc.find("failure") is not None or tc.find("error") is not None:
                state = "failed"
            else:
                state = "passed"
            if "[Conformance]" in name or "[Conformance]" in (tc.get("classname") or ""):
                yield name, state


def main(out):
    totals = collections.Counter()
    failed = collections.defaultdict(list)
    for name, state in cases(out):
        totals[state] += 1
        if state == "failed":
            sig = re.search(r"\[sig-([a-z-]+)\]", name)
            failed[sig.group(1) if sig else "other"].append(name)
    ran = totals["passed"] + totals["failed"]
    pct = 100.0 * totals["passed"] / ran if ran else 0.0
    print("# Conformance\n")
    print(f"{totals['passed']} of {ran} conformance tests pass ({pct:.1f}%); {totals['skipped']} skipped.\n")
    eco = os.path.join(out, "ecosystem.md")
    if os.path.exists(eco):
        print("## Helm and Argo CD\n")
        print(open(eco).read())
    if failed:
        print("## Failures by SIG\n")
        print("| SIG | Failed |\n|---|---|")
        for sig, names in sorted(failed.items(), key=lambda kv: -len(kv[1])):
            print(f"| {sig} | {len(names)} |")
        for sig, names in sorted(failed.items()):
            print(f"\n### {sig}\n")
            for n in sorted(names):
                print(f"- {n}")


if __name__ == "__main__":
    main(sys.argv[1])
