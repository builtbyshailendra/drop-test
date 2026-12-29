// Package trial changes a deployment while requests come in, and writes down what happened to every pod and request.
package trial

import (
	"math"
	"sort"
)

// Never is the end of something that didn't end.
var Never = math.Inf(1)

// Span is a stretch of time, in seconds since the start of the trial.
type Span struct{ From, To float64 }

// Has says if t is inside the span.
func (s Span) Has(t float64) bool { return t >= s.From && t < s.To }

// Pod is what is known about one pod.
type Pod struct {
	Name  string
	IP    string
	Old   bool   // it was there before the change
	Sent  []Span // Kubernetes sends traffic here, as far as the list of endpoints says
	Hears []Span // it accepts connections
	Works []Span // it gives whole answers below 500
	Empty []Span // it's there, but no program listens in it
	Gone  float64
	// Told is when it was told to go. Never if it wasn't.
	Told  float64
	Exits []Exit
}

// Exit is the end of one of the pod's containers.
type Exit struct {
	Code   int
	Reason string
}

// Request is one request to the service. Times are seconds.
type Request struct {
	At, Took float64
	Kind     string
	Status   int
	Reused   bool // over a connection that was open already
	Twice    bool // that connection closed, so the request was sent again
}

// Timeline is everything that happened in one trial.
type Timeline struct {
	What     string // "rollout", "scale" or "evict"
	Began    int64  // the start, in microseconds since 1970, on the clock of the machine that the helper pod ran on
	Changed  float64
	Settled  float64 // when the cluster called it done. Never if it didn't in time
	Quiet    float64 // when all pods really answered
	Length   float64
	Wanted   int     // how many pods there should be
	Error    float64 // how far the two clocks may be apart
	Pods     []*Pod
	Requests []Request
	Events   []string // warnings from the cluster about these pods
}

// Lost returns the requests that got no good answer.
func (t *Timeline) Lost() []Request {
	var out []Request
	for _, r := range t.Requests {
		if r.Kind != "ok" {
			out = append(out, r)
		}
	}
	return out
}

func on(spans []Span, t float64) bool {
	for _, s := range spans {
		if s.Has(t) {
			return true
		}
	}
	return false
}

// SentAt says if Kubernetes sent traffic to the pod at t.
func (p *Pod) SentAt(t float64) bool { return on(p.Sent, t) }

// HearsAt says if the pod accepted connections at t.
func (p *Pod) HearsAt(t float64) bool { return on(p.Hears, t) }

// EmptyAt says if the pod was there at t, but had no program that listened.
func (p *Pod) EmptyAt(t float64) bool { return on(p.Empty, t) }

// WorksAt says if the pod gave good answers at t.
func (p *Pod) WorksAt(t float64) bool { return on(p.Works, t) }

// First is the start of the first span, or Never.
func First(s []Span) float64 {
	if len(s) == 0 {
		return Never
	}
	return s[0].From
}

// Last is the end of the last span, or 0.
func Last(s []Span) float64 {
	if len(s) == 0 {
		return 0
	}
	return s[len(s)-1].To
}

// turn records that something began or ended at t.
func turn(spans []Span, t float64, yes bool) []Span {
	n := len(spans)
	open := n > 0 && spans[n-1].To == Never
	switch {
	case yes && !open:
		return append(spans, Span{t, Never})
	case !yes && open:
		spans[n-1].To = t
	}
	return spans
}

// SentCount is how many pods got traffic at t.
func (t *Timeline) SentCount(at float64) int {
	n := 0
	for _, p := range t.Pods {
		if p.SentAt(at) {
			n++
		}
	}
	return n
}

// order sorts pods: the old ones first, then by the time they first answered.
func (t *Timeline) order() {
	sort.SliceStable(t.Pods, func(i, j int) bool {
		a, b := t.Pods[i], t.Pods[j]
		if a.Old != b.Old {
			return a.Old
		}
		if a.Old && a.Told != b.Told {
			return a.Told < b.Told
		}
		return First(a.Hears) < First(b.Hears)
	})
}
