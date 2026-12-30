"""Puts the results of the programs that were just tested into survey/results.json, next to those of the others.

    python3 survey/save.py folder

The folder holds the files result-NAME.json that survey/run.py wrote.
"""
import glob, json, os, sys

from apps import APPS

file = os.path.join(os.path.dirname(os.path.abspath(__file__)), "results.json")
have = json.load(open(file)) if os.path.exists(file) else {}
for f in glob.glob(os.path.join(sys.argv[1], "**", "result-*.json"), recursive=True):
    r = json.load(open(f))
    have[r["app"]] = r
with open(file, "w") as f:
    f.write("{\n" + ",\n".join(f"{json.dumps(n)}: {json.dumps(have[n], separators=(',', ':'), ensure_ascii=False)}" for n in APPS if n in have) + "\n}\n")
print(len(have), "programs")
