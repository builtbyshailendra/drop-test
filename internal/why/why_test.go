package why

import (
	"fmt"
	"strings"
	"testing"

	"github.com/builtbyshailendra/drop-test/internal/agent"
	"github.com/builtbyshailendra/drop-test/internal/kube"
	"github.com/builtbyshailendra/drop-test/internal/trial"
)

const never = 1e300

func span(from, to float64) []trial.Span {
	if to == never {
		to = trial.Never
	}
	return []trial.Span{{From: from, To: to}}
}

// line is a rollout of two pods at second 3. Every test changes what it's about.
//
//	old    gets traffic and answers until 5, is gone at 6
//	stays  is there all the time
//	new    listens at 4 and gets traffic from 5
func line() (t *trial.Timeline, old, stays, fresh *trial.Pod) {
	old = &trial.Pod{Name: "old", Old: true, Sent: span(0, 5), Hears: span(0, 5), Works: span(0, 5), Told: 5, Gone: 6}
	stays = &trial.Pod{Name: "stays", Old: true, Sent: span(0, never), Hears: span(0, never), Works: span(0, never), Told: trial.Never, Gone: trial.Never}
	fresh = &trial.Pod{Name: "new", Sent: span(5, never), Hears: span(4, never), Works: span(4, never), Told: trial.Never, Gone: trial.Never}
	return &trial.Timeline{What: "rollout", Changed: 3, Settled: 6, Quiet: 6, Length: 9, Wanted: 2, Pods: []*trial.Pod{old, stays, fresh}}, old, stays, fresh
}

func deployment(container, spec string) kube.Object {
	return trial.Clone(kube.Object{"spec": kube.Object{"template": kube.Object{"spec": kube.Object{
		"terminationGracePeriodSeconds": 30, "containers": []any{kube.Object{"name": "shop", "extra": container + spec}}}}}})
}

func lost(at, took float64, kind string) trial.Request {
	return trial.Request{At: at, Took: took, Kind: kind}
}

// Right after an old program ends, its pod refuses, just like a new pod that doesn't listen yet. Nobody can tell the two apart, so they
// have to share the blame.
func TestDoubtfulBlameIsShared(t *testing.T) {
	l, old, _, fresh := line()
	old.Empty = span(5, 5.5)
	fresh.Sent, fresh.Hears, fresh.Works = span(5, never), span(7, never), span(7, never)
	for i := range 20 {
		l.Requests = append(l.Requests, lost(5.1+float64(i)*0.02, 0, agent.Refused))
	}
	for i := range 20 { // now the old pod's address is gone, and the new one is alone
		l.Requests = append(l.Requests, lost(5.6+float64(i)*0.02, 0, agent.Refused))
	}
	count := map[string]int{}
	for _, x := range Explain(l, deployment("", ""), 80, "/").Lost {
		count[x.Reason+" "+x.Pod]++
	}
	if count[TooSoon+" old"] != 10 || count[TooEarly+" new"] != 30 {
		t.Errorf("%v", count)
	}
}

