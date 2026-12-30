# Drop Test

Your deployment works. But does it lose requests every time you update it?

Drop Test makes a copy of your deployment, sends it requests, and rolls out a new version in the middle of them. It counts the requests that get lost, explains every one, and writes the fix. Then it tries the fix on the copy to prove that it works.

**[Try it in your browser](https://builtbyshailendra.github.io/drop-test/)**: change the settings of a deployment, and watch a real rollout with exactly those settings.

[![A deployment with switches on its settings, and a rollout in which old and new pods drop requests. The dropped requests pile up at the bottom](docs/page.png)](https://builtbyshailendra.github.io/drop-test/)

**That picture is the whole idea.** For each pod there are two bars: when Kubernetes sends it traffic, and when it answers. Requests get lost where the first bar sticks out.

```
$ drop-test deploy/shop
Working on a copy of shop with 3 pods. Your deployment isn't touched.
Rolling out a new version while 100 requests a second come in...

  95 of 923 requests were lost while a new version was rolled out.

  Why
      55  New pods get traffic up to 1.5 s before they listen.
          There is no readiness probe, so Kubernetes thinks a pod is ready as soon as its
          program starts.
      39  Old pods stop answering while requests are still on their way to them, for up to 0.7 s.
          ...
Trying a fix on the copy: A readiness probe on /, so a pod only gets traffic when that works. Wait 5 seconds before stopping. ...

  0 of 2,097 requests were lost while a new version was rolled out. So the true share is very likely below 0.14%.
```

With `--html report.html`, it writes [a report with pictures](https://builtbyshailendra.github.io/drop-test/report.html):

![The same rollout before and after the fix. Before, requests are lost where a pod gets traffic and doesn't answer. After, the bars match](docs/report.png)

## Use it

You need `kubectl` that can reach your cluster, and Go to build it:

```
go install github.com/builtbyshailendra/drop-test@latest
drop-test deploy/shop --path /cart
```

There are ready-made programs under [Releases](https://github.com/builtbyshailendra/drop-test/releases). Choose a `--path` that does real work, because `/health` often says yes too early.

`--do scale` scales down and up again, and `--do evict` evicts a pod like a node drain does.

**What is a good answer?** Everything below 500, unless you say more:

- `--expect 200` takes nothing else. That's important for gateways: one that doesn't know its routes yet answers 404.
- `--contain "the end"` wants to see this text. So you notice when a long answer is cut off, even if it looks complete.
- `--data '{"n": 1}'` sends a body, as a POST. `--header "Host: shop.example"` sets a header.
- `--check /health` names a cheap page that shows if a pod works, in case the real one is slow or costs money.

**Your real update.** In a test cluster, Drop Test can watch the update that you'd make in production:

```
drop-test deploy/shop --live --with "helm upgrade shop ./chart --set image.tag=v2"
```

### In your checks on GitHub

The job fails if a rollout loses requests, and the summary shows why and how to fix it.

```yaml
- uses: builtbyshailendra/drop-test@v1
  with:
    deployment: shop
    path: /cart
```

The deployment has to run already, for example in a [kind](https://kind.sigs.k8s.io) cluster that an earlier step made.

## What it finds

I planted twelve mistakes in a small web shop on a real cluster, one at a time. Drop Test has to name each one. Where a setting can solve it, its fix has to bring the losses to zero. A thirteenth shop is healthy, and there it has to stay quiet. All of this runs again on every change, on two versions of Kubernetes.

<!-- mistakes -->
| Planted mistake | Lost | What Drop Test said | Lost with its fix |
|---|--:|---|--:|
| No probe and no wait, straight from a tutorial | 107 of 914 | New pods get traffic before they listen, and old pods stop too soon | 0 of 2,097 |
| No readiness probe | 76 of 1,355 | New pods get traffic before they listen | 0 of 2,098 |
| A readiness probe that says yes too early | 59 of 1,818 | The probe asks for `/alive`, which says yes before `/` works | 0 of 2,679 |
| Ready before it knows its pages, so it answers 404 | 66 of 1,755 | The probe says yes before `/` works, and until then the pods answer 404 | 0 of 2,718 |
| No wait before the stop | 30 of 1,235 | Old pods stop while requests are still on their way | 0 of 1,796 |
| Too little time to finish | 5 of 1,817 | Pods get 5 s to finish, and some requests need longer | 0 of 2,399 |
| All pods replaced at once | 136 of 1,395 | For a while no pod at all got traffic | 0 of 1,836 |
| A single pod that goes before the new one is there | 26 of 1,515 | For a while no pod at all got traffic | 0 of 2,117 |
| Four of five pods away at a time | 277 of 1,380 | Too few pods were left, and they couldn't keep up | 0 of 1,813 |
| A liveness probe that kills pods before they are up | all pods down | New pods never become ready, and a restart would end the same way | 0 of 4,103 |
| A program that ignores the signal to stop | 0 of 1,917 | Pods are killed after 6 s each time. Shows what to change in the program | |
| Errors that were there before the rollout | 53 of 1,796 | That has to be solved first | |
| Nothing, the shop is healthy | 0 of 1,797 | Nothing | |
<!-- /mistakes -->

What surprised me:

- **Without any pod, most requests aren't refused. They hang.** Linux sends each client only about one refusal a second (`net.ipv4.icmp_ratelimit`). I opened 100 connections to a service without pods: 11 were refused, and 89 heard nothing. With that limit switched off, all 100 were refused at once. So a rollout can lose little and still make hundreds of people wait. The report says how many had to wait, and for how long.
- **Waiting before the stop doesn't help open connections.** Everybody recommends a `preStop` sleep. It moves new connections away, but a connection that's already open stays with its old pod until the end. Only the program itself can end it cleanly.
- **The first rollout with the fix still loses requests.** The old pods still leave in the old way. The second rollout is the clean one.
- **One pod, taken away before the new one is there, can still lose nothing.** While no other pod is ready, Kubernetes keeps sending requests to the one that's leaving. That works as long as it waits longer than the new one needs to start.

## How sure is it?

**The count** is measured. Requests go out at a steady pace, half of them over new connections and half over open ones. The update comes when as many of them are open as usual, so if an answer takes 20 seconds, it waits for 20 seconds. "0 lost" comes with a limit: after 2,000 good requests, the true share is very likely below 0.15%.

**The reasons** come from two things that are watched for each pod, 50 times a second: is it in the service, and does it answer? I checked the reasons against the kernel, which writes down where it sends each new connection. In ten rollouts, Drop Test blamed the right side, old pods or new pods, for 808 of 898 lost requests. The other 90 fell into moments when an old pod and a new one were both deaf. Then nobody can tell from outside which of them got a request, so they share the blame equally. That keeps the totals roughly right: 53 of those mistakes went one way and 37 the other.

**A request that is sent twice isn't counted as lost.** Before Drop Test uses an open connection again, it looks if the server has closed it, like browsers and libraries do. But when it closes at the very moment it's used again, HTTP lets a client send a GET once more, and browsers and most libraries do. The report says how often that happened. With `--method POST` it counts as lost.

## What it does to your cluster

- It creates a second deployment, a second service and a small helper pod in the same namespace, and removes them at the end. If it's interrupted, `drop-test clean` does that.
- The copy has other labels than the original, so no real traffic reaches it. It uses the same secrets, settings and database as the original. Only ask for pages that are safe to ask for.
- It needs the rights to create deployments, services and pods, and to run a program in a pod.
- `--live` restarts the real deployment instead. That's meant for test clusters. The fix is then only shown, not tried.

## What it can't do

- It knows HTTP/1.1 without encryption, from inside the cluster. It doesn't see what a load balancer or an ingress in front of the service does.
- It needs a deployment. StatefulSets and DaemonSets aren't supported.
- A copy that needs its own disk may not start. Then use `--live` in a test cluster.
- On clusters where Kubernetes is older than 1.30, the fix needs a `sleep` program inside your image.

## How it's built

Go, without any library outside the standard one. It talks to the cluster through `kubectl proxy`, so every way of signing in that works for `kubectl` works here too.

| | |
|---|---|
| [internal/agent](internal/agent) | Runs in the helper pod: sends the requests, and knocks on every pod |
| [internal/trial](internal/trial) | Makes the copy, makes the change, and puts everything on one timeline |
| [internal/why](internal/why) | Finds the reason for each lost request |
| [internal/fix](internal/fix) | Turns reasons into a patch, or into advice for the program |
| [e2e](e2e) | The planted mistakes, the comparison with the kernel, and the recorder for the web page |

One trap that I fell into: my knocks used to share the range of local ports with the test requests. The kernel then mixed up some of the connections, and Drop Test caused losses that it couldn't explain. Now knocks have their own range, and every trial gets a new helper pod.

The web page shows 24 combinations of settings. [e2e/record.py](e2e/record.py) recorded them on a real cluster, three times each. Its fonts are Big Shoulders Stencil, Barlow and Red Hat Mono, under the [SIL Open Font License](docs/fonts-license.txt).

MIT licence.
