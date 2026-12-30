package trial

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/builtbyshailendra/drop-test/internal/agent"
	"github.com/builtbyshailendra/drop-test/internal/kube"
)

// Target is the deployment and the service that a trial works on.
type Target struct {
	Deployment, Service string
	Labels              string // of the pods
	Address             string // of the service
	Port                any    // of the pods: a number, or a name
	Replicas            int
}

// Lab holds what all trials share.
type Lab struct {
	Kube    *kube.Client
	ID      string // the label value of everything that belongs to this run
	Helper  Helper
	Load    agent.Load
	Before  time.Duration // requests before the change
	After   time.Duration // and after it
	Command string        // makes the change instead, if there is one
	Timeout time.Duration
}

// watched collects what the cluster says while a trial runs. Times are local until the end.
type watched struct {
	mu     sync.Mutex
	pods   map[string]*seen
	slices map[string]map[string]bool // for each list of endpoints: which pods are ready in it
	port   any
	wake   chan struct{} // something changed in the list of addresses
}

type seen struct {
	pod   Pod
	addr  string
	alive bool
	exits map[string]Exit // by container
}

func (w *watched) get(name string) *seen {
	s := w.pods[name]
	if s == nil {
		s = &seen{pod: Pod{Name: name, Told: Never, Gone: Never}, exits: map[string]Exit{}}
		w.pods[name] = s
	}
	return s
}

type podObject struct {
	Metadata struct {
		Name              string
		DeletionTimestamp *string
	}
	Spec struct {
		Containers []struct {
			Ports []struct {
				Name          string
				ContainerPort int
			}
		}
	}
	Status struct {
		PodIP             string
		ContainerStatuses []struct {
			State, LastState struct {
				Terminated *struct {
					ExitCode    int
					Reason      string
					ContainerID string
				}
			}
		}
	}
}

