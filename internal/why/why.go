// Package why finds the reason for every lost request, by comparing two things about each pod:
// when Kubernetes sent it traffic, and when it really answered.
package why

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/builtbyshailendra/drop-test/internal/agent"
	"github.com/builtbyshailendra/drop-test/internal/kube"
	"github.com/builtbyshailendra/drop-test/internal/trial"
)

// The reasons that Drop Test knows.
const (
	Already   = "already-broken"    // requests are lost even when nothing changes
	Nobody    = "nobody-home"       // no pod at all was in the service
	TooEarly  = "ready-too-early"   // a new pod got traffic before it could answer
	TooSoon   = "stops-too-soon"    // a leaving pod stopped answering while traffic was still on its way
	CutsOff   = "cuts-off"          // a leaving pod dropped requests that it was working on
	Killed    = "killed-at-the-end" // the time to finish ran out
	Deaf      = "ignores-stop"      // the program didn't react when it was told to stop
	Stuck     = "never-finished"    // the new pods didn't become ready
	Restarted = "restarted"         // a pod ended although nobody told it to
	TooFew    = "too-few-left"      // the pods that were left couldn't keep up
	Unknown   = "unknown"
)

// Reason is one cause, with what it cost.
type Reason struct {
	ID       string
	Lost     int
	Headline string
	Evidence []string
}

// Lost is one lost request with its reason. Pod is the pod that is to blame, or empty.
type Lost struct {
	trial.Request
	Reason string
	Pod    string
}

// Finding is everything that came out of one timeline.
type Finding struct {
	Lost    []Lost
	Reasons []Reason
	Remarks []Reason // things that lost nothing, and are worth knowing
	Twice   int      // requests that got an answer only when they were sent a second time
	Lag     float64  // how long after a pod was told to go requests still went to it
	Longest float64  // the longest good answer
	// Waited are requests that did get a good answer, but much later than any before the change.
	Waited []trial.Request
	// Late says for each old pod when the last request came that it didn't answer. By then the list of endpoints
	// didn't have the pod any more, but the machines that pass requests on didn't know that yet.
	Late map[string]float64
}

const slack = 0.06 // seconds. Pods are knocked on every 0.02 seconds, and the two clocks are compared to about this

const unlisted = 2 // seconds after which every machine knows that a pod was told to go

// Explain names a reason for every lost request.
func Explain(t *trial.Timeline, deployment kube.Object, port any, path string) *Finding {
	f := &Finding{Late: map[string]float64{}}
	usual := 0.0
	for _, r := range t.Requests {
		if r.Kind == agent.OK && r.At < t.Changed {
			usual = max(usual, r.Took)
		}
	}
	for _, r := range t.Requests {
		if r.Kind == agent.OK && r.At >= t.Changed && r.Took > usual+0.5 {
			f.Waited = append(f.Waited, r)
		}
		if r.Kind == agent.OK && r.Took > f.Longest {
			f.Longest = r.Took
		}
		if r.Kind == agent.OK && r.Twice {
			f.Twice++
		}
	}
	grace := float64(trial.Number(deployment, 30, "spec", "template", "spec", "terminationGracePeriodSeconds"))
	before := map[string]int{}
	for n, r := range t.Lost() {
		if r.At+r.Took < t.Changed {
			before[r.Kind]++
			f.Lost = append(f.Lost, Lost{r, Already, ""})
			continue
		}
		reason, pod := one(t, r, grace, n)
		if reason == Unknown && before[r.Kind] > 0 {
			reason = Already
		}
		f.Lost = append(f.Lost, Lost{r, reason, pod})
	}
	for _, l := range f.Lost {
		if l.Reason == TooSoon || l.Reason == CutsOff && !l.Reused {
			for _, p := range t.Pods {
				if p.Name == l.Pod && p.Told != trial.Never {
					f.Lag = max(f.Lag, l.At-p.Told)
					f.Late[p.Name] = max(f.Late[p.Name], l.At)
				}
			}
		}
	}
	if before[agent.ServerError] > 0 { // it also gives errors by chance, so an error doesn't say anything about a leaving pod
		for i := range f.Lost {
			if l := &f.Lost[i]; l.Kind == agent.ServerError && l.Reason != TooEarly {
				l.Reason, l.Pod = Already, ""
			}
		}
	}
	f.reasons(t, deployment, trial.Program(deployment, port), path, grace)
	return f
}

