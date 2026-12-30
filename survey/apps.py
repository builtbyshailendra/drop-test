"""The programs that get tested. Every request to a company passes through at least one of them.

Each one is installed from its official Helm chart, with two pods. The rest stays as the chart has it, unless it's needed
to run the program here. Everything that differs from the chart's own defaults is written down in this file.

about       what it does when it's told to stop
chart       the name, and the place it comes from
version     the newest one on the day of the test
values      what differs from the defaults
also        other objects that it needs, such as routes
first       charts or files that have to be there before
deployment, service, port    what to test
ask         a short question. Without it: GET / with the host shop.example. Only 200 is a good answer
long        a question whose answer takes 20 seconds, and None if the program can't be asked one
rate        short questions a second, if 100 are too many for the small machine that the test runs on
update      a command that starts an update, if a controller undoes the usual restart
fix         the values that end the losses, or None if there are none or no value does it
patch       if no value does it: a patch for the deployment, only to show what would help
before      the values that bring an older default back, to compare
"""
import json

HOST = "shop.example"
OTHERS = 200  # other routes, because a gateway with a single route has nothing to load when it starts


def ingresses(name, **annotations):
    """A route to the shop, and 200 to others, as Ingress objects."""
    def one(name_, host):
        return {"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": {"name": name_, "annotations": annotations}, "spec": {"ingressClassName": name, "rules": [
            {"host": host, "http": {"paths": [{"path": "/", "pathType": "Prefix", "backend": {"service": {"name": "shop", "port": {"number": 80}}}}]}}]}}
    return many(one)


def http_routes(gateway, **more):
    """The same for the Gateway API."""
    def one(name, host):
        return {"apiVersion": "gateway.networking.k8s.io/v1", "kind": "HTTPRoute", "metadata": {"name": name}, "spec": {
            "parentRefs": [{"name": gateway}], "hostnames": [host], "rules": [{"backendRefs": [{"name": "shop", "port": 80}], **more}]}}
    return many(one)


def virtual_services(gateway):
    """The same for Istio."""
    def one(name, host):
        return {"apiVersion": "networking.istio.io/v1", "kind": "VirtualService", "metadata": {"name": name}, "spec": {
            "hosts": [host], "gateways": [gateway], "http": [{"route": [{"destination": {"host": "shop", "port": {"number": 80}}}]}]}}
    return many(one)


def many(one):
    items = [one("shop", HOST)] + [one(f"other-{i}", f"other-{i}.example") for i in range(OTHERS)]
    return json.dumps({"apiVersion": "v1", "kind": "List", "items": items})


SHORT = {"path": "/", "headers": {"Host": HOST}}
LONG = {"path": "/slow?seconds=20", "check": "/", "headers": {"Host": HOST}}


def chat(model, check, **headers):
    """The same two questions, the way a chat program asks an AI model. The long answer comes word by word."""
    ask = {"model": model, "messages": [{"role": "user", "content": "Hello"}]}
    both = {"path": "/v1/chat/completions", "check": check, "headers": {"Content-Type": "application/json", **headers}}
    return {"ask": {**both, "data": json.dumps(ask)}, "long": {**both, "data": json.dumps({**ask, "stream": True, "max_tokens": 20})}}


KEY = {"Authorization": "Bearer sk-test"}

GATEWAY_API = "https://github.com/kubernetes-sigs/gateway-api/releases/download/{}/standard-install.yaml"

