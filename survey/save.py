"""Puts the results of the programs that were just tested into survey/results.json, next to those of the others, and makes
the data for the web page docs/fragile from all of them.

    python3 survey/save.py folder

The folder holds the files result-NAME.json that survey/run.py wrote.
"""
import glob, json, os, sys

from apps import APPS

here = os.path.dirname(os.path.abspath(__file__))
file = os.path.join(here, "results.json")
have = json.load(open(file)) if os.path.exists(file) else {}
for f in glob.glob(os.path.join(sys.argv[1], "**", "result-*.json"), recursive=True):
    r = json.load(open(f))
    have[r["app"]] = r
have = {n: have[n] for n in APPS if n in have}
small = lambda x: json.dumps(x, separators=(",", ":"), ensure_ascii=False)
with open(file, "w") as f:
    f.write("{\n" + ",\n".join(f"{json.dumps(n)}: {small(r)}" for n, r in have.items()) + "\n}\n")

rows = []
for n, r in have.items():
    cases = []
    for c in r["cases"]:
        case = {"name": c["name"], "values": c["values"], "patch": c["patch"]}
        for kind in ("short", "long"):
            if kind in c:
                case[kind] = {"lost": [x["lost"] for x in c[kind]["runs"]], "film": c[kind]["film"]}
        cases.append(case)
    # What it says about itself comes from the list, so that a better sentence doesn't need a new test.
    rows.append({"app": n, "title": APPS[n]["title"], "group": APPS[n]["group"], "note": APPS[n].get("note", ""), "about": APPS[n]["about"], "site": APPS[n]["site"],
                 "version": r["version"], "chart": r["chart"], "day": r["day"], "rate": r["rate"], "install": r["values"], "cases": cases})
with open(os.path.join(here, "..", "docs", "fragile", "results.js"), "w") as f:
    f.write("// Made by survey/save.py. The films are in hundredths of a second since the update.\n")
    f.write(f"const DAY = {json.dumps(max(r['day'] for r in have.values()))}, KUBERNETES = {json.dumps(max(r['kubernetes'] for r in have.values()))};\nconst RESULTS = [\n")
    f.write(",\n".join(small(r) for r in rows) + "\n];\n")
print(len(have), "programs")