// Run sends requests, makes the change, waits until the cluster is quiet again, and returns what happened.
func (l *Lab) Run(ctx context.Context, t Target, what string, note func(string)) (*Timeline, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Every trial gets a new helper pod, and with it a new address. The kernel remembers connections by address and port
	// for up to two minutes, also those that failed, and an old one would spoil a new trial.
	pod, command, err := l.Helper.start(ctx, l.Kube, l.ID)
	if err != nil {
		return nil, err
	}
	defer l.Kube.Delete(context.WithoutCancel(ctx), "pods", pod)
	cmd, in, out, err := l.Kube.Exec(ctx, pod, command...)
	if err != nil {
		return nil, err
	}
	defer func() { in.Close(); cmd.Wait() }()
	talk := json.NewEncoder(in)
	messages := make(chan agent.Message, 1000)
	go listen(out, messages)

	// Both clocks have to be compared, because pods are watched from here and requests are timed over there.
	offset, spread, err := compareClocks(talk, messages)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, complaint(cmd))
	}
	local := func(at time.Time) float64 { return float64(at.UnixMicro()) + offset } // to the agent's clock, in microseconds

	w := &watched{pods: map[string]*seen{}, slices: map[string]map[string]bool{}, port: t.Port, wake: make(chan struct{}, 1)}
	go l.Kube.Watch(ctx, "pods", t.Labels, func(change string, raw json.RawMessage) { w.onPod(local(time.Now()), change, raw) })
	go l.Kube.Watch(ctx, "endpointslices", "kubernetes.io/service-name="+t.Service, func(change string, raw json.RawMessage) {
		w.onEndpoints(local(time.Now()), change, raw)
	})
	line := &Timeline{What: what, Wanted: t.Replicas, Settled: Never, Error: spread / 1e6}
	// If the pods don't even start, there's nothing to send requests to. That's a finding too.
	broken := func() (*Timeline, error) {
		line.What = "start"
		w.write(line, local(time.Now()), nil)
		line.Events = l.warnings(ctx, line.Pods)
		return line, nil
	}
	if err := w.waitFor(ctx, l.Timeout, func() bool { return w.sent() >= t.Replicas }); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return broken()
	}

	load := l.Load
	load.Target = t.Address
	talk.Encode(agent.Command{Load: &load})
	// Until the trial starts, the service itself is knocked on too. A new one doesn't work at once.
	const front = "(the service)"
	list := w.addresses()
	list[front] = t.Address
	talk.Encode(agent.Command{Pods: list})

	var began float64
	knocks := []agent.Knock{}
	works := map[string]bool{} // which pods give good answers now
	collect := func(until <-chan time.Time) error {
		for {
			select {
			case m, ok := <-messages:
				switch {
				case !ok:
					return errors.New("the helper pod went away")
				case m.Problem != "":
					return errors.New(m.Problem)
				case m.Request != nil:
					r := m.Request
					line.Requests = append(line.Requests, Request{(float64(r.At) - began) / 1e6, float64(r.Took) / 1e6, r.Kind, r.Status, r.Reused, r.Twice})
				case m.Knock != nil:
					knocks = append(knocks, *m.Knock)
					works[m.Knock.Pod] = m.Knock.Serves
				case m.Done:
					return nil
				}
			case <-w.wake:
				if began > 0 {
					talk.Encode(agent.Command{Pods: w.addresses()})
				}
			case <-until:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}

	// "Ready" can be a promise that isn't kept yet. So every pod has to give a real answer before the trial starts.
	answers := func(limit time.Duration) (bool, error) {
		for end := time.Now().Add(limit); time.Now().Before(end); {
			if err := collect(time.After(100 * time.Millisecond)); err != nil {
				return false, err
			}
			if w.all(func(name string) bool { return works[name] }) && (began > 0 || works[front]) {
				return true, nil
			}
		}
		return false, nil
	}
	if ok, err := answers(min(l.Timeout, time.Minute)); err != nil {
		return nil, err
	} else if !ok {
		if line, err := broken(); len(line.Events) > 0 {
			return line, err
		}
		return nil, fmt.Errorf("the pods don't answer %s %s, even when nothing changes. Choose another page with --path", load.Method, load.Path)
	}

	began = local(time.Now())
	talk.Encode(agent.Command{Pods: w.addresses()})
	talk.Encode(agent.Command{Go: true})
	if err := collect(time.After(l.Before)); err != nil {
		return nil, err
	}
	// As many requests as usual have to be open when the change comes. If an answer takes 20 seconds, that takes 20 seconds,
	// and it has happened when the requests from the first second have all ended, whatever came out of them.
	for end := time.Now().Add(time.Duration(load.Timeout)*time.Millisecond + time.Second); !steady(line.Requests, load.Rate) && time.Now().Before(end); {
		if err := collect(time.After(100 * time.Millisecond)); err != nil {
			return nil, err
		}
	}
	w.markOld()
	changed := local(time.Now())
	ended := make(chan error, 1) // the command, which may take longer than the change
	if l.Command != "" {
		go func() { ended <- shell(ctx, l.Command) }()
	} else if err := l.change(ctx, t, what, w, 1); err != nil {
		return nil, err
	}
	settled := func() bool { return l.Command == "" && w.settled(t.Replicas, what) && l.finished(ctx, t) }
	limit := time.Now().Add(l.Timeout)
	step := 1
	for {
		if err := collect(time.After(200 * time.Millisecond)); err != nil {
			return nil, err
		}
		select {
		case err := <-ended:
			if err != nil {
				return nil, err
			}
			settled = func() bool { return w.settled(t.Replicas, what) && l.finished(ctx, t) }
		default:
		}
		if what == "scale" && step == 1 && w.alive() <= t.Replicas/2 {
			step = 2
			if err := l.change(ctx, t, what, w, 2); err != nil {
				return nil, err
			}
			continue
		}
		if (what != "scale" || step == 2) && settled() {
			line.Settled = (local(time.Now()) - began) / 1e6
			break
		}
		if time.Now().After(limit) {
			note("the change isn't finished after " + l.Timeout.String() + ", so I stop here")
			break
		}
	}
	if _, err := answers(time.Minute); err != nil { // the cluster may be satisfied before the pods are
		return nil, err
	}
	line.Quiet = (local(time.Now()) - began) / 1e6
	if err := collect(time.After(l.After)); err != nil {
		return nil, err
	}
	talk.Encode(agent.Command{Stop: true})
	line.Length = (local(time.Now()) - began) / 1e6
	// The last requests may need their whole time.
	if err := collect(time.After(time.Duration(l.Load.Timeout)*time.Millisecond + 5*time.Second)); err != nil {
		return nil, err
	}

	line.Began = int64(began)
	line.Changed = (changed - began) / 1e6
	w.write(line, began, knocks)
	line.Events = l.warnings(ctx, line.Pods)
	return line, nil
}

// steady says if the requests from the first second have ended. From then on, about as many end as begin.
func steady(requests []Request, rate int) bool {
	ended := 0
	for _, r := range requests {
		if r.At < 1 {
			ended++
		}
	}
	return ended >= max(1, rate*9/10) // the two clocks aren't quite the same, so a few may seem to be from the next second
}

// write puts everything that was seen into the timeline.
func (w *watched) write(line *Timeline, began float64, knocks []agent.Knock) {
	w.mu.Lock()
	for _, s := range w.pods {
		p := s.pod
		p.Told, p.Gone = shift(p.Told, began), shift(p.Gone, began)
		p.Sent = slices.Clone(p.Sent)
		for i := range p.Sent {
			p.Sent[i] = Span{max(0, shift(p.Sent[i].From, began)), shift(p.Sent[i].To, began)}
		}
		for _, e := range s.exits {
			p.Exits = append(p.Exits, e)
		}
		line.Pods = append(line.Pods, &p)
	}
	w.mu.Unlock()
	for _, k := range knocks {
		at := (float64(k.At) - began) / 1e6
		for _, p := range line.Pods {
			if p.Name == k.Pod {
				p.Hears = turn(p.Hears, at, k.Listens)
				p.Empty = turn(p.Empty, at, k.Refuses)
				p.Works = turn(p.Works, at, k.Serves)
			}
		}
	}
	for _, p := range line.Pods {
		if p.Gone != Never {
			p.Hears, p.Works, p.Empty = turn(p.Hears, p.Gone, false), turn(p.Works, p.Gone, false), turn(p.Empty, p.Gone, false)
		}
	}
	slices.SortFunc(line.Requests, func(a, b Request) int { return int((a.At - b.At) * 1e6) })
	line.order()
}

func shift(t, began float64) float64 {
	if t == Never {
		return t
	}
	return (t - began) / 1e6
}

func complaint(cmd *exec.Cmd) string { return strings.Join(cmd.Args, " ") }

func listen(out io.Reader, messages chan<- agent.Message) {
	defer close(messages)
	lines := bufio.NewScanner(out)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var m agent.Message
		if json.Unmarshal(lines.Bytes(), &m) == nil {
			messages <- m
		}
	}
}