// one finds the reason for the nth lost request.
func one(t *trial.Timeline, r trial.Request, grace float64, n int) (reason, pod string) {
	from, to := r.At, r.At+r.Took
	switch r.Kind {
	case agent.Refused, agent.Unreachable, agent.NoConnect:
		// It didn't reach any program. If the service has pods, then either a new one doesn't listen yet, or an old one
		// doesn't any more.
		// The way it failed says which: a pod that exists refuses at once, and one that is gone says nothing at all.
		if t.SentCount(from) == 0 {
			return Nobody, ""
		}
		early, late := starting(t, from), leaving(t, from)
		if late != nil {
			// A gap that is smaller than the measuring error doesn't prove anything, if there is a better explanation.
			early = slices.DeleteFunc(early, func(p *trial.Pod) bool {
				return r.Kind != agent.Refused || trial.First(p.Hears)-trial.First(p.Sent) <= slack
			})
		}
		if len(early) > 0 {
			// A pod whose program has just ended refuses too, for a moment. Any of them may have got the request, so they take
			// turns, and each gets its share of the blame.
			for _, p := range t.Pods {
				if p.Told <= from && from < p.Told+unlisted && p.EmptyAt(from) {
					early = append(early, p)
				}
			}
			if p := early[n%len(early)]; p.Told > from {
				return TooEarly, p.Name
			} else {
				return TooSoon, p.Name
			}
		}
		if late != nil {
			return TooSoon, late.Name
		}
		if p := ended(t, from, to); p != nil {
			return Restarted, p.Name
		}
	case agent.Cut, agent.CutIdle, agent.Incomplete:
		// A program had it and dropped it. Which pod went away in the middle?
		var best *trial.Pod
		nearest := math.Inf(1)
		for _, p := range t.Pods {
			stopped := min(trial.Last(p.Hears), p.Gone) // no new connections after that
			if p.Told == trial.Never || stopped == trial.Never {
				continue
			}
			// Over an open connection, a pod gets requests until its very end.
			if from > stopped+slack && !r.Reused || from > p.Gone+slack && r.Kind != agent.CutIdle {
				continue
			}
			if p.Told+grace-0.7 <= to && to <= p.Gone+2 {
				return Killed, p.Name
			}
			// Programs drop what they have when they stop listening, or when they end.
			if near := min(math.Abs(to-stopped), math.Abs(to-p.Gone)); to >= stopped-slack && to <= p.Gone+1 && near < nearest {
				best, nearest = p, near
			}
		}
		if best != nil {
			return CutsOff, best.Name
		}
		if p := ended(t, from, to); p != nil {
			return Restarted, p.Name
		}
	case agent.ServerError, agent.TooSlow:
		// A program answered badly or not at all.
		for _, p := range t.Pods {
			if p.SentAt(from) && from < trial.First(p.Works)+slack && !p.Old {
				return TooEarly, p.Name
			}
			// If nobody was there at first, it had to try again and again to get a connection. The error comes from the pod that took it.
			if r.Kind == agent.ServerError && t.SentCount(from) == 0 && !p.Old && p.HearsAt(to) && !p.WorksAt(to) {
				return TooEarly, p.Name
			}
		}
		if t.SentCount(from) == 0 {
			return Nobody, ""
		}
		if r.Kind == agent.ServerError {
			for _, p := range t.Pods {
				if p.Told <= from && p.HearsAt(from) && !p.WorksAt(from) { // it still listens, but only to say no
					return TooSoon, p.Name
				}
			}
		}
		if t.SentCount(from) < t.Wanted {
			return TooFew, ""
		}
		if r.Kind == agent.TooSlow { // the pods may still be working off what piled up when there were fewer of them
			for at := from - 10; at < to; at += 0.1 {
				if at > t.Changed && t.SentCount(at) < t.Wanted {
					return TooFew, ""
				}
			}
		}
	}
	return Unknown, ""
}

// starting finds the pods that get traffic and have never listened yet.
func starting(t *trial.Timeline, at float64) []*trial.Pod {
	var out []*trial.Pod
	for _, p := range t.Pods {
		if p.SentAt(at) && at < trial.First(p.Hears)+slack {
			out = append(out, p)
		}
	}
	return out
}

// leaving finds a pod that was told to go and doesn't listen any more, while requests may still be sent to it.
func leaving(t *trial.Timeline, at float64) *trial.Pod {
	var best *trial.Pod
	for _, p := range t.Pods {
		stopped := min(trial.Last(p.Hears), p.Gone)
		if p.Told == trial.Never || at < stopped-slack || at > stopped+10 {
			continue
		}
		if best == nil || stopped > min(trial.Last(best.Hears), best.Gone) {
			best = p // the latest one is the most likely
		}
	}
	return best
}

// deaf counts the old pods that used up all the time they had for stopping, although no request took that long.
func deaf(t *trial.Timeline, grace, longest float64) int {
	n := 0
	for _, p := range t.Pods {
		if p.Told != trial.Never && min(trial.Last(p.Hears), p.Gone)-p.Told > max(grace-0.5, longest+1) {
			n++
		}
	}
	return n
}

