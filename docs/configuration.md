---
type: Configuration
title: helm-render-service — configuration
description: The whole config surface — every HRS_* env var with its default, and every chart value (image, service, resources, config, snowplowEndpoint), schema-typed.
resource: oci://ghcr.io/krateo-platformops/charts/blueprint-render-service
tags: [configuration, values, env]
timestamp: 2026-08-07T00:00:00Z
---

# Configuration

Two layers: the binary reads `HRS_*` environment variables (`main.go`); the
chart sets them from `values.config` and wires the deployment around them. The
chart ships a full-coverage `values.schema.json` (`additionalProperties: false`
— a typo'd value fails `helm install`).

## Environment variables (the binary)

| Env var | Default | Meaning |
| --- | --- | --- |
| `HRS_ADDR` | `:8080` | Listen address |
| `HRS_KUBE_VERSION` | `v1.33.0` | `.Capabilities.KubeVersion` presented to templates |
| `HRS_RENDER_TIMEOUT` | `15s` | Per-request render timeout (Go duration); one `/diff` shares a single budget across both renders |
| `HRS_MAX_REQUEST_BYTES` | `2097152` (2 MiB) | Request body cap (`413` beyond it) |
| `HRS_MAX_CHART_BYTES` | `20971520` (20 MiB) | Chart/repo-index download cap (exceeding is a render error: `200` + `{error}`) |
| `HRS_MAX_OUTPUT_BYTES` | `5242880` (5 MiB) | Rendered output cap, manifests + hooks (render error) |
| `HRS_ALLOW_HTTP` | `false` | Allow plain `http://` chart URLs (trusted dev environments only; `file://` and local paths are always rejected) |
| `HRS_PRIVATE_CHART_HOSTS` | none | Comma-separated chart hosts that may have a private address ([below](#charts-from-a-private-address)) |

An invalid value (unparseable duration/int/bool, bad kube version, bad host list) is fatal at
startup, by design.

## Chart values

From `chart/values.yaml` (chart name: `blueprint-render-service`):

| Value | Default | Effect |
| --- | --- | --- |
| `global.imageRegistry` | `""` | When set, overrides the registry **host** of the image (repository path preserved) — mirror / air-gapped installs |
| `replicaCount` | `1` | Deployment replicas |
| `image.registry` | `ghcr.io` | Image registry host |
| `image.repository` | `krateo-platformops/helm-render-service` | Image repository |
| `image.pullPolicy` | `IfNotPresent` | Pull policy |
| `image.tag` | `""` | Overrides the tag whose default is the chart `appVersion` |
| `imagePullSecrets` | `[]` | Pull secrets |
| `nameOverride` / `fullnameOverride` | `""` | Standard name overrides |
| `service.type` / `service.port` | `ClusterIP` / `8080` | The Service in front of the pod (container port is fixed at 8080) |
| `resources` | requests `100m`/`128Mi`, limits `1`/`512Mi` | Pod resources |
| `config.kubeVersion` | `""` | Sets `HRS_KUBE_VERSION` |
| `config.renderTimeout` | `""` | Sets `HRS_RENDER_TIMEOUT` |
| `config.maxRequestBytes` | `""` | Sets `HRS_MAX_REQUEST_BYTES` |
| `config.maxChartBytes` | `""` | Sets `HRS_MAX_CHART_BYTES` |
| `config.maxOutputBytes` | `""` | Sets `HRS_MAX_OUTPUT_BYTES` |
| `config.allowHTTP` | `false` | When `true`, sets `HRS_ALLOW_HTTP=true` |
| `config.privateChartHosts` | `[]` | Sets `HRS_PRIVATE_CHART_HOSTS` |
| `networkPolicy.enabled` | `true` | Render the egress NetworkPolicy ([below](#network-policy)); not rendered with `config.allowHTTP` |
| `networkPolicy.dnsPorts` | `[53, 5353]` | Ports the cluster's DNS pods listen on (UDP and TCP); at least one |
| `networkPolicy.extraChartDestinations` | `[]` | Further destinations it allows, each `{cidr, port}` (TCP) |
| `snowplowEndpoint.enabled` | `true` | Render the snowplow Endpoint Secret ([usage](./usage.md#snowplow-wiring)); default ON so the installer component needs no extra values |
| `snowplowEndpoint.name` | `blueprint-render-endpoint` | The Secret's name |

**The `config.*` contract**: an empty string leaves the env var unset, so the
binary's built-in default (table above) applies — the chart never restates
binary defaults. The numeric caps are typed int-or-string in the schema
(`x-kubernetes-int-or-string`) so they survive CRD generation when the chart is
consumed as a Krateo composition.

## Charts from a private address

The service does not connect to private, loopback, link-local or other
non-public addresses. The rule is the same for `oci://`, `https://` archives and
helm repositories, and for every request they lead to: redirects, the archive a
repository index names, and the token address a registry names. Names are
resolved first and judged by their address. Downloads go out directly; proxy
environment variables are not used.

If your charts live in a registry or repository with a private address, list
its host, and let the [network policy](#network-policy) pass its address:

```yaml
config:
  privateChartHosts:
    - registry.internal:5000 # this port only
    - charts.internal        # every port
    - "[fd00::10]:5000"      # an IPv6 address with a port needs brackets
networkPolicy:
  extraChartDestinations:
    - {cidr: 10.0.0.5/32, port: 5000}
    - {cidr: 10.0.0.6/32, port: 443}
    - {cidr: "fd00::10/128", port: 5000}
```

**Both settings are needed**: the first is checked by the service, the second by the
cluster's network.

- An entry is a host name or IP address as it appears in the chart URL, with or
  without a port. The match is exact: no patterns, no address ranges, and a name
  does not cover its IP address.
- List every private host a pull uses: a registry that redirects its blobs, or
  names a token address, on another private host needs that host listed too.
- Link-local addresses (`169.254.0.0/16`, `fe80::/10`) and the other platform and
  metadata addresses of clouds (`168.63.129.16`, `100.100.100.200`, `192.0.0.192`,
  `fd00:ec2::254`) stay refused, even for a listed host.
- A listed host may also use plain http behind an `oci://` or `https://` source: a
  registry without TLS, or a redirect to `http://`. For every other host the source
  is refused.
- An error names the host from the request and never the address it resolved to; the
  service's log has the details. A name that does not exist and a name with a
  private address give the same text. What a caller can still tell apart: whether a
  host is listed, and, for public and listed hosts only, whether a port accepts
  connections and how the server answers. List `host:port` rather than `host` to
  keep the other ports of a private host out of reach.
- With `config.allowHTTP: true` (trusted dev environments only) none of these
  rules apply.

## Network policy

The chart ships a NetworkPolicy for the pod's outgoing connections (incoming ones
are untouched). It is a second layer; the service's own check above stays the main
one and works without it. Allowed are:

- **DNS**, the ports in `networkPolicy.dnsPorts` (UDP and TCP), to any destination. The resolver may be a pod in
  any namespace, a node-local cache on a link-local address (often
  `169.254.20.10`), or a server outside the cluster. Link-local addresses are
  reachable on these ports only.
- **TCP 443 to public addresses**: everything except private, loopback, link-local,
  shared (`100.64.0.0/10`), multicast, reserved and cloud platform addresses.
- **`networkPolicy.extraChartDestinations`**: TCP, by address range and port. An
  entry that contains link-local addresses, `0.0.0.0/0` and `::/0` included, fails
  the render.

What to know:

- **A public registry on another port than 443** needs an entry here, with its
  addresses, but none in `config.privateChartHosts`.
- **Your network plugin must enforce policies.** Some do not; the policy then exists
  without any effect, and only the service's own check applies.
- **A registry inside the cluster.** Policies usually see the pod behind a Service,
  so give the pod range and the container's port, not the Service's address. Cilium
  does not match addresses inside the cluster by range at all. Policies add up, so
  there you allow the registry with a NetworkPolicy of your own that selects the
  same pod (`app.kubernetes.io/name` and `app.kubernetes.io/instance`) and names the
  registry by `namespaceSelector` and `podSelector`.
- **The port of the DNS pods counts, not the port of their Service.** The Service is
  always on 53, but the pods behind it may listen elsewhere, for example on 8053. If
  that port is missing from `networkPolicy.dnsPorts`, no chart name resolves and
  requests end with a timeout or "not allowed". Look it up in the PORTS column (the
  Service has another name or namespace on some distributions):

  ```sh
  kubectl -n kube-system get endpointslices -l kubernetes.io/service-name=kube-dns
  ```

  ```yaml
  networkPolicy:
    dnsPorts: [8053]
  ```
- **An outgoing proxy** is not supported: the service connects directly, so an entry
  for a proxy here has no effect.

## After the upgrade

- A registry or repository with a private address must be listed before upgrading,
  together with every other private host its pulls use.
- An `oci://` registry that offers no TLS must be listed as well, also when its
  address is public.
- The network policy is on by default. Allow every chart destination on another port
  than 443, or with a private address, in `networkPolicy.extraChartDestinations`,
  and check that the port of the cluster's DNS pods is in `networkPolicy.dnsPorts`.

## Fixed by the chart (not values)

- **Security posture**: `automountServiceAccountToken: false` (the service has
  no Kubernetes client — the pod never holds a token), `runAsNonRoot` with
  numeric UID/GID `65532` (distroless `nonroot` is non-numeric; kubelet cannot
  verify `runAsNonRoot` without it), `seccompProfile: RuntimeDefault`,
  `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, all capabilities
  dropped.
- **Probes**: liveness and readiness both `GET /healthz` on the container port.
