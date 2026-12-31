---
type: Log
title: helm-render-service — log
description: Curated chronological history — notable changes, decisions and incidents; release notes stay in GitHub Releases.
resource: oci://ghcr.io/krateo-platformops/charts/blueprint-render-service
tags: [history]
timestamp: 2026-08-07T00:00:00Z
---

# Log

Curated history, newest first.

## 2026-12-31 — 0.11.0: inspect names the resource and the CRDs

`POST /inspect` answers two more fields: `plural`, the resource core-provider
serves for the chart, and `crds`, the CRDs the chart ships in `crds/`, its
subcharts included. Nothing else in the answer changes ([api](./api.md)).

## 2026-12-29 — 0.10.0: one set of connection rules for every chart source

Chart sources of every kind use the same connection rules: public addresses
only, unless a host is listed in `config.privateChartHosts`. An installation whose
registry has a private address lists it before upgrading. The chart
ships an egress NetworkPolicy, on by default; a private registry needs its address
range in `networkPolicy.extraChartDestinations` as well.

## 2026-10-01 — chart renamed to `blueprint-render-service`

The chart is now `blueprint-render-service` (published at
`oci://ghcr.io/krateo-platformops/charts/blueprint-render-service`) and its
snowplow Endpoint Secret defaults to `blueprint-render-endpoint`: this is the
blueprint renderer, and the name says so. core-provider derives the CRD kind
from the chart name, so the installer component becomes
`BlueprintRenderService` — a new component replacing the old one, not an
in-place upgrade. The repo, Go module, binary and container image
(`ghcr.io/krateo-platformops/helm-render-service`) keep their names. The Secret
is renamed rather than added, so the portal RESTActions that resolve it must
move to `blueprint-render-endpoint` in the same rollout.

## 2026-09-28 — `lookupStubs`: preview past `lookup` gates

The Blueprint Composer's preview rendered nothing behind a generated gate,
because a client-only render answers every `lookup` empty — so a chart whose
Deployment waits on a ConfigMap previewed as the ConfigMap alone, and a broken
Deployment (an empty `image:`) reached the cluster unseen. `/render` now takes
`lookupStubs` and reports `lookups`. helm's `action.Install` has no seam for a
lookup provider short of a live cluster, so a stubbed request renders through
`engine.RenderWithClientProvider` with the client-only install's own steps
around it; `TestStubbedRenderMatchesInstall` pins the two paths to the same
output. Decided as a service-side stub rather than a chart value, so no
production install can be rendered with its gates forced open.

## 2026-08-07 — adopted the Krateo Documentation Standard

This bundle: `docs/` + `examples/` + thin README. The old single-README docs
had drifted from the code in three places, all re-grounded: the `/diff`
response contract omitted `valuesSchemaDiff` (shipped in 0.1.2, never
documented); the release section named the retired bespoke
`release-image.yaml` (amd64-only) instead of the shared multi-arch
`release-tag.yaml`; and the install snippet's release name
(`helm-render-service`) produced a Service named
`helm-render-service-krateo-helm-render-service`, so its own verify URL and the
illustrated Endpoint `server-url` pointed at a Service that doesn't exist. The
Makefile's dead-org image default (`ghcr.io/braghettos/…`) was re-pointed too.
The two request-body examples were validated against a live local build.

## 2026-08-05 — CI folded into the shared reusables (#10)

The bespoke `ci.yaml` and `release-image.yaml` were dropped: PR CI is now the
shared `component-image-build` (validate-only) + `component-go-checks`, and the
tag release publishes the image via the same shared build — one source of
truth, no per-repo drift.

## 2026-08-03/04 — 0.3.0: org migration

Go module identity moved to `github.com/krateo-platformops/helm-render-service`
(full independence from the personal-account era), the chart/image/URL
references were re-pointed to the org (a few missed in the repo transfer,
caught in #9), and the chart gained `global.imageRegistry` for mirror /
air-gapped installs. Lesson re-paid en route: the migration was first tagged
`v0.2.0` — the `v` prefix matches no release-workflow trigger, so it shipped
nothing; `0.3.0` is the release that followed. Tag without `v`, always
([release](./release.md)).

## 2026-07-23 — 0.1.7: multi-arch images (#8)

The image build went multi-platform (linux/amd64 + linux/arm64).

## 2026-07-13/14 — 0.1.0 → 0.1.6: the ship week

The v0 service (render core, snowplow-facing `/render` contract, guardrails)
shipped with its chart and snowplow Endpoint wiring, then hardened release by
release: numeric `runAsUser` for distroless nonroot — kubelet can't verify
`runAsNonRoot` on a non-numeric user, `CreateContainerConfigError` otherwise
(0.1.1); the field-level `valuesSchemaDiff` in `POST /diff` (0.1.2); the chart
renamed to `krateo-helm-render-service` per the org convention **and** the test
fixture charts hidden from the release workflow's chart discovery via
`Chart.yaml.tpl` — they were being published as `charts/demo` (0.1.3/0.1.4);
`x-kubernetes-int-or-string` on the numeric caps so CRD generation survives the
union type, and `snowplowEndpoint.enabled` defaulted `true` in the **schema**
too, because the CDC applies schema defaults, not `values.yaml` (0.1.5/0.1.6).