// ended finds a pod whose program ended although nobody told it to.
func ended(t *trial.Timeline, from, to float64) *trial.Pod {
	for _, p := range t.Pods {
		for _, s := range p.Hears {
			if s.To != trial.Never && s.To < p.Told && s.To >= from-10 && s.To <= to+slack {
				return p
			}
		}
	}
	return nil
}

func (f *Finding) reasons(t *trial.Timeline, d kube.Object, container map[string]any, path string, grace float64) {
	count := map[string]int{}
	pods := map[string]map[string]int{}
	reused := map[string]int{}
	for _, l := range f.Lost {
		count[l.Reason]++
		if pods[l.Reason] == nil {
			pods[l.Reason] = map[string]int{}
		}
		if l.Pod != "" {
			pods[l.Reason][l.Pod]++
		}
		if l.Reused {
			reused[l.Reason]++
		}
	}
	for id, n := range count {
		r := Reason{ID: id, Lost: n}
		add := func(format string, a ...any) { r.Evidence = append(r.Evidence, fmt.Sprintf(format, a...)) }
		who := blamed(t, pods[id])
		switch id {
		case Already:
			r.Headline = "Requests fail even when nothing changes. That has to be solved first."
		case Nobody:
			r.Headline = "For a while no pod at all got traffic."
			switch {
			case trial.Text(d, "spec", "strategy", "type") == "Recreate":
				add("The strategy is Recreate: all old pods stop before the first new one starts.")
			case count[Restarted] > 0:
				add("The pods kept ending by themselves, all of them at the same time.")
			case t.Wanted == 1:
				add("There is only one pod, and it may stop before a new one is ready.")
			default:
				add("The rollout may take away %v of %d pods at a time.", unavailable(d), t.Wanted)
			}
		case TooEarly:
			listens := 0.0
			works := 0.0
			for _, p := range who {
				listens = max(listens, trial.First(p.Hears)-trial.First(p.Sent))
				works = max(works, trial.First(p.Works)-trial.First(p.Sent))
			}
			switch {
			case listens > slack && works > listens+0.3 && works != trial.Never:
				r.Headline = fmt.Sprintf("New pods get traffic up to %s before they listen, and %s before %s works.", seconds(listens), seconds(works), path)
			case listens > slack:
				r.Headline = fmt.Sprintf("New pods get traffic up to %s before they listen.", seconds(listens))
			default:
				r.Headline = fmt.Sprintf("New pods get traffic up to %s before %s works.", seconds(works), path)
			}
			if c := codes(f.Lost, id); c != "" {
				add("Until then they answer %s.", c)
			}
			if probe, ok := container["readinessProbe"]; !ok {
				add("There is no readiness probe, so Kubernetes thinks a pod is ready as soon as its program starts.")
			} else if at := trial.Text(probe, "httpGet", "path"); at != "" {
				add("The readiness probe asks for %s, which says yes before %s works.", at, path)
			} else {
				add("There is a readiness probe, but it says yes before %s works.", path)
			}
		case TooSoon:
			early := 0.0
			for _, p := range who {
				early = max(early, f.Lag-(min(trial.Last(p.Hears), p.Gone)-p.Told))
			}
			r.Headline = fmt.Sprintf("Old pods stop answering while requests are still on their way to them, for up to %s.", seconds(early))
			add("Kubernetes tells the pod to stop and takes it out of the service at the same moment. The second part takes a while to reach every machine. The last request came %s after the pod was told to go.", seconds(f.Lag))
			if s := Waits(container); s > 0 {
				add("The pod waits %d s before it stops, and that isn't long enough.", s)
			} else {
				add("Nothing makes the pod wait before it stops.")
			}
		case CutsOff:
			r.Headline = "Old pods drop the requests that they are working on when they are told to stop."
			if reused[id] > 0 {
				add("%d of the %d came over connections that were already open. Waiting before the stop doesn't help those: an open connection stays with its pod until the end.", reused[id], n)
			}
			if s := Waits(container); s == 0 {
				add("Nothing makes the pod wait before it stops.")
			}
		case Killed:
			r.Headline = fmt.Sprintf("Old pods get %s to finish, and some requests need longer.", seconds(grace))
			add("After that time Kubernetes kills the program, in the middle of its work.")
		case Restarted:
			r.Headline = "Pods ended although nobody told them to."
			for _, p := range who {
				if n := len(p.Exits); n > 0 {
					e := p.Exits[n-1]
					add("%s ended %s, last with code %d (%s).", p.Name, times(n), e.Code, e.Reason)
				}
			}
			for _, e := range t.Events {
				if strings.Contains(e, "Liveness probe failed") {
					r.Headline = "Kubernetes killed pods, because they didn't answer their liveness probe."
					add("%s", e)
					break
				}
			}
		case TooFew:
			least := t.Wanted
			for _, l := range f.Lost {
				if l.Reason == TooFew {
					least = min(least, t.SentCount(l.At))
				}
			}
			r.Headline = fmt.Sprintf("Only %d of %d pods were left, and they couldn't keep up.", least, t.Wanted)
			add("The rollout may take away %v pods at a time.", unavailable(d))
		case Unknown:
			r.Headline = "I can't tell why these were lost."
			kinds := map[string]int{}
			for _, l := range f.Lost {
				if l.Reason == Unknown && l.Kind == agent.ServerError {
					kinds[fmt.Sprintf("answer %d", l.Status)]++
				} else if l.Reason == Unknown {
					kinds[l.Kind]++
				}
			}
			for k, n := range kinds {
				add("%d × %s", n, k)
			}
		}
		f.Reasons = append(f.Reasons, r)
	}
	if slow := deaf(t, grace, f.Longest); slow > 0 {
		f.Remarks = append(f.Remarks, Reason{ID: Deaf, Headline: fmt.Sprintf("Old pods don't react when they are told to stop. Kubernetes waits %s for each of them and then kills it.", seconds(grace))})
	}
	if n := len(f.Waited); n > 0 {
		longest := 0.0
		for _, r := range f.Waited {
			longest = max(longest, r.Took)
		}
		f.Remarks = append(f.Remarks, Reason{ID: "waited", Headline: fmt.Sprintf("%d more got an answer, but had to wait for it for up to %s.", n, seconds(longest))})
	}
	if f.Twice > 0 {
		f.Remarks = append(f.Remarks, Reason{ID: "sent-twice", Headline: fmt.Sprintf(
			"%d had to be sent a second time, because an old pod closed the open connection just then. Browsers and most libraries do that by themselves. Others show an error.", f.Twice)})
	}
	if t.Settled == trial.Never {
		r := Reason{ID: Stuck, Headline: "The rollout didn't finish. The new pods never became ready."}
		if t.What == "start" {
			r.Headline = "New pods never become ready. If the ones that run now had to start again, they wouldn't come back."
		}
		for _, p := range t.Pods {
			if !p.Old && len(p.Exits) > 0 {
				e := p.Exits[len(p.Exits)-1]
				r.Evidence = append(r.Evidence, fmt.Sprintf("New pods end again and again, last with code %d (%s).", e.Code, e.Reason))
				break
			}
		}
		for _, e := range t.Events {
			if strings.Contains(e, "probe failed") || strings.Contains(e, "Failed") {
				_, e, _ = strings.Cut(e, ": ")
				r.Evidence = append(r.Evidence, "The cluster says: "+e)
				break
			}
		}
		f.Reasons = append(f.Reasons, r)
	}
	sort.Slice(f.Reasons, func(i, j int) bool {
		if f.Reasons[i].Lost != f.Reasons[j].Lost {
			return f.Reasons[i].Lost > f.Reasons[j].Lost
		}
		return f.Reasons[i].ID < f.Reasons[j].ID
	})
}

