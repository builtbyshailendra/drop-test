//go:build e2e

// Package e2e plants mistakes in a deployment on a real cluster. Drop Test has to name each one, and its fix has to work.
//
//	go test -tags e2e ./e2e -kubectl "k3s kubectl" -helper copy:busybox:1.37
//
// The cluster needs the image shop:test, which is built from the folder "shop".
package e2e

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	kubectl = flag.String("kubectl", "kubectl", "how to reach the cluster")
	helper  = flag.String("helper", "copy:busybox:1.37", "the helper image")
	program string
)

func TestMain(m *testing.M) {
	flag.Parse()
	dir, err := os.MkdirTemp("", "drop-test-")
	if err != nil {
		panic(err)
	}
	program = filepath.Join(dir, "drop-test")
	build := exec.Command("go", "build", "-o", program, "..")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func run(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if _, ended := err.(*exec.ExitError); err != nil && !ended {
		t.Fatal(err)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func kube(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	out, code := run(t, stdin, append(strings.Fields(*kubectl), args...)...)
	if code != 0 {
		t.Fatalf("kubectl %v: %s", args, out)
	}
	return out
}

// habits describes a deployment of the test shop.
type habits struct {
	replicas    int
	env         map[string]string
	probe, live string // the page that the probe asks for, or ""
	wait, grace int    // seconds
	strategy    string // as JSON
	flags       []string
	want        []string // reasons that have to be named
	not         []string // and reasons that must not be
	proven      bool     // the fix has to bring it to zero
	inCode      string   // this has to be in the advice
	exit        int
	says        string // somewhere in the text
}

const rolling = `{"type":"RollingUpdate","rollingUpdate":{"maxSurge":1,"maxUnavailable":0}}`

func (h habits) yaml() string {
	env := []any{}
	for k, v := range h.env {
		env = append(env, map[string]string{"name": k, "value": v})
	}
	c := map[string]any{"name": "shop", "image": "shop:test", "imagePullPolicy": "Never", "env": env, "ports": []any{map[string]any{"name": "http", "containerPort": 8080}}}
	if h.probe != "" {
		c["readinessProbe"] = map[string]any{"httpGet": map[string]any{"path": h.probe, "port": "http"}, "periodSeconds": 1}
	}
	if h.live != "" {
		c["livenessProbe"] = map[string]any{"httpGet": map[string]any{"path": h.live, "port": "http"}, "periodSeconds": 1, "failureThreshold": 2}
	}
	if h.wait > 0 {
		c["lifecycle"] = map[string]any{"preStop": map[string]any{"sleep": map[string]any{"seconds": h.wait}}}
	}
	if h.grace == 0 {
		h.grace = 30
	}
	if h.replicas == 0 {
		h.replicas = 3
	}
	if h.strategy == "" {
		h.strategy = rolling
	}
	d := map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "shop"}, "spec": map[string]any{
		"replicas": h.replicas, "strategy": json.RawMessage(h.strategy), "selector": map[string]any{"matchLabels": map[string]string{"app": "shop"}},
		"template": map[string]any{"metadata": map[string]any{"labels": map[string]string{"app": "shop"}},
			"spec": map[string]any{"terminationGracePeriodSeconds": h.grace, "containers": []any{c}}}}}
	s := map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "shop"},
		"spec": map[string]any{"selector": map[string]string{"app": "shop"}, "ports": []any{map[string]any{"port": 80, "targetPort": "http"}}}}
	b, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{d, s}})
	return string(b)
}