APPS = {
    # ---- gateways ----
    "ingress-nginx": {
        "title": "ingress-nginx", "group": "gateway", "site": "https://github.com/kubernetes/ingress-nginx", "note": "Retired in March 2026",
        "about": "Finishes its work, but takes no new requests from the moment it's told to stop. The setting for a wait exists, and it's 0.",
        "chart": ["ingress-nginx", "https://kubernetes.github.io/ingress-nginx"], "version": "4.15.1",
        "values": """
controller:
  replicaCount: 2
  service: {type: ClusterIP}
  admissionWebhooks: {enabled: false}
""",
        "also": ingresses("nginx"), "deployment": "ingress-nginx-controller", "service": "ingress-nginx-controller", "port": "http",
        "fix": """
controller:
  extraArgs:
    shutdown-grace-period: 5
""",
    },
    "traefik": {
        "title": "Traefik", "group": "gateway", "site": "https://github.com/traefik/traefik",
        "about": "Since chart 42.4.0 it takes new requests for 5 more seconds. But then it gives the open ones 10 seconds, although its pod has 60.",
        "chart": ["traefik", "https://traefik.github.io/charts"], "version": None,
        "values": """
deployment: {replicas: 2}
service: {spec: {type: ClusterIP}}
""",
        "also": ingresses("traefik"), "deployment": "traefik", "service": "traefik", "port": "web",
        "before": ["the chart before 42.4.0", """
ports: {web: {transport: {lifeCycle: {requestAcceptGraceTimeout: 0}}}}
"""],
        "fix": """
ports:
  web:
    transport:
      lifeCycle:
        graceTimeOut: 50s
  websecure:
    transport:
      lifeCycle:
        graceTimeOut: 50s
""",
    },
    "nginx-ingress": {
        "title": "NGINX Ingress Controller", "group": "gateway", "site": "https://github.com/nginx/kubernetes-ingress", "note": "by F5",
        "about": "NGINX finishes its work, but it takes no new requests from the moment it's told to stop.",
        "chart": ["oci://ghcr.io/nginx/charts/nginx-ingress", None], "version": None,
        "values": """
controller:
  replicaCount: 2
  service: {type: ClusterIP}
""",
        "also": ingresses("nginx"), "deployment": "nginx-ingress-controller", "service": "nginx-ingress-controller", "port": "http",
        "fix": """
controller:
  lifecycle:
    preStop:
      sleep:
        seconds: 5
""",
    },
    "nginx-gateway-fabric": {
        "title": "NGINX Gateway Fabric", "group": "gateway", "site": "https://github.com/nginx/nginx-gateway-fabric", "note": "by F5",
        "first": [GATEWAY_API.format("v1.6.3")],
        "about": "Its start script passes the signal to stop on to NGINX as TERM, and that means: drop everything now. QUIT would let it finish.",
        "chart": ["oci://ghcr.io/nginx/charts/nginx-gateway-fabric", None], "version": None,
        "values": """
nginx:
  replicas: 2
  service: {type: ClusterIP}
""",
        "also": """
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: edge}
spec:
  gatewayClassName: nginx
  listeners: [{name: http, port: 80, protocol: HTTP}]
---
""" + http_routes("edge"),
        "deployment": "edge-nginx", "service": "edge-nginx", "port": "80",
        "update": """kubectl -n nginx-gateway-fabric patch gateway edge --type merge -p '{"spec":{"infrastructure":{"annotations":{"example.com/updated":"'$(date +%s)'"}}}}'""",
        "fix": """
nginx:
  pod:
    terminationGracePeriodSeconds: 60
  container:
    lifecycle:
      preStop:
        exec:
          command:
            - /bin/sh
            - -c
            - sleep 5; nginx -s quit; while pidof nginx > /dev/null; do sleep 1; done
""",
    },
    "haproxy": {
        "title": "HAProxy Ingress Controller", "group": "gateway", "site": "https://github.com/haproxytech/kubernetes-ingress", "note": "by HAProxy Technologies",
        "about": "Takes one more request over each open connection, and 25 seconds later it's ended from inside, although its pod has 60. So it has to be told to finish before Kubernetes says stop.",
        "chart": ["kubernetes-ingress", "https://haproxytech.github.io/helm-charts"], "version": None,
        "values": """
controller:
  service: {type: ClusterIP}
""",
        "also": ingresses("haproxy"), "deployment": "haproxy-kubernetes-ingress", "service": "haproxy-kubernetes-ingress", "port": "http",
        "fix": """
controller:
  terminationGracePeriodSeconds: 75
  lifecycle:
    preStop:
      exec:
        command:
          - /bin/sh
          - -c
          - sleep 5; kill -USR1 $(pidof haproxy); sleep 45
""",
    },
    "kong": {
        "title": "Kong", "group": "gateway", "site": "https://github.com/Kong/kong",
        "about": "Waits 15 seconds for requests that are still on their way, but then gives the open ones only 10.",
        "chart": ["ingress", "https://charts.konghq.com"], "version": None,
        "values": """
gateway:
  replicaCount: 2
  proxy: {type: ClusterIP}
""",
        "also": ingresses("kong"), "deployment": "kong-gateway", "service": "kong-gateway-proxy", "port": "kong-proxy",
        "fix": """
gateway:
  lifecycle:
    preStop:
      exec:
        command: [kong, quit, --wait=5, --timeout=60]
  terminationGracePeriodSeconds: 75
""",
    },
    "apisix": {
        "title": "Apache APISIX", "group": "gateway", "site": "https://github.com/apache/apisix",
        "about": "Sleeps for 30 seconds before it stops. That's all the time that its pod has, so it's killed right after.",
        "chart": ["apisix", "https://apache.github.io/apisix-helm-chart"], "version": None,
        "values": """
replicaCount: 2
service: {type: ClusterIP}
etcd: {enabled: false}
apisix:
  admin: {enabled: false}
  deployment:
    mode: standalone
    standalone:
      config: |
        routes:
          - uri: /*
            host: shop.example
            upstream:
              type: roundrobin
              nodes: {"shop.apisix.svc.cluster.local:80": 1}
        #END
""",
        "deployment": "apisix", "service": "apisix-gateway", "port": "apisix-gateway",
        "fix": """
terminationGracePeriodSeconds: 90
""",
    },
    "contour": {
        "title": "Contour", "group": "gateway", "site": "https://github.com/projectcontour/contour", "note": "with Envoy as a Deployment",
        "about": "A second container waits until no connection is left. But if none is open at its first look, it doesn't wait at all, so now and then an update loses some requests.",
        "chart": ["contour", "https://projectcontour.github.io/helm-charts"], "version": None, "times": 20,
        "values": """
envoy:
  kind: deployment
  replicaCount: 2
  service: {type: ClusterIP, externalTrafficPolicy: ""}
""",
        # without this, Contour ends every answer after 15 seconds, also when nothing is updated
        "also": ingresses("contour", **{"projectcontour.io/response-timeout": "infinity"}), "deployment": "contour-envoy", "service": "contour-envoy", "port": "http",
        "fix": """
envoy:
  shutdownManager:
    lifecycleHooks:
      preStop:
        exec:
          command: [contour, envoy, shutdown, --check-delay=5s]
""",
    },
    "envoy-gateway": {
        "title": "Envoy Gateway", "group": "gateway", "site": "https://github.com/envoyproxy/gateway",
        "about": "A second container waits until no connection is left. There's nothing to do.",
        "chart": ["oci://docker.io/envoyproxy/gateway-helm", None], "version": None,
        "values": "",
        "also": """
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: edge}
spec:
  provider:
    type: Kubernetes
    kubernetes:
      envoyDeployment: {name: edge, replicas: 2}
      envoyService: {name: edge, type: ClusterIP}
---
apiVersion: gateway.networking.k8s.io/v1
kind: GatewayClass
metadata: {name: envoy}
spec: {controllerName: gateway.envoyproxy.io/gatewayclass-controller}
---
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata: {name: edge}
spec:
  gatewayClassName: envoy
  infrastructure: {parametersRef: {group: gateway.envoyproxy.io, kind: EnvoyProxy, name: edge}}
  listeners: [{name: http, port: 80, protocol: HTTP}]
---
""" + http_routes("edge", timeouts={"request": "0s"}),  # without this, Envoy ends every answer after 15 seconds, also when nothing is updated
        "deployment": "edge", "service": "edge", "port": "80",
        "fix": None,
    },
    "istio": {
        "title": "Istio gateway", "group": "gateway", "site": "https://github.com/istio/istio",
        "first": [["istio-base", "base", "https://blob.istio.io/istio-release/charts", "istio-system"],
                  ["istiod", "istiod", "https://blob.istio.io/istio-release/charts", "istio-system"]],
        "about": "Takes new requests for 5 more seconds, and then it ends, with everything that's still open.",
        "chart": ["gateway", "https://blob.istio.io/istio-release/charts"], "version": None,
        "values": """
replicaCount: 2
autoscaling: {enabled: false}
service: {type: ClusterIP}
""",
        "also": """
apiVersion: networking.istio.io/v1
kind: Gateway
metadata: {name: edge}
spec:
  selector: {istio: istio}
  servers: [{port: {number: 80, name: http, protocol: HTTP}, hosts: ["*"]}]
---
""" + virtual_services("edge"),
        "deployment": "istio", "service": "istio", "port": "http2",
        "fix": """
env:
  EXIT_ON_ZERO_ACTIVE_CONNECTIONS: "true"
terminationGracePeriodSeconds: 60
""",
    },
    # ---- login ----
    "oauth2-proxy": {
        "title": "oauth2-proxy", "group": "login", "site": "https://github.com/oauth2-proxy/oauth2-proxy",
        "about": "Finishes its work, but takes no new requests from the moment it's told to stop.",
        "chart": ["oauth2-proxy", "https://oauth2-proxy.github.io/manifests"], "version": None,
        "values": """
replicaCount: 2
config:
  clientID: test
  clientSecret: test
  cookieSecret: 0123456789abcdef0123456789abcdef
  configFile: |-
    provider = "github"
    email_domains = [ "*" ]
    upstreams = [ "http://shop" ]
    skip_auth_routes = [ "^/" ]
""",
        "deployment": "oauth2-proxy", "service": "oauth2-proxy", "port": "http",
        "fix": """
lifecycle:
  preStop:
    sleep:
      seconds: 5
""",
    },
    "dex": {
        "title": "Dex", "group": "login", "site": "https://github.com/dexidp/dex",
        "about": "Takes no new requests from the moment it's told to stop. Its chart has no value for a wait, so this needs a patch.",
        "chart": ["dex", "https://charts.dexidp.io"], "version": None,
        "values": """
replicaCount: 2
config:
  issuer: http://dex.example/dex
  storage: {type: kubernetes, config: {inCluster: true}}
  enablePasswordDB: true
""",
        "deployment": "dex", "service": "dex", "port": "http", "ask": {"path": "/dex/.well-known/openid-configuration"}, "long": None,
        "fix": None, "patch": """
spec:
  template:
    spec:
      containers:
        - name: dex
          lifecycle:
            preStop:
              sleep:
                seconds: 5
""",
    },
    "oathkeeper": {
        "title": "Ory Oathkeeper", "group": "login", "site": "https://github.com/ory/oathkeeper",
        "about": "Takes no new requests from the moment it's told to stop, and gives the open ones 5 seconds. No setting changes that.",
        "chart": ["oathkeeper", "https://k8s.ory.sh/helm/charts"], "version": None,
        "values": """
replicaCount: 2
maester: {enabled: false}
oathkeeper:
  config:
    authenticators: {noop: {enabled: true}}
    authorizers: {allow: {enabled: true}}
    mutators: {noop: {enabled: true}}
  accessRules: |
    [{"id": "shop", "upstream": {"url": "http://shop"}, "match": {"url": "http://shop.example/<.*>", "methods": ["GET"]},
      "authenticators": [{"handler": "noop"}], "authorizer": {"handler": "allow"}, "mutators": [{"handler": "noop"}]}]
""",
        "deployment": "oathkeeper", "service": "oathkeeper-proxy", "port": "http",
        "fix": """
deployment:
  lifecycle:
    preStop:
      sleep:
        seconds: 30
""",
    },
    # ---- gateways for AI models ----
    "litellm": {
        "title": "LiteLLM", "group": "ai", "site": "https://github.com/BerriAI/litellm",
        "first": ["postgres"],
        "about": "Takes no new requests from the moment it's told to stop.",
        "chart": ["oci://ghcr.io/berriai/litellm-helm", None], "version": None,
        "values": """
replicaCount: 2
masterkey: sk-test
db:
  useExisting: true
  deployStandalone: false
  endpoint: postgres
  database: postgres
  secret: {name: postgres, usernameKey: username, passwordKey: password}
proxy_config:
  model_list:
    - model_name: shop
      litellm_params: {model: openai/shop, api_base: "http://shop/v1", api_key: none}
""",
        "deployment": "litellm", "service": "litellm", "port": "http", "rate": 25, **chat("shop", "/health/readiness", **KEY),
        "fix": """
lifecycle:
  preStop:
    sleep:
      seconds: 5
""",
    },
    "bifrost": {
        "title": "Bifrost", "group": "ai", "site": "https://github.com/maximhq/bifrost",
        "about": "Its chart waits 15 seconds, and leaves enough time to finish after that. There's nothing to do.",
        "chart": ["bifrost", "https://maximhq.github.io/bifrost/helm-charts"], "version": None,
        "values": """
replicaCount: 2
image: {tag: v2.4.0}
storage: {persistence: {enabled: false}}
bifrost:
  client: {enforceAuthOnInference: false}
  providers:
    openai:
      keys: [{name: test, value: sk-test, weight: 1, models: ["*"]}]
      network_config: {base_url: "http://shop", allow_private_network: true}
""",
        "deployment": "bifrost", "service": "bifrost", "port": "http",
        **chat("openai/shop", "/health"),
        "fix": None,
    },
    "vllm-router": {
        "title": "vLLM production stack, router", "group": "ai", "site": "https://github.com/vllm-project/production-stack",
        "about": "Takes no new requests from the moment it's told to stop. Its chart has no value for a wait, so this needs a patch.",
        "chart": ["vllm-stack", "https://vllm-project.github.io/production-stack"], "version": None,
        "values": """
servingEngineSpec: {enableEngine: false}
routerSpec:
  replicaCount: 2
  serviceDiscovery: static
  staticBackends: http://shop.vllm-router.svc.cluster.local:80
  staticModels: shop
  startupProbe: {failureThreshold: 60}  # the chart gives it 20 seconds to start, and that isn't always enough here
""",
        "deployment": "vllm-router-deployment-router", "service": "vllm-router-router-service", "port": "router-sport", "rate": 25, **chat("shop", "/health"),
        "fix": None, "patch": """
spec:
  template:
    spec:
      containers:
        - name: router-container
          lifecycle:
            preStop:
              sleep:
                seconds: 5
""",
    },
    "agentgateway": {
        "title": "agentgateway", "group": "ai", "site": "https://github.com/agentgateway/agentgateway",
        "about": "Takes no new requests from the moment it's told to stop, and gives the open ones 5 seconds. The project's own controller sets 10 and 60, but this chart sets nothing.",
        "chart": ["oci://cr.agentgateway.dev/charts/agentgateway-standalone", None], "version": None,
        "values": """
replicaCount: 2
gateway: {service: {type: ClusterIP}}
config:
  binds:
    - port: 4000
      listeners:
        - protocol: HTTP
          routes:
            - backends: [{host: "shop:80"}]
""",
        "deployment": "agentgateway", "service": "agentgateway", "port": "http",
        "fix": """
config:
  config:
    connectionMinTerminationDeadline: 5s
    connectionTerminationDeadline: 28s
""",
    },
    # ---- others that everybody knows ----
    "argocd": {
        "title": "Argo CD", "group": "tool", "site": "https://github.com/argoproj/argo-cd",
        "about": "Takes no new requests from the moment it's told to stop.",
        "chart": ["argo-cd", "https://argoproj.github.io/argo-helm"], "version": None,
        "values": """
configs: {params: {server.insecure: true}}
server: {replicas: 2}
dex: {enabled: false}
notifications: {enabled: false}
applicationSet: {replicas: 0}
redis: {image: {repository: docker.io/library/redis}}  # the chart's own source limits downloads
""",
        "deployment": "argocd-server", "service": "argocd-server", "port": "http", "ask": {"path": "/api/version"}, "long": None,
        "fix": """
server:
  lifecycle:
    preStop:
      sleep:
        seconds: 5
""",
    },
    "grafana": {
        "title": "Grafana", "group": "tool", "site": "https://github.com/grafana/grafana",
        "about": "Takes no new requests from the moment it's told to stop.",
        "chart": ["grafana", "https://grafana-community.github.io/helm-charts"], "version": None,
        "values": """
replicas: 2
""",
        "deployment": "grafana", "service": "grafana", "port": "service", "ask": {"path": "/login"}, "long": None,
        "fix": """
lifecycleHooks:
  preStop:
    sleep:
      seconds: 5
""",
    },
    "podinfo": {
        "title": "podinfo", "group": "control", "site": "https://github.com/stefanprodan/podinfo",
        "about": "This one checks the test. It waits by itself before it stops, so it has to lose nothing.",
        "chart": ["podinfo", "https://stefanprodan.github.io/podinfo"], "version": None,
        "values": """
replicaCount: 2
""",
        "deployment": "podinfo", "service": "podinfo", "port": "http", "long": None,
        "fix": None,
    },
}
