// Package fix turns reasons into changes: a patch for the deployment, or advice for the program itself.
package fix

import (
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/builtbyshailendra/drop-test/internal/agent"
	"github.com/builtbyshailendra/drop-test/internal/kube"
	"github.com/builtbyshailendra/drop-test/internal/trial"
	"github.com/builtbyshailendra/drop-test/internal/why"
)

// Fix is what should change.
type Fix struct {
	Patch  kube.Object // for the deployment. Empty if settings alone can't help
	Steps  []string    // what the patch does and why, one line each
	InCode []string    // what only a change of the program can solve
}

// For works out a fix for these findings. load says what was asked for, and version is the cluster's minor version.
func For(f *why.Finding, d kube.Object, port any, load agent.Load, version int) *Fix {
	if load.Check != "" {
		load.Method, load.Path = "GET", load.Check
	}
	x := &Fix{Patch: kube.Object{}}
	program := trial.Program(d, port)
	container := kube.Object{}
	pod := kube.Object{}
	strategy := kube.Object{}
	grace := trial.Number(d, 30, "spec", "template", "spec", "terminationGracePeriodSeconds")
	step := func(format string, a ...any) { x.Steps = append(x.Steps, fmt.Sprintf(format, a...)) }

	if f.Has(why.TooEarly) && load.Method != "GET" {
		x.InCode = append(x.InCode, fmt.Sprintf("The readiness probe has to say no until %s %s works. A probe can only ask for a page with GET, so the program needs one that knows this.", load.Method, load.Path))
	} else if f.Has(why.TooEarly) {
		page := kube.Object{"path": load.Path, "port": portFor(program, port)}
		headers := []any{}
		for _, name := range slices.Sorted(maps.Keys(load.Headers)) {
			headers = append(headers, kube.Object{"name": name, "value": load.Headers[name]})
		}
		if len(headers) > 0 { // without them, the probe would ask for something else
			page["httpHeaders"] = headers
		}
		probe := kube.Object{"httpGet": page, "periodSeconds": 2, "timeoutSeconds": timeout(f), "failureThreshold": 3}
		if _, ok := program["readinessProbe"]; ok {
			// other kinds of probes have to go, or there would be two
			for _, other := range []string{"tcpSocket", "exec", "grpc"} {
				if trial.At(program, "readinessProbe", other) != nil {
					probe[other] = nil
				}
			}
			step("The readiness probe asks for %s, so a pod only gets traffic when that works.", load.Path)
		} else {
			step("A readiness probe on %s, so a pod only gets traffic when that works.", load.Path)
		}
		container["readinessProbe"] = probe
	}

	if f.Has(why.TooSoon) || f.Has(why.CutsOff) {
		has := why.Waits(program)
		need := max(5, int(math.Ceil(2*f.Lag+f.Longest)))
		custom := has == 0 && trial.At(program, "lifecycle", "preStop") != nil
		switch {
		case custom:
			x.InCode = append(x.InCode, fmt.Sprintf("The container already has its own preStop hook. Let it wait at least %d seconds as well.", need))
		case has < need && (f.Has(why.TooSoon) || has == 0):
			wait := kube.Object{"sleep": kube.Object{"seconds": need}}
			if version < 30 { // before that, Kubernetes couldn't wait by itself
				wait = kube.Object{"exec": kube.Object{"command": []any{"sleep", fmt.Sprint(need)}}}
			}
			if trial.At(program, "lifecycle", "preStop", "exec") != nil && version >= 30 {
				wait["exec"] = nil
			}
			container["lifecycle"] = kube.Object{"preStop": wait}
			step("Wait %d seconds before stopping. In that time the pod still answers, and everybody learns that it's leaving.", need)
			if version < 30 {
				step("On this cluster the wait needs a \"sleep\" program inside the image.")
			}
			if grace < need+20 {
				grace = need + 20
				pod["terminationGracePeriodSeconds"] = grace
				step("%d seconds to finish, because the wait counts too.", grace)
			}
		default:
			x.InCode = append(x.InCode, "When the program is told to stop (SIGTERM), it has to finish the requests that it's working on, and then close the connections that are still open. "+
				"No setting can do that. In Go it's http.Server.Shutdown, in Node server.close(), in Python the --graceful-timeout of gunicorn or --timeout-graceful-shutdown of uvicorn.")
		}
	}

	if f.Has(why.Killed) {
		need := int(math.Ceil(2*f.Longest)) + why.Waits(program) + 10
		for _, l := range f.Lost {
			if l.Reason == why.Killed {
				need = max(need, int(math.Ceil(2*l.Took))+why.Waits(program)+10)
			}
		}
		if need > grace {
			grace = need
			pod["terminationGracePeriodSeconds"] = need
			step("%d seconds to finish instead of %d.", need, trial.Number(d, 30, "spec", "template", "spec", "terminationGracePeriodSeconds"))
		}
	}

	if f.Has(why.Deaf) {
		x.InCode = append(x.InCode, "The program has to react to SIGTERM: stop taking new work, finish the old, and end. Often it can't hear the signal, because a shell stands in between. "+
			"Then it helps to start it directly: ENTRYPOINT [\"program\"] instead of ENTRYPOINT program, or \"exec program\" in a start script.")
	}

	if f.Has(why.Nobody) || f.Has(why.TooFew) {
		strategy = kube.Object{"type": "RollingUpdate", "rollingUpdate": kube.Object{"maxUnavailable": 0, "maxSurge": "25%"}}
		step("Take an old pod away only after a new one is ready.")
	}

	if f.Has(why.Restarted) || f.Has(why.Stuck) {
		if live, ok := program["livenessProbe"]; ok {
			if _, has := program["startupProbe"]; !has {
				probe := trial.Clone(live.(map[string]any))
				delete(probe, "initialDelaySeconds")
				probe["periodSeconds"], probe["failureThreshold"], probe["successThreshold"] = 2, 60, 1
				container["startupProbe"] = probe
				step("A startup probe that gives a new pod two minutes to start before the liveness probe may end it.")
			}
		} else if f.Has(why.Restarted) {
			x.InCode = append(x.InCode, "The program ends by itself. Its logs should say why: kubectl logs --previous")
		}
	}

	if len(container) > 0 {
		container["name"] = program["name"]
		pod["containers"] = []any{container}
	}
	spec := kube.Object{}
	if len(strategy) > 0 {
		spec["strategy"] = strategy
	}
	if len(pod) > 0 {
		spec["template"] = kube.Object{"spec": pod}
	}
	if len(spec) > 0 {
		x.Patch["spec"] = spec
	}
	return x
}

// timeout is how long a probe may take: twice the longest answer, from 1 second up.
func timeout(f *why.Finding) int { return max(1, int(math.Ceil(2*f.Longest))) }

// portFor is the name of the port if it has one, because that keeps working when the number changes.
func portFor(program map[string]any, port any) any {
	ports, _ := program["ports"].([]any)
	for _, p := range ports {
		if name := trial.Text(p, "name"); name != "" && trial.At(p, "containerPort") == port {
			return name
		}
	}
	if f, ok := port.(float64); ok {
		return int(f)
	}
	return port
}

// Merge puts a second patch on top of the first.
func Merge(a, b kube.Object) kube.Object {
	out := trial.Clone(a)
	for k, v := range trial.Clone(b) {
		have, both := out[k].(map[string]any)
		more, isMap := v.(map[string]any)
		if both && isMap {
			out[k] = Merge(have, more)
			continue
		}
		if k == "containers" && out[k] != nil { // both patches are about the same container
			x, y := out[k].([]any)[0].(map[string]any), v.([]any)[0].(map[string]any)
			out[k] = []any{Merge(x, y)}
			continue
		}
		out[k] = v
	}
	return out
}
