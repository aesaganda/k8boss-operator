# gbocplab2 K8Boss release pilot

This optional controller reconciles only `k8boss-system/k8boss` in an operator
deployment installed on gbocplab2. It uses the existing release, PostgreSQL
data and Helm values. The standard policy operator and OLM bundle do not enable
this controller or receive its permissions.

## Prepare the pilot

1. Use the existing gbocplab2 context. Confirm that Helm release `k8boss` in
   `k8boss-system` is present and note which revision and images are active.
2. Extract the pinned `deploy/helm/k8boss` chart from K8Boss commit
   `7bd76da8396b0829a6b5a2f3026fa45299e54431` (chart `0.1.1`, Helm
   revision 14). Run `config/gbocplab2/prepare-chart.sh <chart-dir> <output-dir>`
   to add the worker image override and package it. Review the rendered diff
   with the intended images and the live worker's allocator settings.
3. Create an immutable ConfigMap named `k8boss-release-chart-worker-digest` in
   `k8boss-system`. Set binary key `k8boss.tgz` to the chart archive and
   text key `sha256` to its lowercase SHA-256 checksum. The mount is read-only
   and the controller verifies this checksum before every Helm upgrade. Keep
   chart changes within a separate reviewed rollout.
4. Install `config/crd/bases/k8boss.io_k8bossreleases.yaml` and render
   `config/gbocplab2`, replacing the placeholder image with the reviewed
   operator image digest before applying. Start with `release.example.yaml`
   paused and verify that all three example digests still match the registry.
   The worker digest pins the currently deployed heap fix. Only
   one writer should manage the release once reconciliation is enabled.

The release controller needs access to namespaced Secrets because Helm stores
its revision history there. It has its own ServiceAccount. The cluster-scoped
RBAC grants read access to the existing Helm chart's named RBAC objects only.
Do not give the image publisher these permissions. A later CI workflow should
receive registry push credentials and permission to update only the existing
`k8boss-system/k8boss` custom resource. CI should check that both digests
exist and reject a stale build before it publishes a new desired version.

## Deploy, observe, and roll back

Set `spec.commit`, `spec.backendDigest`, and `spec.frontendDigest` together,
and keep the heap fix in `spec.workerDigest`. Set `spec.paused: false` to enable
reconciliation. The migration image always uses the backend digest. An omitted
worker digest makes the worker follow the backend again. The controller first
previews the exact upgrade and refuses to proceed if the chart does not render
the requested worker image. Helm reuses the live values and runs the chart's
migration hook before patching the deployments. The controller does not create a missing release or force ownership
conflicts. If unmanaged resource drift makes the Helm upgrade require broad
writes, review the diff and resolve it before retrying.

Watch the `Ready` condition and its `observedGeneration`. The desired
backend, frontend, and worker deployments must all be available before the
generation is marked ready. An unhealthy worker keeps the release pending.
`status.helmRevision` records the last ready Helm revision.

An unsuccessful upgrade is attempted only once per generation. Diagnose it
using Helm history and the migration Job events, then increment
`spec.retryNonce` to retry. If a manager stops during Helm and the release
is left pending, recover the Helm release before retrying. Setting
`spec.paused: true` prevents new operations; an in-flight Helm command can
finish. Deleting the custom resource leaves the Helm release intact.

To roll back, put the previously working commit and its image digests back in
the custom resource. This creates a new Helm revision and keeps release
history. Confirm that the previous application version supports the current
database schema before requesting the rollback.
