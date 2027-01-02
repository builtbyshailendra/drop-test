// Drop Test deploys a copy of your service while requests come in, counts the ones that get lost,
// and explains every one of them.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/builtbyshailendra/drop-test/internal/agent"
	"github.com/builtbyshailendra/drop-test/internal/fix"
	"github.com/builtbyshailendra/drop-test/internal/kube"
	"github.com/builtbyshailendra/drop-test/internal/report"
	"github.com/builtbyshailendra/drop-test/internal/trial"
	"github.com/builtbyshailendra/drop-test/internal/why"
)

// version is set when a release is built. After a "go install", it comes from the module.
var version = "dev"

func init() {
	if b, ok := debug.ReadBuildInfo(); ok && version == "dev" && regexp.MustCompile(`^v\d+\.\d+\.\d+$`).MatchString(b.Main.Version) {
		version = b.Main.Version
	}
}

const usage = `Drop Test deploys a copy of your service while requests come in, counts the requests that get lost,
and explains every one of them. Then it tries the fix.

  drop-test deploy/shop                     work on a copy. Your deployment isn't touched
  drop-test deploy/shop --path /cart        ask for a page that does real work
  drop-test deploy/shop --do scale          scale down and up instead of a rollout (or: evict)
  drop-test deploy/shop --live              restart the real deployment, for test clusters
  drop-test deploy/shop --live --with "helm upgrade shop ./chart"
                                            make a real update with your own command
  drop-test clean                           remove what an interrupted run left behind

It ends with 0 if nothing was lost, with 1 if something was, and with 2 if it couldn't find out.

`

type options struct {
	kubectl, cluster, namespace, service, port, path, method, do string
	data, contain, check, with                                   string
	helper, html, json, markdown, patch                          string
	rate, keep, replicas, allow, expect                          int
	timeout, wait                                                time.Duration
	live, noFix                                                  bool
	headers                                                      headerFlag
}

type headerFlag map[string]string

func (h headerFlag) String() string { return "" }
func (h headerFlag) Set(s string) error {
	k, v, ok := strings.Cut(s, ":")
	if !ok {
		return errors.New(`write it like "Name: value"`)
	}
	h[strings.TrimSpace(k)] = strings.TrimSpace(v)
	return nil
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "agent": // inside the helper pod
			agent.Run(os.Stdin, os.Stdout)
			return
		case "sleep": // what the helper pod does until it's needed
			time.Sleep(2 * time.Hour)
			return
		case "version", "--version":
			fmt.Println("drop-test", version)
			return
		}
	}
	o := options{headers: headerFlag{}}
	f := flag.NewFlagSet("drop-test", flag.ContinueOnError)
	f.Usage = func() { fmt.Fprint(f.Output(), usage); f.PrintDefaults() }
	f.StringVar(&o.namespace, "n", "", "the `namespace`. Without it: the one that kubectl uses")
	f.StringVar(&o.cluster, "context", "", "the kubectl `context`, if it's not the current one")
	f.StringVar(&o.kubectl, "kubectl", "kubectl", "the `command` to reach the cluster")
	f.StringVar(&o.service, "service", "", "the `service` in front of the deployment, if it can't be found by itself")
	f.StringVar(&o.port, "port", "", "the service's `port`, if it has more than one")
	f.StringVar(&o.path, "path", "/", "the `page` to ask for")
	f.StringVar(&o.method, "method", "", "the HTTP `method`. Without it GET, or POST if there is --data. Careful: a copy may share its database with the real thing")
	f.StringVar(&o.data, "data", "", "the `body` of every request")
	f.StringVar(&o.contain, "contain", "", "a `text` that every good answer contains, like the end of a long one")
	f.StringVar(&o.check, "check", "", "the `page` that shows if a pod works. Without it the same as --path. For pages that are slow or cost money")
	f.IntVar(&o.expect, "expect", 0, "the only `status` that is a good answer, like 200. Without it: everything below 500")
	f.Var(o.headers, "header", "a `header` for every request, like \"Name: value\". Can be given more than once")
	f.StringVar(&o.do, "do", "rollout", "what to do to the pods: rollout, scale or evict")
	f.StringVar(&o.with, "with", "", "the `command` that makes the update, like \"helm upgrade shop ./chart\". Without it, the pods are restarted. Needs --live")
	f.IntVar(&o.rate, "rate", 100, "requests a second")
	f.IntVar(&o.keep, "keep", 10, "connections that stay open. Half of the requests use them")
	f.DurationVar(&o.timeout, "timeout", 5*time.Second, "how long a user waits for an answer")
	f.IntVar(&o.replicas, "replicas", 0, "pods in the copy. Without it: as many as the original has, at most 5")
	f.IntVar(&o.allow, "allow", 0, "how many lost requests are fine")
	f.DurationVar(&o.wait, "wait", 4*time.Minute, "how long the cluster may take to finish a change")
	f.BoolVar(&o.live, "live", false, "work on the real deployment instead of a copy. The fix is only shown, not tried")
	f.BoolVar(&o.noFix, "no-fix", false, "only look for the reasons, don't try a fix")
	f.StringVar(&o.helper, "helper-image", "", "the `image` for the helper pod. \"copy:IMAGE\" copies this program into any image with a shell")
	f.StringVar(&o.html, "html", "", "write a report with pictures to this `file`")
	f.StringVar(&o.json, "json", "", "write everything that was measured to this `file`")
	f.StringVar(&o.markdown, "markdown", "", "add a summary to this `file`")
	f.StringVar(&o.patch, "patch", "drop-test.patch.yaml", "write the fix to this `file`")

	// Names may stand before the flags or after them.
	var names, flags []string
	for _, a := range os.Args[1:] {
		if len(flags) == 0 && !strings.HasPrefix(a, "-") {
			names = append(names, a)
		} else {
			flags = append(flags, a)
		}
	}
	if err := f.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		os.Exit(2)
	}
	if o.method == "" {
		o.method = "GET"
		if o.data != "" {
			o.method = "POST"
		}
	}
	if o.with != "" && (!o.live || o.do != "rollout") {
		fmt.Fprintln(os.Stderr, "drop-test: --with changes the real deployment, so it needs --live, and it can't be used together with --do")
		os.Exit(2)
	}
	if err := checkOptions(o); err != nil {
		fmt.Fprintln(os.Stderr, "drop-test:", err)
		os.Exit(2)
	}
	names = append(names, f.Args()...)
	if len(names) != 1 {
		f.Usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	code, err := run(ctx, names[0], o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "\ndrop-test:", err)
		code = 2
	}
	stop()
	os.Exit(code)
}

