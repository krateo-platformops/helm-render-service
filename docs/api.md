---
type: API
title: helm-render-service — API
description: The HTTP+JSON contract — POST /render (four chart sources), POST /diff (object diff + field-level valuesSchemaDiff), POST /inspect (what a chart declares), GET /healthz, and the 200-error model.
resource: oci://ghcr.io/krateo-platformops/charts/blueprint-render-service
tags: [api, http, render, diff]
timestamp: 2026-08-07T00:00:00Z
---

# API

Four routes (`internal/server/server.go`): `POST /render`, `POST /diff`, `POST /inspect`,
`GET /healthz`. All request/response bodies are JSON. The service owns no CRDs.

**The error model** — a chart that fails to *fetch, load or render* is **data,
not a server error**: the response is `200` with `{"error": "…"}` (so snowplow
api-steps surface it as widget content). Only a malformed request is `400` and
an oversized body `413`. Timeouts get the stable text
`render timed out after <timeout>`.

## `POST /render`

Render a chart against values. Exactly **one** chart source per request:

| Source | Fields |
| --- | --- |
| OCI registry | `chart.url: "oci://host/path[:tag]"` (+ optional `version` used as the tag when the reference carries none; anonymous pull) |
| Direct archive | `chart.url: "https://host/path/chart-1.2.3.tgz"` (also `.tar.gz`) |
| Classic helm repository | `chart.url: "https://charts.example.com"` (repo base URL) + `chart.repo: "<chart name>"` + optional `version` (empty = latest) |
| Inline chart tree | `rawTemplates: {"<path>": "<content>", …}` — paths relative to the chart root. `chart.files` / top-level `files` (`[{"path", "content"}]` arrays) are equivalent spellings |

`file://` URLs and local paths are always rejected (`400`); plain `http://`
only with `HRS_ALLOW_HTTP=true`. Optional fields: `values` (overlay object),
`releaseName` (default `"render"`, validated as a release name), `namespace`
(default `"default"`), `lookupStubs` (below).

**`lookupStubs` — preview a chart past its `lookup` gates.** A client-only
render answers every template `lookup` with an empty result, so anything a
chart withholds until another object exists (a Krateo composer gate) never
renders. `lookupStubs` supplies the objects those lookups should see, for this
one request; nothing is applied or stored.

```jsonc
"lookupStubs": [
  { "apiVersion": "github.krateo.io/v1alpha1", "kind": "Repository",
    "name": "",        // optional: empty answers every name (gate names are Helm expressions)
    "namespace": "",   // optional: empty answers every namespace
    "object": { "status": { "default_branch": "main" } } }
]
```

A stub matches by `apiVersion` + `kind`; an exact `name` beats a wildcard. The
object returned is a copy of `object` with `apiVersion`, `kind`,
`metadata.name` and `metadata.namespace` set to what was looked up. A list
lookup (`name` `""`) returns every matching stub. A stub is an object, not a
bypass: the chart's own condition still decides whether its gate opens. At
most 256 stubs; each needs `apiVersion` and `kind` (else `400`). Without
`lookupStubs` the render is byte-for-byte what it was.

```jsonc
// Mode 1: remote chart
{
  "chart": {
    "url": "oci://ghcr.io/org/mychart",   // oci:// | https://...tgz | https:// repo base URL
    "version": "1.2.3",                   // optional (OCI tag / repo entry; empty = latest for repos)
    "repo": ""                            // chart name, only for helm-repo base URLs
  },
  "values": {},
  "releaseName": "preview",
  "namespace": "default"
}

// Mode 2: inline chart tree (builder drafts)
{
  "rawTemplates": {
    "Chart.yaml": "apiVersion: v2\nname: draft\nversion: 0.1.0\n",
    "values.yaml": "who: world\n",
    "templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\n..."
  },
  "values": {"who": "krateo"}
}
```

### Responses

- `200` success:

  ```jsonc
  {
    "objects": [
      {"apiVersion": "apps/v1", "kind": "Deployment", "name": "x",
       "namespace": "default",           // as declared by the manifest; "" when the template omits it
       "yaml": "# Source: ...\napiVersion: apps/v1\n..."}
    ],
    "valuesSchema": { /* the chart's values.schema.json */ },  // omitted when the chart ships none
    "notes": "rendered NOTES.txt",                             // omitted when absent
    "values": { "replicas": 1 },                               // the chart's DEFAULT values (its values.yaml), never merged with the request's values; {} when none
    "annotations": { "krateo.io/metering": "..." },            // Chart.yaml metadata.annotations; {} when none
    "lookups": [                                               // only when the request sent lookupStubs
      {"apiVersion": "github.krateo.io/v1alpha1", "kind": "Repository",
       "namespace": "default", "name": "x-repo", "stubbed": true}   // every distinct lookup, first-call order
    ]
  }
  ```

  Objects keep helm's rendering order; CRDs are included; hook manifests are
  included (rendered, never executed).

  For an `oci://` chart the body also carries `"digest": "sha256:…"`, the OCI
  manifest digest the reference resolved to (the chart's identity: a tag can
  move, the digest cannot). It is omitted for every other source (inline files,
  `.tgz` URL, helm repository index): for those, the identity is the chart
  version.

- `200` render failure — `{"error": "<helm error text>"}` (bad values against
  the chart schema, template `fail`, unreachable/oversized chart, missing
  vendored dependency, timeout, …).
- `400` — `{"error": "…"}` malformed JSON / invalid chart spec / rejected URL
  scheme / more than one input mode / invalid release name.
- `413` — `{"error": "…"}` request body over `HRS_MAX_REQUEST_BYTES`.

## `POST /diff`

