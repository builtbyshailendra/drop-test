package trial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/builtbyshailendra/drop-test/internal/kube"
)

// FindService returns the service that sends traffic to a deployment's pods.
func FindService(ctx context.Context, c *kube.Client, deployment kube.Object, name string) (kube.Object, error) {
	if name != "" {
		var s kube.Object
		return s, c.Get(ctx, "services", name, &s)
	}
	var list struct{ Items []kube.Object }
	if err := c.List(ctx, "services", "", &list); err != nil {
		return nil, err
	}
	labels, _ := At(deployment, "spec", "template", "metadata", "labels").(map[string]any)
	for _, s := range list.Items {
		selector, _ := At(s, "spec", "selector").(map[string]any)
		fits := len(selector) > 0
		for k, v := range selector {
			fits = fits && labels[k] == v
		}
		if fits {
			return s, nil
		}
	}
	return nil, errors.New("no service sends traffic to these pods. Name one with --service")
}

// PortOf returns the port of a service and the port that it leads to on the pods.
func PortOf(service kube.Object, wanted string) (int, any, error) {
	ports, _ := At(service, "spec", "ports").([]any)
	for _, p := range ports {
		port := Number(p, 0, "port")
		if wanted == "" || wanted == fmt.Sprint(port) || wanted == Text(p, "name") {
			to := At(p, "targetPort")
			if to == nil {
				to = float64(port)
			}
			return port, to, nil
		}
	}
	return 0, nil, fmt.Errorf("the service has no port %s", wanted)
}

// Helper is how the pod that sends the requests is made.
type Helper struct {
	Image string
	// Program is copied into the pod if it isn't empty. Otherwise the image has to have it at /drop-test.
	Program string
}

// start creates the helper pod and returns how to start the agent in it.
func (h Helper) start(ctx context.Context, c *kube.Client, run string) (pod string, command []string, err error) {
	pod = fmt.Sprintf("drop-test-helper-%s-%d", run, time.Now().UnixMilli()%1e7)
	wait := []any{"/drop-test", "sleep"}
	command = []string{"/drop-test", "agent"}
	if h.Program != "" {
		wait = []any{"sleep", "7200"}
		command = []string{"/work/drop-test", "agent"}
	}
	err = c.Create(ctx, "pods", kube.Object{"apiVersion": "v1", "kind": "Pod",
		"metadata": kube.Object{"name": pod, "namespace": c.Namespace, "labels": kube.Object{Mark: run}},
		"spec": kube.Object{
			"restartPolicy": "Never", "automountServiceAccountToken": false, "terminationGracePeriodSeconds": 0,
			"securityContext": kube.Object{"runAsNonRoot": true, "runAsUser": 65532, "seccompProfile": kube.Object{"type": "RuntimeDefault"}},
			"volumes":         []any{kube.Object{"name": "work", "emptyDir": kube.Object{}}},
			"containers": []any{kube.Object{"name": "helper", "image": h.Image, "command": wait,
				"securityContext": kube.Object{"allowPrivilegeEscalation": false, "capabilities": kube.Object{"drop": []any{"ALL"}}},
				"resources":       kube.Object{"requests": kube.Object{"cpu": "50m", "memory": "32Mi"}},
				"volumeMounts":    []any{kube.Object{"name": "work", "mountPath": "/work"}}}}}})
	if err != nil {
		return "", nil, err
	}
	for end := time.Now().Add(2 * time.Minute); ; {
		var p kube.Object
		if err := c.Get(ctx, "pods", pod, &p); err != nil {
			return "", nil, err
		}
		if Text(p, "status", "phase") == "Running" {
			break
		}
		if time.Now().After(end) {
			return "", nil, fmt.Errorf("the helper pod doesn't start. Can the cluster pull %s?", h.Image)
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
	}
	if h.Program != "" {
		f, err := os.Open(h.Program)
		if err != nil {
			return "", nil, err
		}
		defer f.Close()
		if _, err := c.Run(ctx, io.Reader(f), "exec", "-i", "-n", c.Namespace, pod, "--", "sh", "-c",
			"cat > /work/drop-test && chmod 755 /work/drop-test"); err != nil {
			return "", nil, err
		}
	}
	return pod, command, nil
}

// Clean removes everything that this run created.
func Clean(c *kube.Client, run string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var problems []string
	for _, kind := range []string{"deployments", "services", "pods"} {
		var list struct{ Items []kube.Object }
		if err := c.List(ctx, kind, Mark+"="+run, &list); err != nil {
			problems = append(problems, err.Error())
			continue
		}
		for _, o := range list.Items {
			if err := c.Delete(ctx, kind, Text(o, "metadata", "name")); err != nil && !errors.Is(err, kube.ErrNotFound) {
				problems = append(problems, err.Error())
			}
		}
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// CleanAll removes what every run left behind in this namespace.
func CleanAll(c *kube.Client) error {
	runs := map[string]bool{}
	for _, kind := range []string{"deployments", "services", "pods"} {
		var list struct{ Items []kube.Object }
		if err := c.List(context.Background(), kind, Mark, &list); err != nil {
			return err
		}
		for _, o := range list.Items {
			runs[Text(At(o, "metadata", "labels"), Mark)] = true
		}
	}
	for run := range runs {
		if err := Clean(c, run); err != nil {
			return err
		}
	}
	return nil
}

// Settle waits until a deployment is quiet: every pod is new and ready, and all old ones are gone.
func (l *Lab) Settle(ctx context.Context, t Target) error {
	for end := time.Now().Add(l.Timeout); time.Now().Before(end); {
		var list struct{ Items []kube.Object }
		if l.finished(ctx, t) && l.Kube.List(ctx, "pods", t.Labels, &list) == nil && len(list.Items) == t.Replicas {
			return nil
		}
		select {
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.New("the changed copy doesn't become ready in " + l.Timeout.String())
}