func TestPlantedMistakes(t *testing.T) {
	good := map[string]string{"START": "1", "ON_SIGTERM": "finish"}
	with := func(kv ...string) map[string]string {
		m := map[string]string{"START": "1", "ON_SIGTERM": "finish"}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	for name, h := range map[string]habits{
		"nothing wrong": {env: good, probe: "/", wait: 5, exit: 0},
		"straight from a tutorial": {env: with("START", "1.5", "ON_SIGTERM", "die"), exit: 1, want: []string{"ready-too-early"}, proven: true,
			says: "There is no readiness probe"},
		"no wait before the stop": {env: good, probe: "/", exit: 1, want: []string{"stops-too-soon"}, not: []string{"ready-too-early"}, proven: true},
		"no readiness probe":      {env: with("START", "2"), wait: 5, exit: 1, want: []string{"ready-too-early"}, not: []string{"stops-too-soon"}, proven: true},
		"a probe that lies":       {env: with("WARMUP", "2"), probe: "/alive", wait: 5, exit: 1, want: []string{"ready-too-early"}, proven: true, says: "asks for /alive"},
		"ready without its routes": {env: with("WARMUP", "2", "NOT_YET", "404"), probe: "/alive", wait: 5, flags: []string{"--expect", "200"}, exit: 1,
			want: []string{"ready-too-early"}, proven: true, says: "Until then they answer 404"},
		"all pods at once": {env: good, probe: "/", wait: 5, strategy: `{"type":"Recreate"}`, exit: 1, want: []string{"nobody-home"}, proven: true, says: "Recreate"},
		"one pod, and it goes first": {replicas: 1, env: with("START", "8"), probe: "/", wait: 5, strategy: `{"type":"RollingUpdate","rollingUpdate":{"maxSurge":0,"maxUnavailable":1}}`,
			exit: 1, want: []string{"nobody-home"}, proven: true},
		"too many pods away at a time": {replicas: 5, env: with("START", "5", "WORK", "0.05", "AT_ONCE", "1"), probe: "/alive", wait: 5,
			strategy: `{"type":"RollingUpdate","rollingUpdate":{"maxSurge":0,"maxUnavailable":4}}`, flags: []string{"--timeout", "1s", "--rate", "60", "--keep", "30"},
			exit: 1, want: []string{"too-few-left"}, proven: true},
		"not enough time to finish": {env: with("LONG", "8"), probe: "/alive", wait: 3, grace: 5, flags: []string{"--timeout", "15s"}, exit: 1,
			want: []string{"killed-at-the-end"}, proven: true},
		"deaf to the signal": {env: with("ON_SIGTERM", "ignore"), probe: "/", grace: 6, exit: 0, inCode: "ENTRYPOINT", says: "don't react"},
		"broken before anything changes": {env: with("ERRORS", "0.03"), probe: "/alive", wait: 5, exit: 1, want: []string{"already-broken"},
			not: []string{"ready-too-early", "stops-too-soon", "cuts-off"}},
		"killed before it can start": {env: with("START", "12"), probe: "/", live: "/alive", wait: 5, flags: []string{"--wait", "60s", "--replicas", "2"}, exit: 1,
			want: []string{"never-finished"}, proven: true, says: "they wouldn't come back"},
	} {
		t.Run(name, func(t *testing.T) {
			ns := fmt.Sprintf("dt-%d", time.Now().UnixMilli()%1e8)
			kube(t, "", "create", "namespace", ns)
			defer kube(t, "", "delete", "namespace", ns, "--wait=false")
			deploy := h
			if h.live != "" { // the original has to run, so it gets its strict probe only for the test
				deploy.live = ""
			}
			kube(t, deploy.yaml(), "apply", "-n", ns, "-f", "-")
			kube(t, "", "rollout", "status", "deploy/shop", "-n", ns, "--timeout=120s")
			if h.live != "" {
				kube(t, "", "patch", "deploy/shop", "-n", ns, "--patch", `{"spec":{"paused":true}}`)
				kube(t, h.yaml(), "apply", "-n", ns, "-f", "-")
			}
			file := filepath.Join(t.TempDir(), "result.json")
			patch := filepath.Join(t.TempDir(), "patch.yaml")
			out, code := run(t, "", append([]string{program, "deploy/shop", "-n", ns, "--kubectl", *kubectl, "--helper-image", *helper, "--json", file, "--patch", patch}, h.flags...)...)
			if code != h.exit {
				t.Errorf("it ended with %d, not %d", code, h.exit)
			}
			var r struct {
				Rounds []struct {
					Requests, Lost int
					Reasons        []struct {
						ID   string
						Lost int
					}
				}
				Proven bool
				InCode []string `json:"in_code"`
			}
			b, err := os.ReadFile(file)
			if err != nil || json.Unmarshal(b, &r) != nil {
				t.Fatalf("no result: %s", out)
			}
			found := []string{}
			for _, x := range r.Rounds[0].Reasons {
				found = append(found, x.ID)
			}
			for _, w := range h.want {
				if !slices.Contains(found, w) {
					t.Errorf("it didn't name %s, only %v", w, found)
				}
			}
			for _, n := range h.not {
				if slices.Contains(found, n) {
					t.Errorf("it named %s, which isn't there", n)
				}
			}
			if h.proven != r.Proven {
				t.Errorf("proven is %v", r.Proven)
			}
			if h.inCode != "" && !strings.Contains(strings.Join(r.InCode, " "), h.inCode) {
				t.Errorf("the advice is %v", r.InCode)
			}
			if !strings.Contains(strings.Join(strings.Fields(out), " "), h.says) {
				t.Errorf("it doesn't say %q", h.says)
			}
			line := name + ":"
			for _, x := range r.Rounds {
				line += fmt.Sprintf("  %d of %d", x.Lost, x.Requests)
				for _, y := range x.Reasons {
					line += fmt.Sprintf(" [%s %d]", y.ID, y.Lost)
				}
			}
			t.Log(line)
			if t.Failed() {
				t.Log(out)
			}
			if left := kube(t, "", "get", "deploy,svc,pods", "-n", ns, "-l", "drop-test/run", "-o", "name"); strings.Contains(left, "deployment") || strings.Contains(left, "service") {
				t.Errorf("it left something behind: %s", left)
			}
		})
	}
}

// People can make the update with their own command. Here it's one that changes a setting.
func TestYourOwnCommand(t *testing.T) {
	ns := fmt.Sprintf("dt-%d", time.Now().UnixMilli()%1e8)
	kube(t, "", "create", "namespace", ns)
	defer kube(t, "", "delete", "namespace", ns, "--wait=false")
	h := habits{env: map[string]string{"START": "1", "ON_SIGTERM": "finish"}, probe: "/"}
	kube(t, h.yaml(), "apply", "-n", ns, "-f", "-")
	kube(t, "", "rollout", "status", "deploy/shop", "-n", ns, "--timeout=120s")
	live := func(command string) (string, int) {
		return run(t, "", program, "deploy/shop", "-n", ns, "--kubectl", *kubectl, "--helper-image", *helper, "--patch", "", "--live", "--with", command)
	}
	if out, code := live(*kubectl + " set env deploy/shop NEW=1 -n " + ns); code != 1 || !strings.Contains(out, "Old pods stop answering") {
		t.Errorf("%d: %s", code, out)
	}
	if got := kube(t, "", "get", "deploy/shop", "-n", ns, "-o", "yaml"); !strings.Contains(got, "name: NEW") || strings.Contains(got, "drop-test/at") {
		t.Error("the command didn't make the change, or something else did")
	}
	if out, code := live("echo this is why; exit 3"); code != 2 || !strings.Contains(out, "this is why") {
		t.Errorf("a command that fails: %d: %s", code, out)
	}
}

// If an answer takes 6 seconds, the update has to wait for 6 seconds too. Before that, too few requests are open.
func TestLongAnswers(t *testing.T) {
	ns := fmt.Sprintf("dt-%d", time.Now().UnixMilli()%1e8)
	kube(t, "", "create", "namespace", ns)
	defer kube(t, "", "delete", "namespace", ns, "--wait=false")
	h := habits{replicas: 2, env: map[string]string{"START": "1", "ON_SIGTERM": "finish"}, probe: "/", wait: 5}
	kube(t, h.yaml(), "apply", "-n", ns, "-f", "-")
	kube(t, "", "rollout", "status", "deploy/shop", "-n", ns, "--timeout=120s")
	file := filepath.Join(t.TempDir(), "result.json")
	out, code := run(t, "", program, "deploy/shop", "-n", ns, "--kubectl", *kubectl, "--helper-image", *helper, "--patch", "", "--json", file,
		"--path", "/slow?seconds=6", "--expect", "200", "--contain", "theend", "--check", "/", "--rate", "5", "--timeout", "20s")
	var r struct {
		Rounds []struct {
			Lost    int
			Changed float64
			Waited  []any
		}
	}
	b, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(b, &r) != nil || len(r.Rounds) == 0 {
		t.Fatalf("no result: %s", out)
	}
	if x := r.Rounds[0]; code != 0 || x.Lost > 0 || x.Changed < 6 || x.Changed > 12 || len(x.Waited) > 0 {
		t.Errorf("it ended with %d, lost %d, updated after %.1f s, and %d had to wait: %s", code, x.Lost, x.Changed, len(x.Waited), out)
	}
}
