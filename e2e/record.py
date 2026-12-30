"""Records a real rollout for every combination of settings that the page offers, and writes them to docs/rollouts.js.
The workflow "record" on GitHub does this on a new cluster.

The cluster needs the image shop:test, which is built from the folder "shop". On kind:

    docker build -t shop:test -f shop/Dockerfile . && kind load docker-image shop:test busybox:1.37
    go build -o drop-test . && python3 e2e/record.py ./drop-test

Each combination runs three times, and the one with the middle number of lost requests is kept.
"""
import argparse, itertools, json, os, subprocess, sys, tempfile

args = argparse.ArgumentParser()
args.add_argument("program")
args.add_argument("--kubectl", default="kubectl")
args.add_argument("--helper", default="copy:busybox:1.37")
args.add_argument("--times", type=int, default=3)
args.add_argument("--only", help="a combination like 0000")
args.add_argument("--raw", default=tempfile.mkdtemp(), help="a folder for everything that was measured")
args.add_argument("--out", default=os.path.join(os.path.dirname(__file__), "..", "docs", "rollouts.js"))
args = args.parse_args()

# The choices on the page, in the order of the digits in a combination's name.
STRATEGY = [{"type": "RollingUpdate"}, {"type": "Recreate"}]
PROBE = [None, "/alive", "/"]
WAIT = [0, 5]
STOP = ["die", "finish"]
SPACE = "drop-test-record"


def kubectl(*words, text=None, check=True):
    return subprocess.run(args.kubectl.split() + list(words), input=text, text=True, capture_output=True, check=check).stdout


def shop(strategy, probe, wait, stop):
    # It takes 1.5 s until the program listens, and another 1.5 s until its pages work. /alive says yes in between.
    env = {"START": "1.5", "WARMUP": "1.5", "ON_SIGTERM": stop}
    box = {"name": "shop", "image": "shop:test", "imagePullPolicy": "Never", "ports": [{"name": "http", "containerPort": 8080}],
           "env": [{"name": k, "value": v} for k, v in env.items()]}
    if probe:
        box["readinessProbe"] = {"httpGet": {"path": probe, "port": "http"}, "periodSeconds": 1}
    if wait:
        box["lifecycle"] = {"preStop": {"sleep": {"seconds": wait}}}
    labels = {"app": "shop"}
    return json.dumps({"apiVersion": "v1", "kind": "List", "items": [
        {"apiVersion": "apps/v1", "kind": "Deployment", "metadata": {"name": "shop"}, "spec": {
            "replicas": 1, "strategy": strategy, "selector": {"matchLabels": labels},
            "template": {"metadata": {"labels": labels}, "spec": {"containers": [box]}}}},
        {"apiVersion": "v1", "kind": "Service", "metadata": {"name": "shop"}, "spec": {"selector": labels, "ports": [{"port": 80, "targetPort": "http"}]}}]})


def short(result):
    """Only what the page draws. Times are in hundredths of a second since the change."""
    r = result["rounds"][0]
    at = lambda x: None if x is None else round((x - r["changed"]) * 100)
    first, last = max(0, r["changed"] - 1), min(r["length"], r["quiet"] + 1)
    names = [p["name"] for p in r["pods"]]
    why = [x["id"] for x in r["reasons"]]
    waits = [(w["at"], w["at"] + w["took"]) for w in r["waited"]]
    spans = lambda s: [[at(max(a, first)), at(min(last, last if b is None else b))] for a, b in s if a < last and (b is None or b > first)]
    return {
        "all": r["requests"], "lost": [[at(l["at"]), names.index(l["pod"]) if l["pod"] else -1, why.index(l["reason"])] for l in r["lost_requests"]],
        "from": at(first), "to": at(last),
        # how many had to wait for their answer, for how long at most, and how many of them were waiting at each tenth of a second
        "waited": [len(waits), max((b - a for a, b in waits), default=0), [sum(a <= first + i / 10 < b for a, b in waits) for i in range(int((last - first) * 10) + 1)] if waits else []],
        "pods": [{"old": p["old"], "sent": spans(p["gets_traffic"]), "works": spans(p["answers"]), "late": at(p["last_late_request"] or None)} for p in r["pods"]],
        "why": [[x["lost"], x["says"], x["evidence"] or []] for x in r["reasons"]], "also": [x["says"] for x in r["remarks"] if x["id"] != "waited"]}


kubectl("delete", "namespace", SPACE, "--ignore-not-found")
kubectl("create", "namespace", SPACE)
rollouts = {}
try:
    for digits in itertools.product(*(range(len(x)) for x in (STRATEGY, PROBE, WAIT, STOP))):
        name = "".join(map(str, digits))
        if args.only and args.only != name:
            continue
        a, b, c, d = digits
        kubectl("apply", "-n", SPACE, "-f", "-", text=shop(STRATEGY[a], PROBE[b], WAIT[c], STOP[d]))
        # Fields that are gone from the settings have to go from the cluster too, and apply does that.
        kubectl("rollout", "status", "deploy/shop", "-n", SPACE, "--timeout=120s")
        runs = []
        for n in range(args.times):
            file = os.path.join(args.raw, f"{name}-{n}.json")
            subprocess.run([args.program, "deploy/shop", "-n", SPACE, "--kubectl", args.kubectl, "--helper-image", args.helper, "--replicas", "3",
                            "--no-fix", "--json", file, "--patch", ""], stdout=subprocess.DEVNULL)
            runs.append(json.load(open(file)))
        runs.sort(key=lambda r: r["rounds"][0]["lost"])
        rollouts[name] = short(runs[len(runs) // 2])
        print(name, STRATEGY[a]["type"], PROBE[b], WAIT[c], STOP[d], [f"{r['rounds'][0]['lost']} of {r['rounds'][0]['requests']}, {len(r['rounds'][0]['waited'])} waited" for r in runs],
              [w[:2] for w in rollouts[name]["why"]], flush=True)
finally:
    kubectl("delete", "namespace", SPACE, "--wait=false", check=False)
version = json.loads(subprocess.run(args.kubectl.split() + ["version", "-o", "json"], text=True, capture_output=True).stdout)["serverVersion"]["gitVersion"]
with open(args.out, "w") as f:
    f.write("// Made by e2e/record.py on a real cluster. Times are in hundredths of a second since the change.\n")
    f.write(f"const KUBERNETES = {json.dumps(version)};\nconst ROLLOUTS = {{\n")
    f.write(",\n".join(f"  {json.dumps(k)}: {json.dumps(v, separators=(',', ':'), ensure_ascii=False)}" for k, v in rollouts.items()))
    f.write("\n};\n")