// codes lists the status codes that these lost requests got as an answer.
func codes(lost []Lost, reason string) string {
	var out []string
	for _, l := range lost {
		if c := fmt.Sprint(l.Status); l.Reason == reason && l.Kind == agent.ServerError && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return strings.Join(out, " or ")
}

func blamed(t *trial.Timeline, names map[string]int) []*trial.Pod {
	var out []*trial.Pod
	for _, p := range t.Pods {
		if names[p.Name] > 0 {
			out = append(out, p)
		}
	}
	return out
}

// Has says if this reason was found, or this remark made.
func (f *Finding) Has(id string) bool {
	return slices.ContainsFunc(append(slices.Clone(f.Reasons), f.Remarks...), func(r Reason) bool { return r.ID == id })
}

// Waits is how many seconds a container waits before it stops, as far as the settings say.
func Waits(c map[string]any) int {
	if n := trial.Number(c, 0, "lifecycle", "preStop", "sleep", "seconds"); n > 0 {
		return n
	}
	command, _ := trial.At(c, "lifecycle", "preStop", "exec", "command").([]any)
	words := []string{}
	for _, w := range command {
		words = append(words, strings.Fields(fmt.Sprint(w))...)
	}
	for i, w := range words {
		var n int
		if strings.HasSuffix(w, "sleep") && i+1 < len(words) {
			if _, err := fmt.Sscanf(words[i+1], "%d", &n); err == nil {
				return n
			}
		}
	}
	return 0
}

func unavailable(d kube.Object) any {
	if v := trial.At(d, "spec", "strategy", "rollingUpdate", "maxUnavailable"); v != nil {
		return v
	}
	return "25%"
}

func seconds(s float64) string {
	if s < 0.095 {
		return fmt.Sprintf("%.2f s", math.Max(s, 0.01))
	}
	if s < 9.95 {
		return fmt.Sprintf("%.1f s", s)
	}
	return fmt.Sprintf("%.0f s", s)
}

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}
