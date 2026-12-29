// Package kube talks to a cluster through kubectl, so every way of signing in that works for kubectl works here too.
package kube

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// Object is any Kubernetes object, as it is.
type Object = map[string]any

// Client is a connection to one cluster.
type Client struct {
	Namespace string
	command   []string // kubectl, with the flags that choose the cluster
	base      string
	http      *http.Client
}

// Connect starts "kubectl proxy" and works through it until ctx ends.
func Connect(ctx context.Context, kubectl, cluster, namespace string) (*Client, error) {
	command := strings.Fields(kubectl)
	if cluster != "" {
		command = append(command, "--context="+cluster)
	}
	c := &Client{command: command, http: &http.Client{}}
	if namespace == "" {
		out, err := c.Run(ctx, nil, "config", "view", "--minify", "-o", "jsonpath={..namespace}")
		if err != nil {
			return nil, err
		}
		if namespace = strings.TrimSpace(string(out)); namespace == "" {
			namespace = "default"
		}
	}
	c.Namespace = namespace
	cmd := c.cmd(ctx, "proxy", "--port=0")
	var complaint bytes.Buffer
	cmd.Stderr = &complaint
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("can't start kubectl: %w", err)
	}
	line, _ := bufio.NewReader(out).ReadString('\n') // Starting to serve on 127.0.0.1:41234
	i := strings.LastIndex(line, " ")
	if i < 0 || !strings.Contains(line, "127.0.0.1:") {
		cmd.Wait()
		return nil, fmt.Errorf("kubectl proxy didn't start: %s", strings.TrimSpace(line+complaint.String()))
	}
	go cmd.Wait()
	c.base = "http://" + strings.TrimSpace(line[i+1:])
	return c, nil
}

func (c *Client) cmd(ctx context.Context, args ...string) *exec.Cmd {
	args = append(append([]string{}, c.command[1:]...), args...)
	return exec.CommandContext(ctx, c.command[0], args...)
}

// Run runs kubectl and returns what it printed.
func (c *Client) Run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := c.cmd(ctx, args...)
	cmd.Stdin = stdin
	var out, complaint bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &complaint
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("kubectl %s: %s", args[0], strings.TrimSpace(complaint.String()+" "+err.Error()))
	}
	return out.Bytes(), nil
}

// Exec starts a program in a pod and leaves its input and output open.
func (c *Client) Exec(ctx context.Context, pod string, command ...string) (*exec.Cmd, io.WriteCloser, io.ReadCloser, error) {
	cmd := c.cmd(ctx, append([]string{"exec", "-i", "-n", c.Namespace, pod, "--"}, command...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	return cmd, in, out, cmd.Start()
}

// Paths of the kinds that are used here.
func (c *Client) path(kind string) string {
	group := map[string]string{"pods": "/api/v1", "services": "/api/v1", "events": "/api/v1", "nodes": "/api/v1",
		"deployments": "/apis/apps/v1", "endpointslices": "/apis/discovery.k8s.io/v1"}[kind]
	if kind == "nodes" {
		return group + "/nodes"
	}
	return group + "/namespaces/" + c.Namespace + "/" + kind
}

// ErrNotFound means that the object isn't there.
var ErrNotFound = errors.New("not found")

func (c *Client) do(ctx context.Context, method, path, kind string, body, out any) error {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, r)
	if err != nil {
		return err
	}
	if kind != "" {
		req.Header.Set("Content-Type", kind)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		var status struct{ Message string }
		json.Unmarshal(b, &status)
		if res.StatusCode == http.StatusNotFound {
			return fmt.Errorf("%w: %s", ErrNotFound, status.Message)
		}
		return fmt.Errorf("the cluster says no (%d): %s", res.StatusCode, status.Message)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func (c *Client) Get(ctx context.Context, kind, name string, out any) error {
	return c.do(ctx, "GET", c.path(kind)+"/"+name, "", nil, out)
}

// List reads all objects of a kind that have these labels ("a=b,c=d", or empty for all).
func (c *Client) List(ctx context.Context, kind, labels string, out any) error {
	return c.do(ctx, "GET", c.path(kind)+"?labelSelector="+url.QueryEscape(labels), "", nil, out)
}

func (c *Client) Create(ctx context.Context, kind string, o Object) error {
	return c.do(ctx, "POST", c.path(kind), "application/json", o, nil)
}

// Patch changes parts of an object. Lists of containers are merged by name.
func (c *Client) Patch(ctx context.Context, kind, name string, patch Object) error {
	return c.do(ctx, "PATCH", c.path(kind)+"/"+name, "application/strategic-merge-patch+json", patch, nil)
}

// Evict asks a pod to leave, the way "kubectl drain" does.
func (c *Client) Evict(ctx context.Context, pod string) error {
	return c.do(ctx, "POST", c.path("pods")+"/"+pod+"/eviction", "application/json", Object{
		"apiVersion": "policy/v1", "kind": "Eviction", "metadata": Object{"name": pod, "namespace": c.Namespace}}, nil)
}

func (c *Client) Delete(ctx context.Context, kind, name string) error {
	return c.do(ctx, "DELETE", c.path(kind)+"/"+name, "application/json", Object{"propagationPolicy": "Background"}, nil)
}

// Version is the cluster's minor version, such as 34 for 1.34.
func (c *Client) Version(ctx context.Context) (int, error) {
	var v struct{ Minor string }
	if err := c.do(ctx, "GET", "/version", "", nil, &v); err != nil {
		return 0, err
	}
	var n int
	_, err := fmt.Sscanf(v.Minor, "%d", &n)
	return n, err
}

// Watch calls fn for every change to objects with these labels, starting with those that exist, until ctx ends.
func (c *Client) Watch(ctx context.Context, kind, labels string, fn func(change string, o json.RawMessage)) {
	for ctx.Err() == nil {
		q := url.Values{"watch": {"1"}, "labelSelector": {labels}}
		req, err := http.NewRequestWithContext(ctx, "GET", c.base+c.path(kind)+"?"+q.Encode(), nil)
		if err != nil {
			return
		}
		if res, err := c.http.Do(req); err == nil {
			dec := json.NewDecoder(res.Body)
			for {
				var e struct {
					Type   string
					Object json.RawMessage
				}
				if dec.Decode(&e) != nil {
					break
				}
				fn(e.Type, e.Object)
			}
			res.Body.Close()
		}
		select { // the connection ended; everything that exists is reported again
		case <-time.After(200 * time.Millisecond):
		case <-ctx.Done():
		}
	}
}