// compareClocks returns how far the agent's clock is ahead, in microseconds, and how wrong that may be.
func compareClocks(talk *json.Encoder, messages <-chan agent.Message) (offset, spread float64, err error) {
	spread = 1e12
	for i := 1; i <= 10; i++ {
		sent := time.Now()
		if err := talk.Encode(agent.Command{Ping: i}); err != nil {
			return 0, 0, err
		}
		select {
		case m, ok := <-messages:
			if !ok {
				return 0, 0, errors.New("the agent didn't start")
			}
			back := time.Now()
			if half := float64(back.Sub(sent).Microseconds()) / 2; half < spread {
				spread = half
				offset = float64(m.At) - float64(sent.UnixMicro()) - half
			}
		case <-time.After(20 * time.Second):
			return 0, 0, errors.New("the agent doesn't answer")
		}
	}
	return offset, spread, nil
}

// shell runs a command like a person would type it.
func shell(ctx context.Context, command string) error {
	words := []string{"sh", "-c"}
	if runtime.GOOS == "windows" {
		words = []string{"cmd", "/C"}
	}
	if out, err := exec.CommandContext(ctx, words[0], words[1], command).CombinedOutput(); err != nil {
		return fmt.Errorf("the command failed (%w): %s\n%s", err, command, out)
	}
	return nil
}

// change makes the change. A scale has two steps: down to half, and up again.
func (l *Lab) change(ctx context.Context, t Target, what string, w *watched, step int) error {
	switch what {
	case "rollout":
		return l.Kube.Patch(ctx, "deployments", t.Deployment, kube.Object{"spec": kube.Object{"template": kube.Object{
			"metadata": kube.Object{"annotations": kube.Object{"drop-test/at": time.Now().Format(time.RFC3339Nano)}}}}})
	case "scale":
		n := t.Replicas
		if step == 1 {
			n = t.Replicas / 2
		}
		return l.Kube.Patch(ctx, "deployments", t.Deployment, kube.Object{"spec": kube.Object{"replicas": n}})
	case "evict":
		return l.Kube.Evict(ctx, w.any())
	}
	return fmt.Errorf("don't know how to %q. It has to be rollout, scale or evict", what)
}

func (l *Lab) finished(ctx context.Context, t Target) bool {
	var d struct {
		Metadata struct{ Generation int }
		Spec     struct{ Replicas int }
		Status   struct{ ObservedGeneration, Replicas, UpdatedReplicas, AvailableReplicas int }
	}
	if l.Kube.Get(ctx, "deployments", t.Deployment, &d) != nil {
		return false
	}
	s := d.Status
	return s.ObservedGeneration >= d.Metadata.Generation && s.Replicas == t.Replicas && s.UpdatedReplicas == t.Replicas && s.AvailableReplicas == t.Replicas
}

