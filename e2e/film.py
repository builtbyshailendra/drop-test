"""Turns one round of Drop Test's JSON into the little film that the web pages draw."""


def film(r):
    """Only what is drawn. Times are in hundredths of a second since the change."""
    at = lambda x: None if x is None else round((x - r["changed"]) * 100)
    first, last = max(0, r["changed"] - 1), min(r["length"], r["quiet"] + 1)
    names = [p["name"] for p in r["pods"]]
    why = [x["id"] for x in r["reasons"]]
    waits = [(w["at"], w["at"] + w["took"]) for w in r["waited"]]
    spans = lambda s: [[at(max(a, first)), at(min(last, last if b is None else b))] for a, b in s if a < last and (b is None or b > first)]
    return {
        # when it was sent, which pod is to blame, why, and after how many hundredths of a second it ended
        "all": r["requests"], "lost": [[at(l["at"]), names.index(l["pod"]) if l["pod"] else -1, why.index(l["reason"]), round(l["took"] * 100)] for l in r["lost_requests"]],
        "from": at(first), "to": at(last),
        # how many had to wait for their answer, for how long at most, and how many of them were waiting at each tenth of a second
        "waited": [len(waits), max((b - a for a, b in waits), default=0), [sum(a <= first + i / 10 < b for a, b in waits) for i in range(int((last - first) * 10) + 1)] if waits else []],
        "pods": [{"old": p["old"], "sent": spans(p["gets_traffic"]), "works": spans(p["answers"]), "late": at(p["last_late_request"] or None),
                  "told": at(p["told_to_go"]), "gone": at(p["gone"])} for p in r["pods"]],
        "why": [[x["lost"], x["says"], x["evidence"] or []] for x in r["reasons"]], "also": [x["says"] for x in r["remarks"] if x["id"] != "waited"]}