Render two chart versions with the same values and diff the resulting objects
— this feeds "upgrade-impact explain". `base` and `head` are each a full chart
spec (any of the four sources, inline included). `values`, `releaseName` and
`namespace` are applied to both sides; both renders share **one** timeout
budget.

```sh
curl -s localhost:8080/diff -X POST -H 'Content-Type: application/json' -d '{
  "base": {"url": "oci://ghcr.io/krateo-platformops/charts/snowplow", "version": "1.8.0"},
  "head": {"url": "oci://ghcr.io/krateo-platformops/charts/snowplow", "version": "1.9.0"},
  "values": {}
}'
```

Response `200`:

```jsonc
{
  "added":   [{"apiVersion": "v1", "kind": "Service", "name": "x", "namespace": "default"}],
  "removed": [],
  "changed": [{"ref": {"apiVersion": "apps/v1", "kind": "Deployment", "name": "x", "namespace": ""},
               "summary": "changed top-level fields: spec"}],
  "valuesSchemaChanged": true,
  "valuesSchemaDiff": {                  // omitted when NEITHER version ships a values.schema.json
    "added": ["replicas"],               // fields new in head's schema
    "removed": [],                       // fields gone from head's schema
    "nowRequired": ["replicas"],         // fields required in head but not in base
    "changedDefaults": ["greeting"]      // fields whose default changed
  }
}
```

- Objects are keyed by `(apiVersion, kind, namespace, name)`; a change summary
  names the top-level fields (`spec`, `data`, `metadata`, …) whose **parsed**
  content differs — YAML comments (helm's `# Source:` lines) never count.
- `valuesSchemaChanged` is the coarse structural comparison of the two
  `values.schema.json` payloads. `valuesSchemaDiff` refines it to create-form
  fields: dot-paths for nesting (`database.replicas`), container nodes recurse
  to their leaves. Present (possibly all-empty) whenever at least one version
  ships a schema — so consumers can distinguish "no schema" from "no change".
  Best-effort by design: it names fields, not every JSON-Schema keyword
  (enum/description changes still trip the coarse boolean only).
- Render failures follow the `/render` error model: `200` with
  `{"error": "base: …"}` / `{"error": "head: …"}` naming the failing side.
  `400`s from spec validation carry the same `base:` / `head:` prefixes.

A live-verified request/response pair is
[examples/upgrade-impact-diff](../examples/upgrade-impact-diff/README.md).

## `POST /inspect`

Pulls and loads a chart and says what it declares, **without rendering it and without checking any values against its schema**. A chart whose
inputs have no default (a blueprint whose inputs are the tenant's) fails `POST /render` on its own schema before the render can name its digest;
`/inspect` names it. The request takes the same chart sources as `/render` (`chart{...}`, `rawTemplates`, top-level `files`) and nothing else.

```json
{ "chart": { "url": "oci://ghcr.io/acme/app", "version": "0.1.3" } }
```

200 body: `metadata` (`name`, `version`, `appVersion`, `description`, `annotations`), `values` (the chart's own defaults), `valuesSchema` (when the chart
has one), `digest` (OCI), `archiveDigest` and `indexDigest` (helm repository), and the chart's sandbox file:

| field | meaning |
|---|---|
| `sandboxValuesStatus` | `present` (a YAML map; an empty or comments-only file is present with no overrides), `none` (the chart ships no `sandbox-values.yaml`), `oversize` (over 64 KiB), `not-yaml`, `not-a-map`. The words are the blueprint sandbox runner's preflight reasons |
| `sandboxValues` | the file as a map, only when the status is `present` and the file holds values |
| `sandboxValuesDetail` | the size, the parser's words or the document's type for a refusal |

And what the chart becomes in a cluster:

| field | meaning |
|---|---|
| `plural` | the resource core-provider serves for this chart under `composition.krateo.io`, for example `webapps` for the chart `web-app`: the same name, from the same library. `""` when it can serve none |
| `pluralDetail` | only when needed: why `plural` is empty (`name` or `version` in `Chart.yaml` is not a string, such as an unquoted `version: 1.0`), or Kubernetes refuses the name that follows from it (it begins with a digit, or the kind is longer than 59 characters) |
| `crds` | the CRDs the chart ships, as `{group, plural, kind, scope, versions, file}`; `versions` are the served ones. Always a list, `[]` when there are none |
| `crdsErrors` | only when something was left out of `crds`: `{file, message}` for a file or document that is not readable YAML, is meant as a CRD but is not a v1 `CustomResourceDefinition`, lacks a required name, or is over a limit. The rest of the answer is not affected, and another kind of object in `crds/` is not an error |

`crds` holds what Helm installs as CRDs: the `.yaml`, `.yml` and `.json` files in the chart's `crds/` directory and in those of the subcharts packaged
with it. Three things to know:

- **A CRD in `templates/` is not listed.** Helm installs it as an ordinary object of the release, but it exists only once the chart is rendered, and
  `/inspect` renders nothing. Move the file to `crds/` to have it named here, or read the objects of `POST /render`.
- A subchart that a `condition` or a tag switches off is listed too: whether it is installed depends on the values of the installation.
- Limits: 5 MiB of CRD files together, 1000 CRDs, 100 errors.

The sandbox file's name and the 64 KiB cap are the runner's own (`blueprint-sandbox-runner`, `internal/chart`), so what `/inspect` hands over is what the sandbox
test installs with. A refused sandbox file does not refuse the chart: the digest and metadata are still answered. Like `/render`, a chart that cannot
be fetched or loaded is `200 {"error": ...}`; a request with no chart source is a 400.

## `GET /healthz`

Returns `200` with body `ok` (text/plain). Used by both chart probes.
