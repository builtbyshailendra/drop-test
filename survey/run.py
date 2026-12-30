"""Installs one program from its official Helm chart, updates it while requests come in, and counts what gets lost.

    kind create cluster
    docker build -t shop:test -f shop/Dockerfile . && kind load docker-image shop:test
    go build -o drop-test . && python3 survey/run.py traefik

The programs are listed in survey/apps.py. The workflow "survey" on GitHub tests all of them, each on its own new cluster.
"""
import argparse, json, os, re, subprocess, sys, tempfile, time

from apps import APPS, LONG, SHORT

sys.path.append(os.path.join(os.path.dirname(__file__), "..", "e2e"))
from film import film

args = argparse.ArgumentParser()
args.add_argument("app", nargs="?")
args.add_argument("--list", metavar="PATTERN", help="print the names of the programs that match, as JSON")
args.add_argument("--times", type=int, default=5, help="updates for each setting")
args.add_argument("--program", default="./drop-test")
args.add_argument("--helper", default="copy:busybox:1.37")
args.add_argument("--set", action="append", default=[], metavar="KEY=VALUE", help="another value for the chart")
args.add_argument("--chart", help="take the chart from this folder instead")
args.add_argument("--raw", default=tempfile.mkdtemp(), help="a folder for everything that was measured")
args.add_argument("--out", help="write the result to this file")
args = args.parse_args()
if args.list is not None:
    print(json.dumps([n for n in APPS if re.search(args.list or ".", n)]))
    sys.exit()

app, space = APPS[args.app], args.app

SHOP = """
apiVersion: apps/v1
kind: Deployment
metadata: {name: shop}
spec:
  replicas: 3
  selector: {matchLabels: {app: shop}}
  template:
    metadata: {labels: {app: shop}}
    spec:
      containers:
        - {name: shop, image: "shop:test", imagePullPolicy: Never, ports: [{name: http, containerPort: 8080}], readinessProbe: {httpGet: {path: /, port: http}, periodSeconds: 1}}
---
apiVersion: v1
kind: Service
metadata: {name: shop}
spec: {selector: {app: shop}, ports: [{name: http, port: 80, targetPort: http}]}
"""

POSTGRES = """
apiVersion: v1
kind: Secret
metadata: {name: postgres}
stringData: {username: postgres, password: test}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: postgres}
spec:
  selector: {matchLabels: {app: postgres}}
  template:
    metadata: {labels: {app: postgres}}
    spec:
      containers:
        - {name: postgres, image: "postgres:17-alpine", env: [{name: POSTGRES_PASSWORD, value: test}], readinessProbe: {exec: {command: [pg_isready, -U, postgres]}, periodSeconds: 1}}
---
apiVersion: v1
kind: Service
metadata: {name: postgres}
spec: {selector: {app: postgres}, ports: [{port: 5432}]}
"""


def run(*words, text=None, check=True):
    r = subprocess.run(words, input=text, text=True, capture_output=True)
    if check and r.returncode:
        raise SystemExit(f"{' '.join(words)[:300]}\n{r.stdout[-1500:]}{r.stderr[-3000:]}")
    return r.stdout


def kubectl(*words, **more):
    return run("kubectl", "-n", space, *words, **more)


def install(name, chart, repo, namespace, *values, version=None, folder=None):
    words = ["helm", "upgrade", "--install", name, folder or chart, "-n", namespace, "--create-namespace", "--wait", "--timeout", "8m"]
    if repo and not folder:
        words += ["--repo", repo]
    if version and not folder:
        words += ["--version", version]
    for v in values:
        f = tempfile.NamedTemporaryFile("w", suffix=".yaml", delete=False)
        f.write(v)
        f.close()
        words += ["-f", f.name]
    for s in args.set:
        words += ["--set", s]
    run(*words)


def apply(text):
    """Applies objects. A controller may need a moment until it accepts them."""
    for n in range(12):
        r = subprocess.run(["kubectl", "-n", space, "apply", "--server-side", "--force-conflicts", "-f", "-"], input=text, text=True, capture_output=True)
        if r.returncode == 0:
            return
        time.sleep(5)
    raise SystemExit(r.stderr[-3000:])


def deployment():
    return json.loads(kubectl("get", "deployment", app["deployment"], "-o", "json"))


def quiet():
    """Waits until the last rollout is over and all old pods are gone."""
    for _ in range(100): # some gateways are created by a controller, a moment later
        if kubectl("get", "deployment", app["deployment"], "--ignore-not-found", "-o", "name"):
            break
        time.sleep(3)
    kubectl("rollout", "status", "deployment", app["deployment"], "--timeout=8m")
    d = deployment()
    labels = ",".join(f"{k}={v}" for k, v in d["spec"]["selector"]["matchLabels"].items())
    for _ in range(200):
        pods = kubectl("get", "pods", "-l", labels, "-o", "name").split()
        if len(pods) == d["spec"]["replicas"]:
            return
        time.sleep(3)
    raise SystemExit("the old pods don't go away")


