package trial

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/builtbyshailendra/drop-test/internal/kube"
)

// Mark is the label on everything that Drop Test creates, so that it can find and remove it again.
const Mark = "drop-test/run"

// Clone copies an object, so that changes don't reach the original.
func Clone(o kube.Object) kube.Object {
	b, err := json.Marshal(o)
	if err != nil {
		panic(err)
	}
	var out kube.Object
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// At follows a path of names into an object. It returns nil if there's nothing.
func At(o any, path ...string) any {
	for _, k := range path {
		m, ok := o.(map[string]any)
		if !ok {
			return nil
		}
		o = m[k]
	}
	return o
}

// Text is At for text.
func Text(o any, path ...string) string { s, _ := At(o, path...).(string); return s }

// Number is At for whole numbers.
func Number(o any, otherwise int, path ...string) int {
	if f, ok := At(o, path...).(float64); ok {
		return int(f)
	}
	return otherwise
}

// Labels turns a map of labels into "a=b,c=d".
func Labels(m map[string]any) string {
	var out []string
	for k, v := range m {
		out = append(out, fmt.Sprintf("%s=%v", k, v))
	}
	return strings.Join(out, ",")
}

// Copy makes a second deployment and service that live next to the real ones without touching them.
// Every label value of the pods is changed. So no real service, network rule or budget finds the copies,
// and the copied service finds only them.
func Copy(deployment, service kube.Object, run string, replicas int) (kube.Object, kube.Object) {
	rename := func(v string) string {
		if n := 63 - len(run) - 1; len(v) > n {
			v = v[:n]
		}
		return v + "-" + run
	}
	d := Clone(deployment)
	spec := d["spec"].(map[string]any)
	template := spec["template"].(map[string]any)
	labels, _ := At(template, "metadata", "labels").(map[string]any)
	original := maps.Clone(labels)
	relabel(spec, original, rename)

	d["metadata"] = map[string]any{
		"name": rename(Text(deployment, "metadata", "name")), "namespace": Text(deployment, "metadata", "namespace"),
		"labels": map[string]any{Mark: run}}
	delete(d, "status")
	spec["replicas"] = replicas
	delete(spec, "paused")
	labels, _ = At(template, "metadata", "labels").(map[string]any)
	labels[Mark] = run

	s := kube.Object{"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": rename(Text(service, "metadata", "name")), "namespace": Text(service, "metadata", "namespace"),
			"labels": map[string]any{Mark: run}}}
	selector := map[string]any{}
	for k, v := range At(service, "spec", "selector").(map[string]any) {
		selector[k] = rename(v.(string))
	}
	ports := []any{}
	for _, p := range At(service, "spec", "ports").([]any) {
		q := maps.Clone(p.(map[string]any))
		delete(q, "nodePort")
		ports = append(ports, q)
	}
	s["spec"] = map[string]any{"type": "ClusterIP", "selector": selector, "ports": ports}
	return d, s
}

// relabel changes label values wherever the pods' own labels are used: on the pods, in the selector,
// and in the rules that spread pods over machines.
func relabel(o any, labels map[string]any, rename func(string) string) {
	switch x := o.(type) {
	case []any:
		for _, v := range x {
			relabel(v, labels, rename)
		}
	case map[string]any:
		for k, v := range x {
			m, isMap := v.(map[string]any)
			switch {
			case isMap && (k == "matchLabels" || k == "labels"):
				for name, value := range m {
					if s, ok := value.(string); ok && labels[name] == s {
						m[name] = rename(s)
					}
				}
			case k == "matchExpressions":
				for _, e := range v.([]any) {
					e := e.(map[string]any)
					values, _ := e["values"].([]any)
					for i, value := range values {
						if s, ok := value.(string); ok && labels[Text(e, "key")] == s {
							values[i] = rename(s)
						}
					}
				}
			default:
				relabel(v, labels, rename)
			}
		}
	}
}

// Program returns the container that listens on the service's port, or the first one.
func Program(deployment kube.Object, port any) map[string]any {
	list, _ := At(deployment, "spec", "template", "spec", "containers").([]any)
	for _, c := range list {
		ports, _ := At(c, "ports").([]any)
		for _, p := range ports {
			if name := Text(p, "name"); name != "" && name == port || At(p, "containerPort") == port {
				return c.(map[string]any)
			}
		}
	}
	if len(list) == 0 {
		return map[string]any{}
	}
	return list[0].(map[string]any)
}
