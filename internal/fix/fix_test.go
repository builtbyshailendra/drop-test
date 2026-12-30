package fix

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/builtbyshailendra/drop-test/internal/agent"
	"github.com/builtbyshailendra/drop-test/internal/kube"
	"github.com/builtbyshailendra/drop-test/internal/trial"
	"github.com/builtbyshailendra/drop-test/internal/why"
)

func found(ids ...string) *why.Finding {
	f := &why.Finding{Longest: 0.1}
	for _, id := range ids {
		f.Reasons = append(f.Reasons, why.Reason{ID: id, Lost: 1})
	}
	return f
}

func deployment(t *testing.T, container string) kube.Object {
	t.Helper()
	var o kube.Object
	s := `{"spec":{"template":{"spec":{"containers":[{"name":"side","ports":[{"containerPort":9000}]},{"name":"shop","ports":[{"name":"http","containerPort":8080}]` + container + `}]}}}}`
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func get(path string) agent.Load { return agent.Load{Method: "GET", Path: path} }

// A probe has to ask for the same thing as the users. If it can't, no patch may pretend that it does.
func TestAProbeAsksLikeTheUsers(t *testing.T) {
	x := For(found(why.TooEarly), deployment(t, ""), "http", agent.Load{Method: "GET", Path: "/", Headers: map[string]string{"Host": "shop.example", "A": "b"}}, 34)
	if got := YAML(x.Patch); !strings.Contains(got, "httpHeaders") || strings.Index(got, "shop.example") < strings.Index(got, "name: A") {
		t.Error(got)
	}
	if x := For(found(why.TooEarly), deployment(t, ""), "http", agent.Load{Method: "POST", Path: "/buy"}, 34); len(x.Patch) != 0 || !strings.Contains(x.InCode[0], "POST /buy") {
		t.Errorf("%+v", x)
	}
}

func TestTheRightContainerIsChanged(t *testing.T) {
	x := For(found(why.TooEarly), deployment(t, ""), "http", get("/cart"), 34)
	want := `spec:
  template:
    spec:
      containers:
        - name: shop
          readinessProbe:
            httpGet:
              path: /cart
              port: http
            failureThreshold: 3
            periodSeconds: 2
            timeoutSeconds: 1
`
	if got := YAML(x.Patch); got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestWaitBeforeTheStop(t *testing.T) {
	f := found(why.TooSoon)
	f.Lag, f.Longest = 3.1, 1.5
	for _, c := range []struct {
		container string
		version   int
		want      string
	}{
		{"", 34, "sleep:\n                seconds: 8"},
		{"", 27, `- sleep`},
		{`,"lifecycle":{"preStop":{"exec":{"command":["sleep","2"]}}}`, 34, "exec: null"}, // the short wait has to go
	} {
		x := For(f, deployment(t, c.container), "http", get("/"), c.version)
		if got := YAML(x.Patch); !strings.Contains(got, c.want) || strings.Contains(got, "Grace") {
			t.Errorf("no %q in\n%s", c.want, got)
		}
	}
	if x := For(f, deployment(t, `,"lifecycle":{"preStop":{"httpGet":{"path":"/bye"}}}`), "http", get("/"), 34); len(x.Patch) != 0 || len(x.InCode) != 1 {
		t.Error("somebody's own hook must not be replaced:", YAML(x.Patch))
	}
	f.Longest = 20
	if got := YAML(For(f, deployment(t, ""), "http", get("/"), 34).Patch); !strings.Contains(got, "terminationGracePeriodSeconds: 47") {
		t.Errorf("the wait uses up the time to finish, so there has to be more of it:\n%s", got)
	}
}

func TestAnOtherProbeIsReplaced(t *testing.T) {
	x := For(found(why.TooEarly), deployment(t, `,"readinessProbe":{"tcpSocket":{"port":8080}}`), "http", get("/"), 34)
	if got := YAML(x.Patch); !strings.Contains(got, "tcpSocket: null") {
		t.Errorf("two kinds of probes at once aren't allowed:\n%s", got)
	}
}

func TestMerge(t *testing.T) {
	a := For(found(why.TooEarly), deployment(t, ""), "http", get("/"), 34).Patch
	b := For(found(why.TooSoon, why.Nobody), deployment(t, ""), "http", get("/"), 34).Patch
	got := YAML(Merge(a, b))
	for _, want := range []string{"readinessProbe:", "preStop:", "maxUnavailable: 0"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("%s isn't there once:\n%s", want, got)
		}
	}
	if strings.Count(got, "name: shop") != 1 {
		t.Errorf("there must be one container:\n%s", got)
	}
}

func TestYAMLIsReadable(t *testing.T) {
	got := YAML(kube.Object{"b": []any{"25%", "yes", "5", "a b", "plain"}, "a": kube.Object{}, "name": nil})
	if want := "name: null\na: {}\nb:\n  - \"25%\"\n  - \"yes\"\n  - \"5\"\n  - \"a b\"\n  - plain\n"; got != want {
		t.Errorf("got\n%s", got)
	}
}

func TestMemory(t *testing.T) { // patches must not share parts with the deployment
	d := deployment(t, `,"livenessProbe":{"httpGet":{"path":"/alive","port":"http"},"initialDelaySeconds":3}`)
	For(found(why.Stuck), d, "http", get("/"), 34)
	if trial.Number(trial.Program(d, "http"), 0, "livenessProbe", "initialDelaySeconds") != 3 {
		t.Error("working out a fix changed the deployment")
	}
}
