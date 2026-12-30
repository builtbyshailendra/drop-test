package trial

import (
	"encoding/json"
	"testing"

	"github.com/builtbyshailendra/drop-test/internal/kube"
)

func read(t *testing.T, s string) kube.Object {
	t.Helper()
	var o kube.Object
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func fits(selector, labels map[string]any) bool {
	for k, v := range selector {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// The copy must not get real traffic, and the test must not reach the real pods.
func TestACopyIsSeparate(t *testing.T) {
	d := read(t, `{"metadata":{"name":"shop","namespace":"x","uid":"1","resourceVersion":"5","labels":{"app":"shop"},"ownerReferences":[{"name":"y"}]},
		"spec":{"replicas":7,"paused":true,"selector":{"matchLabels":{"app":"shop","tier":"web"}},
		"template":{"metadata":{"labels":{"app":"shop","tier":"web","version":"3"}},"spec":{"serviceAccountName":"shop","containers":[{"name":"shop"}],
			"affinity":{"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchExpressions":[{"key":"app","operator":"In","values":["shop"]}]}}]},
				"podAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchLabels":{"app":"database"}}}]}}}}},
		"status":{"replicas":7}}`)
	s := read(t, `{"metadata":{"name":"shop","namespace":"x"},"spec":{"type":"LoadBalancer","clusterIP":"10.0.0.7","selector":{"app":"shop"},"ports":[{"port":80,"targetPort":"http","nodePort":30080}]}}`)
	before, _ := json.Marshal([]any{d, s})
	d2, s2 := Copy(d, s, "dt123", 3)
	if after, _ := json.Marshal([]any{d, s}); string(after) != string(before) {
		t.Fatal("the original was changed")
	}

	real, copied := At(d, "spec", "template", "metadata", "labels").(map[string]any), At(d2, "spec", "template", "metadata", "labels").(map[string]any)
	if fits(At(s, "spec", "selector").(map[string]any), copied) {
		t.Error("the real service would send traffic to the copy")
	}
	if fits(At(s2, "spec", "selector").(map[string]any), real) {
		t.Error("the copied service would send traffic to the real pods")
	}
	if !fits(At(s2, "spec", "selector").(map[string]any), copied) || !fits(At(d2, "spec", "selector", "matchLabels").(map[string]any), copied) {
		t.Error("the copy doesn't find its own pods")
	}
	if fits(At(d, "spec", "selector", "matchLabels").(map[string]any), copied) {
		t.Error("the real deployment would adopt the copied pods")
	}
	apart, _ := json.Marshal(At(d2, "spec", "template", "spec", "affinity"))
	if want := `{"podAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchLabels":{"app":"database"}}}]},` +
		`"podAntiAffinity":{"requiredDuringSchedulingIgnoredDuringExecution":[{"labelSelector":{"matchExpressions":[{"key":"app","operator":"In","values":["shop-dt123"]}]}}]}}`; string(apart) != want {
		t.Errorf("the rules for spreading pods: %s", apart)
	}
	if Number(d2, 0, "spec", "replicas") != 0 && At(d2, "spec", "replicas") != 3 {
		t.Error("pods:", At(d2, "spec", "replicas"))
	}
	for _, gone := range []any{At(d2, "metadata", "uid"), At(d2, "metadata", "ownerReferences"), d2["status"], At(d2, "spec", "paused"), At(s2, "spec", "clusterIP")} {
		if gone != nil {
			t.Error("this shouldn't be copied:", gone)
		}
	}
	if Text(s2, "spec", "type") != "ClusterIP" || At(At(s2, "spec", "ports").([]any)[0], "nodePort") != nil {
		t.Error("the copied service must stay inside the cluster")
	}
}

func TestLongNamesStayValid(t *testing.T) {
	long := "a-very-long-name-that-uses-up-all-of-the-sixty-three-letters-ok"
	d := read(t, `{"metadata":{"name":"`+long+`"},"spec":{"selector":{"matchLabels":{"app":"`+long+`"}},"template":{"metadata":{"labels":{"app":"`+long+`"}},"spec":{}}}}`)
	s := read(t, `{"metadata":{"name":"`+long+`"},"spec":{"selector":{"app":"`+long+`"},"ports":[{"port":80}]}}`)
	d2, s2 := Copy(d, s, "dt12345", 1)
	for _, n := range []string{Text(d2, "metadata", "name"), Text(s2, "metadata", "name"), Text(d2, "spec", "selector", "matchLabels", "app")} {
		if len(n) > 63 {
			t.Errorf("%s has %d letters", n, len(n))
		}
	}
}

func TestPortOf(t *testing.T) {
	s := read(t, `{"spec":{"ports":[{"name":"web","port":80,"targetPort":"http"},{"name":"admin","port":9000}]}}`)
	for _, x := range []struct {
		wanted string
		port   int
		to     any
	}{{"", 80, "http"}, {"admin", 9000, 9000.0}, {"9000", 9000, 9000.0}} {
		if port, to, err := PortOf(s, x.wanted); err != nil || port != x.port || to != x.to {
			t.Errorf("%q: %d %v %v", x.wanted, port, to, err)
		}
	}
	if _, _, err := PortOf(s, "smtp"); err == nil {
		t.Error("there is no such port")
	}
}

func TestTurn(t *testing.T) {
	var s []Span
	for i, yes := range []bool{false, true, true, false, false, true} {
		s = turn(s, float64(i), yes)
	}
	if len(s) != 2 || s[0] != (Span{1, 3}) || s[1].From != 5 || s[1].To != Never {
		t.Error(s)
	}
}

func TestSteady(t *testing.T) {
	var ended []Request
	for i := range 40 { // 5 a second, and each takes 4 seconds
		if at := float64(i) / 5; at+4 < 4.7 {
			ended = append(ended, Request{At: at, Took: 4})
		}
	}
	if len(ended) != 4 || !steady(ended, 5) {
		t.Error("after 4.7 seconds, nearly all from the first second have ended:", len(ended))
	}
	if steady(ended[:2], 5) || steady(nil, 1) {
		t.Error("some are still on their way")
	}
}
