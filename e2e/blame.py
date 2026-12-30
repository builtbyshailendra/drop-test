"""Checks Drop Test's blame against the kernel.

The machine that runs a pod decides for every new connection which pod it goes to, and writes that down.
This reads those notes while Drop Test runs, and then compares: for each lost request on a new connection,
was it really an old pod, or really a new one? And was it that very pod?

Needs root, the "conntrack" program, and a cluster with one node that uses iptables or nftables (k3s, kind).
usage: blame.py [--kernel "docker exec kind-control-plane"] [--times 4] COMMAND...
COMMAND runs drop-test and has "--json FILE" in it. --kernel says how to get to the machine, if it's not this one.

Some requests get lost while an old pod and a new one are both deaf. Nobody can tell from outside which of them got
such a request, so some blame is wrong. A single run has few lost requests, and with bad luck many of that kind.
"""
import bisect, collections, json, re, signal, subprocess, sys, tempfile, time

command = sys.argv[1:]
there, times_to_run = [], 1
while command[0] in ("--kernel", "--times"):
    if command[0] == "--kernel":
        there = command[1].split()
    else:
        times_to_run = int(command[1])
    command = command[2:]
out = command[command.index("--json") + 1]
paper = tempfile.TemporaryFile("w+")
notes = subprocess.Popen(there + ["conntrack", "-E", "-e", "NEW", "-p", "tcp", "-o", "timestamp"], stdout=paper, stderr=subprocess.DEVNULL)
time.sleep(0.5)
rounds = []
for _ in range(times_to_run):
    subprocess.run(command, stdout=subprocess.DEVNULL)
    rounds += json.load(open(out))["rounds"]
notes.send_signal(signal.SIGINT)
notes.wait()
paper.seek(0)
chosen = collections.defaultdict(list)  # service address -> (time, pod address)
for line in paper:
    m = re.match(r"\[(\d+\.\d+)\].*? dst=(\S+) sport=(\d+) dport=(\d+) .*?src=(\S+) dst=\S+ sport=(\d+)", line)
    if m and m[2] != m[5]:  # the address was translated, so it was a service
        chosen[m[2]].append((float(m[1]) * 1e6, m[5]))
right = wrong = same_pod = unsure = 0
mistakes = collections.Counter()
for r in rounds:
    names = {p["ip"]: p["name"] for p in r["pods"] if p.get("ip")}
    old = {p["name"] for p in r["pods"] if p["old"]}
    events = sorted(e for l in chosen.values() for e in l if e[1] in names)
    times = [e[0] for e in events]
    for l in r["lost_requests"]:
        if l["open_connection"]:
            continue  # no new connection, so there is nothing to look up
        at = r["began_us"] + l["at"] * 1e6
        i = bisect.bisect_left(times, at - 500)
        if i >= len(times) or times[i] - at > 4000:
            unsure += 1
            continue
        true = names[events[i][1]]
        if l["pod"] and (true in old) == (l["pod"] in old):
            right += 1
            same_pod += true == l["pod"]
        else:
            wrong += 1
            mistakes[l["kind"], l["reason"]] += 1
print(json.dumps({"right reason": right, "wrong reason": wrong, "right pod too": same_pod, "not found": unsure,
                  "mistakes": {" ".join(k): v for k, v in mistakes.items()}}))
sys.exit(right + wrong < 50 or wrong > 0.15 * (right + wrong))