def measure(name, ask, *more):
    """Updates the program several times, one after the other."""
    words = [args.program, "deploy/" + app["deployment"], "-n", space, "--live", "--no-fix", "--patch", "", "--helper-image", args.helper,
             "--service", app["service"], "--port", app["port"], "--path", ask["path"], "--expect", "200", *more]
    for k, v in ask.get("headers", {}).items():
        words += ["--header", f"{k}: {v}"]
    for k in ("data", "check"):
        if k in ask:
            words += ["--" + k, ask[k]]
    if "update" in app:
        words += ["--with", app["update"]]
    runs, films = [], []
    for n in range(max(args.times, app.get("times", 0))):
        quiet()
        file = os.path.join(args.raw, f"{args.app}-{name}-{n}.json".replace(" ", "-"))
        r = subprocess.run([*words, "--json", file], text=True, capture_output=True)
        if r.returncode > 1:
            raise SystemExit(f"{r.stdout[-3000:]}\n{r.stderr[-3000:]}")
        x = json.load(open(file))["rounds"][0]
        ways, took = {}, sorted(l["took"] for l in x["lost_requests"])
        for l in x["lost_requests"]:
            way = l["kind"] + (f" ({l['status']})" if l.get("status") else "")
            ways[way] = ways.get(way, 0) + 1
        runs.append({"lost": x["lost"], "requests": x["requests"], "seconds": x["settled"] and round(x["settled"] - x["changed"], 1), "ways": ways, "took": took,
                     "waited": len(x["waited"]), "sent_twice": x["sent_twice"], "reasons": [[y["id"], y["lost"], y["says"], y["evidence"] or []] for y in x["reasons"]],
                     "remarks": [y["says"] for y in x["remarks"]]})
        films.append(film(x))
        print(f"  {name} {n + 1}: {x['lost']} of {x['requests']} lost {ways or ''}" + (f", after {took[0]:.0f} to {took[-1]:.0f} s" if took else ""), *(f"\n      {y['lost']}  {y['says']}" for y in x["reasons"]), flush=True)
    middle = sorted(range(len(runs)), key=lambda n: runs[n]["lost"])[len(runs) // 2]
    return {"runs": runs, "film": films[middle]}


def settings():
    """What the deployment says about starting and stopping."""
    d = deployment()["spec"]
    pod = d["template"]["spec"]
    return {"pods": d["replicas"], "strategy": d.get("strategy"), "grace": pod.get("terminationGracePeriodSeconds"), "containers": [
        {k: c[k] for k in ("name", "image", "readinessProbe", "startupProbe", "lifecycle") if k in c} for c in pod["containers"]]}


def main():
    run("kubectl", "create", "namespace", space)
    kubectl("apply", "-f", "-", text=SHOP)
    kubectl("rollout", "status", "deployment/shop", "--timeout=3m")
    for x in app.get("first", []):
        if x == "postgres":
            kubectl("apply", "-f", "-", text=POSTGRES)
            kubectl("rollout", "status", "deployment/postgres", "--timeout=3m")
        elif isinstance(x, str):
            run("kubectl", "apply", "--server-side", "-f", x)
        else:
            name, chart, repo, namespace = x
            install(name, chart, repo, namespace)
    result = {"app": args.app, "title": app["title"], "group": app["group"], "site": app["site"], "note": app.get("note", ""), "about": app["about"], "rate": app.get("rate", 100), "cases": []}

    def case(name, *values, patch=None):
        print(name, flush=True)
        install(args.app, *app["chart"], space, app["values"], *values, version=app["version"], folder=args.chart)
        if app.get("also"):
            apply(app["also"])
        if patch:
            kubectl("patch", "deployment", app["deployment"], "--patch", patch)
        quiet()
        now = {"name": name, "values": [v.strip() for v in values], "patch": patch and patch.strip(), "settings": settings()}
        now["short"] = measure(name + " short", app.get("ask") or SHORT, "--rate", str(app.get("rate", 100)))
        # An answer that takes 20 seconds. Five of them begin every second, so about a hundred are on their way at any time.
        if app.get("long", LONG):
            now["long"] = measure(name + " long", app.get("long", LONG), "--rate", "5", "--timeout", "60s", "--contain", "theend")
        result["cases"].append(now)

    if app.get("before"):
        case(*app["before"])
    case("as installed")
    if app.get("fix"):
        case("with the fix", app["fix"])
    elif app.get("patch"):
        case("with the fix", patch=app["patch"])

    release = [r for r in json.loads(run("helm", "list", "-n", space, "-o", "json")) if r["name"] == args.app][0]
    result.update(chart=release["chart"], version=release["app_version"], source=app["chart"], values=app["values"].strip(), day=time.strftime("%Y-%m-%d", time.gmtime()),
                  kubernetes=json.loads(run("kubectl", "version", "-o", "json"))["serverVersion"]["gitVersion"])
    print(json.dumps({k: v for k, v in result.items() if k != "cases"}, indent=1))
    if args.out:
        with open(args.out, "w") as f:
            json.dump(result, f, indent=1)
    summary = [f"### {app['title']} {release['chart']} ({release['app_version']})", "", "| | Lost in each update | Why |", "|---|---|---|"]
    for c in result["cases"]:
        for kind in ("short", "long"):
            why = {}
            for r in c.get(kind, {"runs": []})["runs"]:
                for y in r["reasons"]:
                    why[y[2]] = why.get(y[2], 0) + y[1]
            if kind in c:
                summary.append(f"| {c['name']}, {kind} answers | {', '.join(str(r['lost']) + ' of ' + str(r['requests']) for r in c[kind]['runs'])} | {'<br>'.join(f'{n}: {w}' for w, n in why.items())} |")
    if os.getenv("GITHUB_STEP_SUMMARY"):
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as f:
            f.write("\n".join(summary) + "\n")


try:
    main()
except SystemExit as e:
    if e.code:
        print(e.code)
        state = "\n".join([str(e.code), run("kubectl", "get", "pods", "-A", "-o", "wide", check=False),
                           kubectl("get", "events", "--sort-by=.lastTimestamp", check=False)[-4000:],
                           kubectl("logs", "deployment/" + app["deployment"], "--all-containers", "--tail=40", check=False)[-4000:]])
        print(state)
        if os.getenv("GITHUB_STEP_SUMMARY"):
            with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as f:
                f.write(f"### {app['title']} didn't work\n\n```\n{state}\n```\n")
        sys.exit(1)