// warnings are the cluster's own complaints about these pods, such as failed health checks.
func (l *Lab) warnings(ctx context.Context, pods []*Pod) []string {
	var list struct {
		Items []struct {
			Type, Reason, Message string
			InvolvedObject        struct{ Name string }
		}
	}
	if l.Kube.List(ctx, "events", "", &list) != nil {
		return nil
	}
	var out []string
	for _, e := range list.Items {
		if e.Type == "Warning" && slices.ContainsFunc(pods, func(p *Pod) bool { return p.Name == e.InvolvedObject.Name }) {
			out = append(out, e.InvolvedObject.Name+": "+e.Reason+": "+e.Message)
		}
	}
	return out
}

// ---- what the watches say ----

func (w *watched) changed() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *watched) onPod(at float64, change string, raw json.RawMessage) {
	var o podObject
	if json.Unmarshal(raw, &o) != nil || o.Metadata.Name == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	s := w.get(o.Metadata.Name)
	s.alive = change != "DELETED"
	if o.Metadata.DeletionTimestamp != nil && s.pod.Told == Never {
		s.pod.Told = at
	}
	if change == "DELETED" {
		s.pod.Gone = at
		w.changed()
	}
	if o.Status.PodIP != "" && s.addr == "" {
		s.pod.IP = o.Status.PodIP
		if port := w.portOf(o); port != "" {
			s.addr = net.JoinHostPort(o.Status.PodIP, port)
			w.changed()
		}
	}
	for _, c := range o.Status.ContainerStatuses {
		for _, end := range []*struct {
			ExitCode    int
			Reason      string
			ContainerID string
		}{c.LastState.Terminated, c.State.Terminated} {
			if end != nil {
				s.exits[end.ContainerID] = Exit{end.ExitCode, end.Reason}
			}
		}
	}
}

func (w *watched) portOf(o podObject) string {
	switch p := w.port.(type) {
	case float64:
		return fmt.Sprint(int(p))
	case string:
		for _, c := range o.Spec.Containers {
			for _, q := range c.Ports {
				if q.Name == p {
					return fmt.Sprint(q.ContainerPort)
				}
			}
		}
	}
	return ""
}

func (w *watched) onEndpoints(at float64, change string, raw json.RawMessage) {
	var o struct {
		Metadata  struct{ Name string }
		Endpoints []struct {
			Conditions struct{ Ready *bool }
			TargetRef  *struct{ Name string }
		}
	}
	if json.Unmarshal(raw, &o) != nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	ready := map[string]bool{}
	for _, e := range o.Endpoints {
		if e.TargetRef != nil && change != "DELETED" && (e.Conditions.Ready == nil || *e.Conditions.Ready) {
			ready[e.TargetRef.Name] = true
			w.get(e.TargetRef.Name)
		}
	}
	w.slices[o.Metadata.Name] = ready
	for name, s := range w.pods { // a service can have several lists
		yes := false
		for _, l := range w.slices {
			yes = yes || l[name]
		}
		s.pod.Sent = turn(s.pod.Sent, at, yes)
	}
}

func (w *watched) addresses() map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]string{}
	for name, s := range w.pods {
		if s.addr != "" && s.pod.Gone == Never { // a gone pod's address may already belong to another one
			out[name] = s.addr
		}
	}
	return out
}

func (w *watched) sent() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.pods {
		if k := len(s.pod.Sent); k > 0 && s.pod.Sent[k-1].To == Never {
			n++
		}
	}
	return n
}

func (w *watched) alive() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, s := range w.pods {
		if s.alive {
			n++
		}
	}
	return n
}

// all says if something is true for every pod that is there and isn't leaving.
func (w *watched) all(ok func(name string) bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for name, s := range w.pods {
		if s.alive && s.pod.Told == Never && !ok(name) {
			return false
		}
	}
	return true
}

func (w *watched) markOld() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, s := range w.pods {
		s.pod.Old = true
	}
}

// any is the name of one pod that gets traffic.
func (w *watched) any() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	names := []string{}
	for name, s := range w.pods {
		if s.alive && s.pod.Told == Never {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// settled says if the cluster is quiet: the right number of pods, all of them getting traffic, and nobody leaving.
func (w *watched) settled(want int, what string) bool {
	if w.sent() != want || w.alive() != want {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	news := 0
	for _, s := range w.pods {
		if s.alive && !s.pod.Old {
			news++
		}
	}
	switch what {
	case "rollout":
		return news == want
	default:
		return news > 0
	}
}

func (w *watched) waitFor(ctx context.Context, limit time.Duration, ok func() bool) error {
	for end := time.Now().Add(limit); time.Now().Before(end); {
		if ok() {
			return nil
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.New("I waited " + limit.String())
}