func TestOneReasonForEachLoss(t *testing.T) {
	for name, x := range map[string]struct {
		change func(t *trial.Timeline, old, stays, fresh *trial.Pod)
		lost   trial.Request
		want   string
		pod    string
	}{
		// HAProxy does this: no new connections, but one more request over each open one, and an end after 25 seconds.
		"cut on an open connection, long after its pod stopped listening": {
			func(_ *trial.Timeline, o, s, _ *trial.Pod) {
				o.Gone = 30
				s.Hears, s.Works, s.Told, s.Gone = span(0, 16), span(0, 16), 16, 41
			},
			trial.Request{At: 20, Took: 9.5, Kind: agent.Cut, Reused: true}, CutsOff, "old"},
		"cut on a new connection, when no pod has gone away": {
			func(_ *trial.Timeline, o, _, _ *trial.Pod) { o.Gone = 30 },
			lost(20, 9.5, agent.Cut), Unknown, ""},
		"refused when a new pod listened within the measuring error, and an old one just stopped": {
			func(_ *trial.Timeline, _, _, n *trial.Pod) {
				n.Sent, n.Hears, n.Works = span(5, never), span(5.01, never), span(5.01, never)
			},
			lost(5.03, 0, agent.Refused), TooSoon, "old"},
		"refused by a new pod that doesn't listen yet": {
			func(_ *trial.Timeline, _, _, n *trial.Pod) {
				n.Sent, n.Hears, n.Works = span(4, never), span(5.5, never), span(5.5, never)
			},
			lost(4.5, 0, agent.Refused), TooEarly, "new"},
		"an error from a new pod that isn't warm yet": {
			func(_ *trial.Timeline, _, _, n *trial.Pod) { n.Works = span(7, never) }, lost(6.2, 0.01, agent.ServerError), TooEarly, "new"},
		"nobody was there at first, and then a new pod that isn't warm yet gave an error": {
			func(_ *trial.Timeline, _, s, n *trial.Pod) {
				s.Sent, s.Hears, s.Works, s.Told, s.Gone = span(0, 3), span(0, 3), span(0, 3), 3, 4
				n.Sent, n.Hears, n.Works = span(7, never), span(6.5, never), span(8, never)
			}, lost(5.5, 2, agent.ServerError), TooEarly, "new"},
		"refused by an old pod that has stopped": {nil, lost(5.2, 0, agent.Refused), TooSoon, "old"},
		"silence, because the old pod is gone":   {nil, lost(6.3, 5, agent.NoConnect), TooSoon, "old"},
		"silence while a new pod is deaf too: it's the one that is gone": {
			func(_ *trial.Timeline, _, _, n *trial.Pod) { n.Hears, n.Works = span(7, never), span(7, never) }, lost(6.1, 5, agent.NoConnect), TooSoon, "old"},
		"dropped in the middle when the old pod stops": {nil, lost(4.9, 0.1, agent.Cut), CutsOff, "old"},
		"dropped when the time to finish is over": {
			func(_ *trial.Timeline, o, _, _ *trial.Pod) { o.Gone = 35.2 }, lost(4.8, 30.2, agent.Cut), Killed, "old"},
		"no pod at all": {
			func(_ *trial.Timeline, _, s, n *trial.Pod) {
				s.Sent, s.Hears, s.Works, s.Told, s.Gone = span(0, 3), span(0, 3), span(0, 3), 3, 4
				n.Sent = span(20, never)
			}, lost(18, 0, agent.Refused), Nobody, ""},
		"too slow because a pod is missing": {
			func(l *trial.Timeline, _, _, n *trial.Pod) { l.Wanted = 3 }, lost(5.5, 5, agent.TooSlow), TooFew, ""},
		"a pod that ended by itself": {
			func(_ *trial.Timeline, _, s, _ *trial.Pod) {
				s.Hears = []trial.Span{{From: 0, To: 4}, {From: 4.8, To: trial.Never}}
			}, lost(4.2, 0, agent.Refused), Restarted, "stays"},
		"lost before anything changed": {nil, lost(1, 0, agent.Refused), Already, ""},
		"an error without any reason":  {nil, lost(8, 0.01, agent.ServerError), Unknown, ""},
	} {
		t.Run(name, func(t *testing.T) {
			l, o, s, n := line()
			if x.change != nil {
				x.change(l, o, s, n)
			}
			l.Requests = []trial.Request{x.lost}
			f := Explain(l, deployment("", ""), 8080.0, "/")
			if f.Lost[0].Reason != x.want || f.Lost[0].Pod != x.pod {
				t.Errorf("%s by %q, not %s by %q", f.Lost[0].Reason, f.Lost[0].Pod, x.want, x.pod)
			}
			if len(f.Reasons) != 1 || f.Reasons[0].Lost != 1 || f.Reasons[0].Headline == "" {
				t.Errorf("%+v", f.Reasons)
			}
		})
	}
}