// checkOptions refuses what can only give a meaningless run, before anything is created in the cluster.
func checkOptions(o options) error {
	switch {
	case o.rate < 1:
		return errors.New("--rate must be at least 1 request a second. With none, nothing can be lost, and nothing is measured")
	case o.allow < 0:
		return errors.New("--allow can't be negative")
	case o.keep < 0:
		return errors.New("--keep can't be negative")
	case o.replicas < 0:
		return errors.New("--replicas can't be negative")
	case o.timeout <= 0:
		return errors.New("--timeout must be longer than 0")
	case o.wait <= 0:
		return errors.New("--wait must be longer than 0")
	case o.do != "rollout" && o.do != "scale" && o.do != "evict":
		return fmt.Errorf("--do must be rollout, scale or evict, not %q", o.do)
	}
	return nil
}

func run(ctx context.Context, name string, o options) (code int, err error) {
	c, err := kube.Connect(ctx, o.kubectl, o.cluster, o.namespace)
	if err != nil {
		return 2, err
	}
	if name == "clean" {
		return 0, trial.CleanAll(c)
	}
	name = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(name, "deployment.apps/"), "deployment/"), "deploy/")
	minor, err := c.Version(ctx)
	if err != nil {
		return 2, err
	}
	var original kube.Object
	if err := c.Get(ctx, "deployments", name, &original); err != nil {
		return 2, err
	}
	service, err := trial.FindService(ctx, c, original, o.service)
	if err != nil {
		return 2, err
	}
	port, target, err := trial.PortOf(service, o.port)
	if err != nil {
		return 2, err
	}
	replicas := trial.Number(original, 1, "spec", "replicas")
	if replicas == 0 {
		return 2, errors.New("the deployment has no pods. Scale it up first")
	}

	id := fmt.Sprintf("dt%05d", rand.IntN(100000))
	defer func() {
		if e := trial.Clean(c, id); e != nil && err == nil {
			err = fmt.Errorf("couldn't remove everything that I created: %w. Try: drop-test clean", e)
		}
	}()
	say := func(format string, a ...any) { fmt.Printf(format+"\n", a...) }

	deployment, front := original, trial.Text(service, "metadata", "name")
	if !o.live {
		if o.replicas > 0 {
			replicas = o.replicas
		}
		replicas = min(replicas, max(5, o.replicas))
		deployment, service = trial.Copy(original, service, id, replicas)
		if err := c.Create(ctx, "deployments", deployment); err != nil {
			return 2, err
		}
		if err := c.Create(ctx, "services", service); err != nil {
			return 2, err
		}
		say("Working on a copy of %s with %d pods. Your deployment isn't touched.", name, replicas)
	} else {
		say("Working on the real deployment %s with %d pods.", name, replicas)
	}

	h := trial.Helper{Image: o.helper}
	if from, ok := strings.CutPrefix(o.helper, "copy:"); ok {
		h.Image = from
		if h.Program, err = os.Executable(); err != nil {
			return 2, err
		}
		if runtime.GOOS != "linux" {
			return 2, errors.New("only a Linux program can be copied into a pod. Use an image that has Drop Test in it")
		}
	} else if h.Image == "" {
		h.Image = "ghcr.io/builtbyshailendra/drop-test:" + strings.TrimPrefix(version, "v")
		if version == "dev" {
			h.Image = "ghcr.io/builtbyshailendra/drop-test:latest"
		}
	}
	var live kube.Object
	if err := c.Get(ctx, "services", trial.Text(service, "metadata", "name"), &live); err != nil {
		return 2, err
	}
	address := fmt.Sprintf("%s:%d", trial.Text(live, "spec", "clusterIP"), port)
	lab := &trial.Lab{Kube: c, ID: id, Helper: h, Command: o.with, Before: 3 * time.Second, After: 3 * time.Second, Timeout: o.wait,
		Load: agent.Load{Host: name, Method: o.method, Path: o.path, Headers: o.headers, Data: o.data, Expect: o.expect, Contain: o.contain, Check: o.check, Rate: o.rate, Keep: o.keep, Timeout: int(o.timeout.Milliseconds())}}
	t := trial.Target{Deployment: trial.Text(deployment, "metadata", "name"), Service: trial.Text(service, "metadata", "name"),
		Labels: trial.Labels(trial.At(deployment, "spec", "selector", "matchLabels").(map[string]any)), Address: address, Port: target, Replicas: replicas}

	r := &report.Result{Deployment: name, Service: front, Namespace: c.Namespace, Path: o.path, Rate: o.rate,
		Replicas: replicas, Copy: !o.live, Patch: kube.Object{}}
	color := os.Getenv("NO_COLOR") == "" && isTerminal(os.Stdout)
	note := func(s string) { say("  Note: %s.", s) }
	doing := map[string]string{"rollout": "Rolling out a new version", "scale": "Scaling down and up again", "evict": "Evicting one pod"}[o.do]
	try := func(fixed bool) error {
		say("%s while %d requests a second come in...\n", doing, o.rate)
		line, err := lab.Run(ctx, t, o.do, note)
		if err != nil {
			return err
		}
		round := report.Round{Timeline: line, Finding: why.Explain(line, deployment, target, o.path), Fixed: fixed}
		r.Rounds = append(r.Rounds, round)
		report.Trial(os.Stdout, round, color)
		if !report.Measured(round) {
			return errors.New("no request was sent, so nothing was measured. Is the helper pod able to reach the service?")
		}
		return nil
	}
	if err := try(false); err != nil {
		return 2, err
	}

	for len(r.Rounds) < 4 {
		last := r.Rounds[len(r.Rounds)-1]
		x := fix.For(last.Finding, deployment, target, lab.Load, minor)
		for _, advice := range x.InCode {
			if !slices.Contains(r.InCode, advice) {
				r.InCode = append(r.InCode, advice)
			}
		}
		if last.Good() {
			break
		}
		if len(x.Patch) == 0 {
			break
		}
		r.Patch = fix.Merge(r.Patch, x.Patch)
		r.Steps = append(r.Steps, x.Steps...)
		if o.live || o.noFix {
			break
		}
		say("\nTrying a fix on the copy: %s", strings.Join(x.Steps, " "))
		if err := c.Patch(ctx, "deployments", t.Deployment, x.Patch); err != nil {
			return 2, err
		}
		if err := lab.Settle(ctx, t); err != nil {
			return 2, err
		}
		deployment = kube.Object{}
		if err := c.Get(ctx, "deployments", t.Deployment, &deployment); err != nil {
			return 2, err
		}
		if err := try(true); err != nil {
			return 2, err
		}
	}
	report.Fix(os.Stdout, r, color)
	if len(r.Patch) > 0 && o.patch != "" {
		if err := os.WriteFile(o.patch, []byte(fix.YAML(r.Patch)), 0o644); err != nil {
			return 2, err
		}
		say("\n  Written to %s. To use it: kubectl patch deployment %s --patch-file %s", o.patch, name, o.patch)
		say("  The first rollout after that still loses requests, because the old pods still leave in the old way.")
	}
	if err := r.Write(o.html, o.json, o.markdown); err != nil {
		return 2, err
	}
	if r.Lost() > o.allow || r.Rounds[0].Finding.Has(why.Stuck) {
		return 1, nil
	}
	return 0, nil
}

func isTerminal(f *os.File) bool {
	s, err := f.Stat()
	return err == nil && s.Mode()&os.ModeCharDevice != 0
}