// A program may listen long before its pages work. Then the headline has to say both, or it hides the longer part.
func TestListeningIsNotWorking(t *testing.T) {
	l, _, _, n := line()
	n.Sent, n.Hears, n.Works = span(5, never), span(6.5, never), span(8, never)
	l.Requests = []trial.Request{lost(5.2, 0, agent.Refused), lost(7, 0.01, agent.ServerError)}
	f := Explain(l, deployment("", ""), 8080.0, "/")
	if want := "New pods get traffic up to 1.5 s before they listen, and 3.0 s before / works."; len(f.Reasons) != 1 || f.Reasons[0].Headline != want {
		t.Errorf("%+v", f.Reasons)
	}
	n.Works = span(6.55, never)
	if got := Explain(l, deployment("", ""), 8080.0, "/").Reasons[0].Headline; got != "New pods get traffic up to 1.5 s before they listen." {
		t.Error(got)
	}
}

// Errors that were there before the change aren't blamed on the change.
func TestBackgroundErrors(t *testing.T) {
	l, _, _, _ := line()
	l.Requests = []trial.Request{lost(1, 0.01, agent.ServerError), lost(8, 0.01, agent.ServerError)}
	f := Explain(l, deployment("", ""), 8080.0, "/")
	if len(f.Reasons) != 1 || f.Reasons[0].ID != Already || f.Reasons[0].Lost != 2 {
		t.Errorf("%+v", f.Reasons)
	}
}

func TestLagAndLongest(t *testing.T) {
	l, _, _, _ := line()
	l.Requests = []trial.Request{{At: 2, Took: 0.7, Kind: agent.OK}, lost(5.3, 0, agent.Refused), {At: 5.35, Took: 0.01, Kind: agent.OK, Twice: true}}
	f := Explain(l, deployment("", ""), 8080.0, "/")
	if fmt.Sprintf("%.1f %.1f %d", f.Lag, f.Longest, f.Twice) != "0.3 0.7 1" {
		t.Errorf("lag %v, longest %v, twice %d", f.Lag, f.Longest, f.Twice)
	}
	if !f.Has("sent-twice") {
		t.Error("nothing says that a request was sent twice")
	}
}

// A rollout can lose nothing and still make people wait. The report has to say so.
func TestWaiting(t *testing.T) {
	l, _, _, _ := line()
	l.Requests = []trial.Request{{At: 1, Took: 0.3, Kind: agent.OK}, {At: 3.5, Took: 0.4, Kind: agent.OK}, {At: 4, Took: 2.1, Kind: agent.OK}, {At: 4.1, Took: 3.1, Kind: agent.OK}}
	f := Explain(l, deployment("", ""), 8080.0, "/")
	if len(f.Waited) != 2 || !f.Has("waited") || f.Remarks[0].Headline != "2 more got an answer, but had to wait for it for up to 3.1 s." {
		t.Errorf("%+v", f.Remarks)
	}
	// A page that is always slow isn't the rollout's fault.
	l.Requests[0].Took = 3
	if f := Explain(l, deployment("", ""), 8080.0, "/"); len(f.Waited) != 0 {
		t.Errorf("%+v", f.Remarks)
	}
}

func TestARolloutThatNeverFinishes(t *testing.T) {
	l, _, _, n := line()
	l.Settled = trial.Never
	n.Exits = []trial.Exit{{Code: 137, Reason: "Error"}}
	l.Events = []string{"new: Unhealthy: Liveness probe failed: connection refused"}
	f := Explain(l, deployment("", ""), 8080.0, "/")
	if !f.Has(Stuck) || !strings.Contains(strings.Join(f.Reasons[0].Evidence, " "), "137") || !strings.Contains(strings.Join(f.Reasons[0].Evidence, " "), "Liveness") {
		t.Errorf("%+v", f.Reasons)
	}
}

func TestWaits(t *testing.T) {
	for want, preStop := range map[int]kube.Object{
		0:  {},
		7:  {"sleep": kube.Object{"seconds": 7}},
		10: {"exec": kube.Object{"command": []any{"sleep", "10"}}},
		15: {"exec": kube.Object{"command": []any{"/bin/sh", "-c", "/bin/sleep 15 && nginx -s quit"}}},
	} {
		if got := Waits(trial.Clone(kube.Object{"lifecycle": kube.Object{"preStop": preStop}})); got != want {
			t.Errorf("%v: %d, not %d", preStop, got, want)
		}
	}
}
